package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// PushSchemaSQL is applied by the versioned schema migration. Device grants are
// deliberately independent of expiring browser sessions. Password and explicit
// device generations are still checked on every delivery.
const PushSchemaSQL = `
CREATE TABLE notification_push_state (
 id INTEGER PRIMARY KEY CHECK (id = 1), generation INTEGER NOT NULL
);
INSERT INTO notification_push_state (id, generation) VALUES (1, 1);
CREATE TABLE notification_push_devices (
 id TEXT PRIMARY KEY,
 endpoint_hash TEXT NOT NULL UNIQUE,
 endpoint TEXT NOT NULL,
 p256dh TEXT NOT NULL,
 auth TEXT NOT NULL,
 name TEXT NOT NULL,
 binding_hash TEXT NOT NULL,
 session_id TEXT NOT NULL,
 password_version INTEGER NOT NULL,
 generation INTEGER NOT NULL,
 vapid_generation TEXT NOT NULL,
 revision INTEGER NOT NULL DEFAULT 1,
 created_at TEXT NOT NULL,
 last_seen_at TEXT NOT NULL,
 last_success_at TEXT,
 last_error TEXT NOT NULL DEFAULT '',
 revoked_at TEXT
);
CREATE INDEX notification_push_binding ON notification_push_devices(binding_hash);
CREATE INDEX notification_push_session ON notification_push_devices(session_id);
`

var (
	ErrPushDeviceRevoked = errors.New("push device authorization is revoked")
	ErrPushDeviceLimit   = errors.New("push device limit reached")
)

// PushDeviceRecord contains private subscription material. Never serialize it
// into a response or audit event; the push service produces a safe projection.
type PushDeviceRecord struct {
	ID, EndpointHash, Endpoint, P256dh, Auth, Name string
	BindingHash, SessionID, VAPIDGeneration        string
	PasswordVersion, Generation, Revision          int
	CreatedAt, LastSeenAt                          time.Time
	LastSuccessAt, RevokedAt                       *time.Time
	LastError                                      string
	Authorized                                     bool
}

const pushDeviceColumns = `d.id, d.endpoint_hash, d.endpoint, d.p256dh, d.auth, d.name,
 d.binding_hash, d.session_id, d.password_version, d.generation, d.vapid_generation,
 d.revision, d.created_at, d.last_seen_at, d.last_success_at, d.last_error, d.revoked_at,
 (d.revoked_at IS NULL AND d.password_version = p.password_version AND d.generation = g.generation)`

type pushScanner interface{ Scan(...any) error }

func scanPushDevice(row pushScanner) (PushDeviceRecord, error) {
	var d PushDeviceRecord
	var created, seen string
	var success, revoked sql.NullString
	err := row.Scan(&d.ID, &d.EndpointHash, &d.Endpoint, &d.P256dh, &d.Auth, &d.Name,
		&d.BindingHash, &d.SessionID, &d.PasswordVersion, &d.Generation, &d.VAPIDGeneration,
		&d.Revision, &created, &seen, &success, &d.LastError, &revoked, &d.Authorized)
	if errors.Is(err, sql.ErrNoRows) {
		return d, ErrNotFound
	}
	if err != nil {
		return d, err
	}
	if d.CreatedAt, err = time.Parse(time.RFC3339Nano, created); err != nil {
		return d, err
	}
	if d.LastSeenAt, err = time.Parse(time.RFC3339Nano, seen); err != nil {
		return d, err
	}
	if success.Valid {
		v, e := time.Parse(time.RFC3339Nano, success.String)
		if e != nil {
			return d, e
		}
		d.LastSuccessAt = &v
	}
	if revoked.Valid {
		v, e := time.Parse(time.RFC3339Nano, revoked.String)
		if e != nil {
			return d, e
		}
		d.RevokedAt = &v
	}
	return d, nil
}

// EnrollPushDevice validates the session and grants device authorization in one
// transaction. refreshOnly cannot resurrect a remotely revoked device.
func (s *Store) EnrollPushDevice(ctx context.Context, d PushDeviceRecord, refreshOnly bool, limit int, now time.Time) (PushDeviceRecord, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return d, err
	}
	defer func() { _ = tx.Rollback() }()
	var passwordVersion, generation int
	var expires string
	err = tx.QueryRowContext(ctx, `SELECT p.password_version, g.generation, a.expires_at
 FROM auth_sessions a JOIN auth_password p ON p.id=1 JOIN notification_push_state g ON g.id=1
 WHERE a.id=? AND a.revoked_at IS NULL AND a.password_version=p.password_version`, d.SessionID).Scan(&passwordVersion, &generation, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return d, ErrPushDeviceRevoked
	}
	if err != nil {
		return d, err
	}
	deadline, err := time.Parse(time.RFC3339Nano, expires)
	if err != nil {
		return d, err
	}
	if !deadline.After(now) {
		return d, ErrPushDeviceRevoked
	}
	previous, findErr := scanPushDevice(tx.QueryRowContext(ctx, `SELECT `+pushDeviceColumns+`
 FROM notification_push_devices d JOIN auth_password p ON p.id=1 JOIN notification_push_state g ON g.id=1
 WHERE d.endpoint_hash=?`, d.EndpointHash))
	if findErr != nil && !errors.Is(findErr, ErrNotFound) {
		return d, findErr
	}
	if refreshOnly && (findErr != nil || !previous.Authorized || previous.VAPIDGeneration != d.VAPIDGeneration) {
		return d, ErrPushDeviceRevoked
	}
	if findErr == nil {
		d.ID, d.CreatedAt, d.Revision = previous.ID, previous.CreatedAt, previous.Revision+1
	} else {
		d.CreatedAt, d.Revision = now, 1
	}
	var active int
	err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM notification_push_devices
	 WHERE revoked_at IS NULL AND password_version=? AND generation=? AND vapid_generation=? AND id<>? AND binding_hash<>?`, passwordVersion, generation, d.VAPIDGeneration, d.ID, d.BindingHash).Scan(&active)
	if err != nil {
		return d, err
	}
	if active >= limit {
		return d, ErrPushDeviceLimit
	}
	d.PasswordVersion, d.Generation, d.LastSeenAt, d.Authorized = passwordVersion, generation, now, true
	_, err = tx.ExecContext(ctx, `INSERT INTO notification_push_devices
 (id,endpoint_hash,endpoint,p256dh,auth,name,binding_hash,session_id,password_version,generation,vapid_generation,revision,created_at,last_seen_at)
 VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)
 ON CONFLICT(endpoint_hash) DO UPDATE SET endpoint=excluded.endpoint,p256dh=excluded.p256dh,auth=excluded.auth,
 name=excluded.name,binding_hash=excluded.binding_hash,session_id=excluded.session_id,password_version=excluded.password_version,
 generation=excluded.generation,vapid_generation=excluded.vapid_generation,revision=excluded.revision,last_seen_at=excluded.last_seen_at,
 revoked_at=NULL,last_error=''`, d.ID, d.EndpointHash, d.Endpoint, d.P256dh, d.Auth, d.Name, d.BindingHash, d.SessionID, d.PasswordVersion,
		d.Generation, d.VAPIDGeneration, d.Revision, d.CreatedAt.UTC().Format(time.RFC3339Nano), now.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return d, fmt.Errorf("enroll push device: %w", err)
	}
	// An endpoint rotation within this browser retires its previous subscriptions.
	_, err = tx.ExecContext(ctx, `UPDATE notification_push_devices SET revoked_at=?,revision=revision+1
 WHERE binding_hash=? AND id<>? AND revoked_at IS NULL`, now.UTC().Format(time.RFC3339Nano), d.BindingHash, d.ID)
	if err != nil {
		return d, err
	}
	if err := tx.Commit(); err != nil {
		return d, err
	}
	d.RevokedAt, d.LastSuccessAt, d.LastError = nil, previous.LastSuccessAt, ""
	return d, nil
}

func (s *Store) PushDevices(ctx context.Context) ([]PushDeviceRecord, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+pushDeviceColumns+` FROM notification_push_devices d
 JOIN auth_password p ON p.id=1 JOIN notification_push_state g ON g.id=1 ORDER BY d.created_at DESC,d.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []PushDeviceRecord{}
	for rows.Next() {
		d, err := scanPushDevice(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, d)
	}
	return result, rows.Err()
}

func (s *Store) PushDevice(ctx context.Context, id string) (PushDeviceRecord, error) {
	return scanPushDevice(s.db.QueryRowContext(ctx, `SELECT `+pushDeviceColumns+` FROM notification_push_devices d
 JOIN auth_password p ON p.id=1 JOIN notification_push_state g ON g.id=1 WHERE d.id=?`, id))
}

func (s *Store) RevokePushDevice(ctx context.Context, id string, now time.Time) error {
	result, err := s.db.ExecContext(ctx, `UPDATE notification_push_devices SET revoked_at=COALESCE(revoked_at,?),revision=revision+1 WHERE id=?`, now.UTC().Format(time.RFC3339Nano), id)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) RevokePushBinding(ctx context.Context, bindingHash string, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE notification_push_devices SET revoked_at=?,revision=revision+1 WHERE binding_hash=? AND revoked_at IS NULL`, now.UTC().Format(time.RFC3339Nano), bindingHash)
	return err
}

func (s *Store) RevokePushSession(ctx context.Context, sessionID string, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE notification_push_devices SET revoked_at=?,revision=revision+1 WHERE session_id=? AND revoked_at IS NULL`, now.UTC().Format(time.RFC3339Nano), sessionID)
	return err
}

func (s *Store) RevokeAllPushDevices(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `UPDATE notification_push_state SET generation=generation+1 WHERE id=1`)
	return err
}

// RecordPushOutcome cannot revoke an endpoint that was re-enrolled while an old
// provider request was in flight. Provider error strings must be safe codes.
func (s *Store) RecordPushOutcome(ctx context.Context, id string, revision int, accepted, revoked bool, code string, now time.Time) error {
	var success, revoke any
	if accepted {
		success = now.UTC().Format(time.RFC3339Nano)
	}
	if revoked {
		revoke = now.UTC().Format(time.RFC3339Nano)
	}
	_, err := s.db.ExecContext(ctx, `UPDATE notification_push_devices SET last_success_at=COALESCE(?,last_success_at),last_error=?,
 revoked_at=COALESCE(?,revoked_at) WHERE id=? AND revision=?`, success, code, revoke, id, revision)
	return err
}

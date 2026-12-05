package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

var (
	ErrNotificationQueueFull = errors.New("notification queue is full")
	ErrInvalidNotification   = errors.New("invalid notification record")
)

const (
	// Noncritical traffic leaves room for a critical transition during an outage.
	NotificationQueueLimit      = 10000
	NotificationCriticalReserve = 1000
	NotificationPayloadLimit    = 64 * 1024
)

type NotificationSource struct {
	ID        string    `json:"id"`
	JobID     string    `json:"job_id"`
	CreatedAt time.Time `json:"created_at"`
}

// NotificationEvent is the immutable, safe envelope prepared by the domain
// projector. Provider credentials and arbitrary response bodies do not belong here.
type NotificationEvent struct {
	ID          string    `json:"id"`
	SourceKey   string    `json:"source_key"`
	Type        string    `json:"type"`
	Category    string    `json:"category"`
	Severity    string    `json:"severity"`
	Summary     string    `json:"summary"`
	ResourceID  string    `json:"resource_id,omitempty"`
	JobID       string    `json:"job_id,omitempty"`
	IncidentID  string    `json:"incident_id,omitempty"`
	Transition  string    `json:"transition,omitempty"`
	PayloadJSON string    `json:"-"`
	OccurredAt  time.Time `json:"occurred_at"`
	CreatedAt   time.Time `json:"created_at"`
}

type NotificationTarget struct {
	ID      string `json:"id"`
	Channel string `json:"channel"`
}

type NotificationDelivery struct {
	ID            string            `json:"id"`
	EventID       string            `json:"event_id"`
	TargetID      string            `json:"target_id"`
	Channel       string            `json:"channel"`
	State         string            `json:"state"`
	LeaseToken    string            `json:"-"`
	LastError     string            `json:"last_error,omitempty"`
	HTTPStatus    int               `json:"http_status,omitempty"`
	Attempts      int               `json:"attempts"`
	CreatedAt     time.Time         `json:"created_at"`
	UpdatedAt     time.Time         `json:"updated_at"`
	Deadline      time.Time         `json:"deadline"`
	NextAttemptAt time.Time         `json:"next_attempt_at"`
	LeaseUntil    *time.Time        `json:"-"`
	Event         NotificationEvent `json:"event"`
}

type NotificationDeliveryResult struct {
	State         string
	ErrorClass    string
	HTTPStatus    int
	NextAttemptAt time.Time
}

type NotificationDeliveryQuery struct {
	Limit    int
	State    string
	TargetID string
	EventID  string
	// BeforeID supplies a stable descending history cursor.
	BeforeID string
}

type NotificationAttempt struct {
	DeliveryID string     `json:"delivery_id"`
	Number     int        `json:"number"`
	State      string     `json:"state"`
	ErrorClass string     `json:"error_class,omitempty"`
	HTTPStatus int        `json:"http_status,omitempty"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

type NotificationQueueStats struct {
	Pending         int        `json:"pending"`
	Sending         int        `json:"sending"`
	Accepted        int        `json:"accepted"`
	Failed          int        `json:"failed"`
	Expired         int        `json:"expired"`
	Suppressed      int        `json:"suppressed"`
	PendingSources  int        `json:"pending_sources"`
	OldestPendingAt *time.Time `json:"oldest_pending_at,omitempty"`
}

type NotificationCleanupResult struct {
	Events     int64
	Deliveries int64
	Attempts   int64
	Sources    int64
}

func migrateNotificationOutbox(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `
CREATE TABLE notification_sources (
 id TEXT PRIMARY KEY, job_id TEXT NOT NULL UNIQUE,
 created_at TEXT NOT NULL, processed_at INTEGER
);
CREATE INDEX notification_sources_pending ON notification_sources(processed_at, created_at, id);
CREATE TABLE notification_events (
 id TEXT PRIMARY KEY, source_key TEXT NOT NULL UNIQUE,
 envelope_json TEXT NOT NULL, payload_json TEXT NOT NULL,
 severity TEXT NOT NULL, created_at INTEGER NOT NULL,
 incident_id TEXT NOT NULL DEFAULT '', transition TEXT NOT NULL DEFAULT ''
);
CREATE INDEX notification_events_created ON notification_events(created_at);
CREATE INDEX notification_events_incident ON notification_events(incident_id,transition);
CREATE TABLE notification_deliveries (
 id TEXT PRIMARY KEY, event_id TEXT NOT NULL, target_id TEXT NOT NULL,
 channel TEXT NOT NULL, state TEXT NOT NULL,
 created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL,
 deadline INTEGER NOT NULL, next_attempt_at INTEGER NOT NULL,
 attempts INTEGER NOT NULL DEFAULT 0,
 lease_token TEXT NOT NULL DEFAULT '', lease_until INTEGER,
 last_error TEXT NOT NULL DEFAULT '', http_status INTEGER NOT NULL DEFAULT 0,
 UNIQUE(event_id, target_id)
);
CREATE INDEX notification_deliveries_due ON notification_deliveries(state, next_attempt_at, deadline);
CREATE INDEX notification_deliveries_event ON notification_deliveries(event_id);
CREATE INDEX notification_deliveries_target ON notification_deliveries(target_id, state);
CREATE INDEX notification_deliveries_history ON notification_deliveries(created_at DESC, id DESC);
CREATE TABLE notification_attempts (
 delivery_id TEXT NOT NULL, number INTEGER NOT NULL,
 state TEXT NOT NULL, started_at INTEGER NOT NULL, finished_at INTEGER,
 error_class TEXT NOT NULL DEFAULT '', http_status INTEGER NOT NULL DEFAULT 0,
 PRIMARY KEY(delivery_id, number)
);
CREATE INDEX notification_attempts_retention ON notification_attempts(started_at);
-- A trigger covers both the service's transactional terminal transition and
-- the privileged self-update helper's direct UPDATE. Installing it does not
-- replay terminal jobs from before this migration.
CREATE TRIGGER notification_job_terminal AFTER UPDATE OF state ON jobs
WHEN NEW.state IN ('succeeded','failed','timed_out','cancelled')
 AND OLD.state NOT IN ('succeeded','failed','timed_out','cancelled')
BEGIN
 INSERT INTO notification_sources(id,job_id,created_at)
 VALUES('job:' || NEW.id, NEW.id, COALESCE(NEW.finished_at, NEW.requested_at))
 ON CONFLICT(id) DO NOTHING;
END;
`)
	return err
}

func (s *Store) PendingNotificationSources(ctx context.Context, limit int) ([]NotificationSource, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,job_id,created_at FROM notification_sources WHERE processed_at IS NULL ORDER BY created_at,id LIMIT ?`, notificationLimit(limit, 100))
	if err != nil {
		return nil, fmt.Errorf("list pending notification sources: %w", err)
	}
	defer rows.Close()
	items := make([]NotificationSource, 0)
	for rows.Next() {
		var item NotificationSource
		var created string
		if err := rows.Scan(&item.ID, &item.JobID, &created); err != nil {
			return nil, err
		}
		if item.CreatedAt, err = time.Parse(time.RFC3339Nano, created); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s *Store) CompleteNotificationSource(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE notification_sources SET processed_at=? WHERE id=? AND processed_at IS NULL`, time.Now().UTC().UnixMilli(), id)
	return err
}

// EnqueueNotification commits the immutable event, all target deliveries and
// the source acknowledgement together. Replaying a source never adds new
// recipients to an old event. Queue pressure leaves the source pending.
func (s *Store) EnqueueNotification(ctx context.Context, event NotificationEvent, targets []NotificationTarget, deadline time.Time, sourceID string) (bool, error) {
	if event.ID == "" || event.SourceKey == "" || event.Type == "" || event.OccurredAt.IsZero() || len(event.ID) > 256 || len(event.SourceKey) > 512 || len(event.Summary) > 4096 || len(event.PayloadJSON) > NotificationPayloadLimit {
		return false, ErrInvalidNotification
	}
	if event.PayloadJSON != "" && !json.Valid([]byte(event.PayloadJSON)) {
		return false, ErrInvalidNotification
	}
	if event.CreatedAt.IsZero() {
		event.CreatedAt = time.Now().UTC()
	}
	if len(targets) > 100 || len(targets) > 0 && !deadline.After(event.CreatedAt) {
		return false, ErrInvalidNotification
	}
	seen := make(map[string]bool)
	for _, target := range targets {
		if target.ID == "" || target.Channel == "" || len(target.ID) > 256 || len(target.Channel) > 64 || seen[target.ID] {
			return false, ErrInvalidNotification
		}
		seen[target.ID] = true
	}
	envelope, err := json.Marshal(event)
	if err != nil || len(envelope) > NotificationPayloadLimit {
		return false, ErrInvalidNotification
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `INSERT INTO notification_events(id,source_key,envelope_json,payload_json,severity,created_at,incident_id,transition) VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(source_key) DO NOTHING`, event.ID, event.SourceKey, string(envelope), event.PayloadJSON, event.Severity, event.CreatedAt.UnixMilli(), event.IncidentID, event.Transition)
	if err != nil {
		return false, fmt.Errorf("persist notification event: %w", err)
	}
	inserted, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if inserted > 0 && event.Transition == "resolved" && event.IncidentID != "" {
		// Serialize recovery recipient selection with acceptance and supersession.
		// Callers provide current policy candidates. A leased firing attempt may
		// already have reached the provider even before acceptance is committed,
		// so include it conservatively. Never enroll pending/retry-only targets.
		rows, err := tx.QueryContext(ctx, `SELECT DISTINCT d.target_id FROM notification_deliveries d JOIN notification_events e ON e.id=d.event_id WHERE e.incident_id=? AND e.transition='firing' AND d.state IN ('accepted','sending')`, event.IncidentID)
		if err != nil {
			return false, err
		}
		accepted := map[string]bool{}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return false, err
			}
			accepted[id] = true
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return false, err
		}
		rows.Close()
		eligible := make([]NotificationTarget, 0, len(targets))
		for _, target := range targets {
			if accepted[target.ID] {
				eligible = append(eligible, target)
			}
		}
		targets = eligible
		if _, err := tx.ExecContext(ctx, `UPDATE notification_deliveries SET state='suppressed',updated_at=?,lease_token='',lease_until=NULL,last_error='superseded' WHERE event_id IN (SELECT id FROM notification_events WHERE incident_id=? AND transition='firing') AND state IN ('pending','retry','sending')`, event.CreatedAt.UnixMilli(), event.IncidentID); err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE notification_attempts SET state='suppressed',finished_at=?,error_class='superseded' WHERE state='sending' AND delivery_id IN (SELECT d.id FROM notification_deliveries d JOIN notification_events e ON e.id=d.event_id WHERE e.incident_id=? AND d.state='suppressed' AND d.last_error='superseded')`, event.CreatedAt.UnixMilli(), event.IncidentID); err != nil {
			return false, err
		}
	}
	if inserted > 0 && len(targets) > 0 {
		var queued int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM notification_deliveries WHERE state IN ('pending','retry','sending')`).Scan(&queued); err != nil {
			return false, err
		}
		capacity := NotificationQueueLimit - NotificationCriticalReserve
		if event.Severity == "critical" {
			capacity = NotificationQueueLimit
		}
		if queued+len(targets) > capacity {
			return false, ErrNotificationQueueFull
		}
		for _, target := range targets {
			id, err := notificationID()
			if err != nil {
				return false, err
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO notification_deliveries(id,event_id,target_id,channel,state,created_at,updated_at,deadline,next_attempt_at) VALUES(?,?,?,?,'pending',?,?,?,?)`, id, event.ID, target.ID, target.Channel, event.CreatedAt.UnixMilli(), event.CreatedAt.UnixMilli(), deadline.UnixMilli(), event.CreatedAt.UnixMilli())
			if err != nil {
				return false, err
			}
		}
	}
	if sourceID != "" {
		if _, err := tx.ExecContext(ctx, `UPDATE notification_sources SET processed_at=? WHERE id=? AND processed_at IS NULL`, event.CreatedAt.UnixMilli(), sourceID); err != nil {
			return false, err
		}
	}
	return inserted > 0, tx.Commit()
}

const notificationDeliveryColumns = `d.id,d.event_id,d.target_id,d.channel,d.state,d.created_at,d.updated_at,d.deadline,d.next_attempt_at,d.attempts,d.lease_token,d.lease_until,d.last_error,d.http_status,e.envelope_json,e.payload_json`

// ClaimNotificationDeliveries obtains durable leases. Sending takes place after
// commit, without a database transaction or lock held over network operations.
func (s *Store) ClaimNotificationDeliveries(ctx context.Context, now time.Time, leaseDuration time.Duration, limit int) ([]NotificationDelivery, error) {
	if leaseDuration <= 0 || leaseDuration > time.Hour {
		return nil, ErrInvalidNotification
	}
	token, err := notificationID()
	if err != nil {
		return nil, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// This initial write serializes claims across separate SQLite connections.
	if _, err := tx.ExecContext(ctx, `UPDATE notification_deliveries SET state='expired', updated_at=?, lease_token='', lease_until=NULL WHERE deadline<=? AND (state IN ('pending','retry') OR (state='sending' AND lease_until<=?))`, now.UnixMilli(), now.UnixMilli(), now.UnixMilli()); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE notification_attempts SET state='interrupted',finished_at=?,error_class='lease_expired' WHERE state='sending' AND delivery_id IN (SELECT id FROM notification_deliveries WHERE (state='sending' AND lease_until<=?) OR state='expired')`, now.UnixMilli(), now.UnixMilli()); err != nil {
		return nil, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE notification_deliveries SET state='sending',lease_token=?,lease_until=?,updated_at=?,attempts=attempts+1 WHERE id IN (
 SELECT candidate.id FROM (
  SELECT d.id,d.next_attempt_at,d.created_at,e.severity,
   ROW_NUMBER() OVER (PARTITION BY CASE WHEN e.incident_id='' THEN 'event:'||e.id ELSE 'incident:'||e.incident_id END,d.target_id ORDER BY d.created_at,d.id) AS position
  FROM notification_deliveries d JOIN notification_events e ON e.id=d.event_id
  WHERE d.deadline>? AND ((d.state IN ('pending','retry') AND d.next_attempt_at<=?) OR (d.state='sending' AND d.lease_until<=?))
   AND NOT EXISTS (SELECT 1 FROM notification_deliveries active JOIN notification_events ae ON ae.id=active.event_id
    WHERE active.target_id=d.target_id AND active.state='sending' AND active.lease_until>?
     AND ((e.incident_id!='' AND ae.incident_id=e.incident_id) OR ae.id=e.id))
 ) candidate WHERE candidate.position=1
 ORDER BY CASE candidate.severity WHEN 'critical' THEN 0 WHEN 'error' THEN 1 ELSE 2 END,candidate.next_attempt_at,candidate.created_at,candidate.id LIMIT ?
)`, token, now.Add(leaseDuration).UnixMilli(), now.UnixMilli(), now.UnixMilli(), now.UnixMilli(), now.UnixMilli(), now.UnixMilli(), notificationLimit(limit, 100))
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO notification_attempts(delivery_id,number,state,started_at) SELECT id,attempts,'sending',? FROM notification_deliveries WHERE lease_token=?`, now.UnixMilli(), token); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+notificationDeliveryColumns+` FROM notification_deliveries d JOIN notification_events e ON e.id=d.event_id WHERE d.lease_token=? ORDER BY d.created_at,d.id`, token)
	if err != nil {
		return nil, err
	}
	items, err := scanNotificationDeliveries(rows)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return items, nil
}

func (s *Store) FinishNotificationDelivery(ctx context.Context, id, leaseToken string, result NotificationDeliveryResult, now time.Time) (bool, error) {
	switch result.State {
	case "accepted", "retry", "failed", "suppressed", "expired":
	default:
		return false, ErrInvalidNotification
	}
	if leaseToken == "" || len(result.ErrorClass) > 256 || result.HTTPStatus < 0 || result.HTTPStatus > 599 {
		return false, ErrInvalidNotification
	}
	if result.NextAttemptAt.Before(now) {
		result.NextAttemptAt = now
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	updated, err := tx.ExecContext(ctx, `UPDATE notification_deliveries SET state=CASE WHEN ?='retry' AND deadline<=? THEN 'expired' ELSE ? END,updated_at=?,next_attempt_at=?,last_error=?,http_status=?,lease_token='',lease_until=NULL WHERE id=? AND state='sending' AND lease_token=? AND lease_until>?`, result.State, result.NextAttemptAt.UnixMilli(), result.State, now.UnixMilli(), result.NextAttemptAt.UnixMilli(), result.ErrorClass, result.HTTPStatus, id, leaseToken, now.UnixMilli())
	if err != nil {
		return false, err
	}
	count, err := updated.RowsAffected()
	if err != nil || count == 0 {
		return false, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE notification_attempts SET state=(SELECT state FROM notification_deliveries WHERE id=?),finished_at=?,error_class=?,http_status=? WHERE delivery_id=? AND number=(SELECT attempts FROM notification_deliveries WHERE id=?)`, id, now.UnixMilli(), result.ErrorClass, result.HTTPStatus, id, id)
	if err != nil {
		return false, err
	}
	return true, tx.Commit()
}

func (s *Store) ListNotificationDeliveries(ctx context.Context, query NotificationDeliveryQuery) ([]NotificationDelivery, error) {
	where, args := []string{"1=1"}, []any{}
	for _, filter := range []struct{ field, value string }{{"d.state", query.State}, {"d.target_id", query.TargetID}, {"d.event_id", query.EventID}} {
		if filter.value != "" {
			where = append(where, filter.field+"=?")
			args = append(args, filter.value)
		}
	}
	if query.BeforeID != "" {
		where = append(where, `(d.created_at,d.id) < (SELECT created_at,id FROM notification_deliveries WHERE id=?)`)
		args = append(args, query.BeforeID)
	}
	args = append(args, notificationLimit(query.Limit, 200))
	rows, err := s.db.QueryContext(ctx, `SELECT `+notificationDeliveryColumns+` FROM notification_deliveries d JOIN notification_events e ON e.id=d.event_id WHERE `+strings.Join(where, " AND ")+` ORDER BY d.created_at DESC,d.id DESC LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	return scanNotificationDeliveries(rows)
}

func (s *Store) GetNotificationDelivery(ctx context.Context, id string) (NotificationDelivery, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+notificationDeliveryColumns+` FROM notification_deliveries d JOIN notification_events e ON e.id=d.event_id WHERE d.id=?`, id)
	if err != nil {
		return NotificationDelivery{}, err
	}
	items, err := scanNotificationDeliveries(rows)
	if err != nil {
		return NotificationDelivery{}, err
	}
	if len(items) == 0 {
		return NotificationDelivery{}, ErrNotFound
	}
	return items[0], nil
}

func (s *Store) NotificationIncidentResolved(ctx context.Context, incidentID string) (bool, error) {
	var resolved bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM notification_events WHERE incident_id=? AND transition='resolved')`, incidentID).Scan(&resolved)
	return resolved, err
}

func (s *Store) ListNotificationAttempts(ctx context.Context, deliveryID string, limit int) ([]NotificationAttempt, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT delivery_id,number,state,started_at,finished_at,error_class,http_status FROM notification_attempts WHERE delivery_id=? ORDER BY number DESC LIMIT ?`, deliveryID, notificationLimit(limit, 100))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]NotificationAttempt, 0)
	for rows.Next() {
		var item NotificationAttempt
		var started int64
		var finished sql.NullInt64
		if err := rows.Scan(&item.DeliveryID, &item.Number, &item.State, &started, &finished, &item.ErrorClass, &item.HTTPStatus); err != nil {
			return nil, err
		}
		item.StartedAt = time.UnixMilli(started).UTC()
		if finished.Valid {
			v := time.UnixMilli(finished.Int64).UTC()
			item.FinishedAt = &v
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// RetryNotificationDelivery is explicit operator retry. Callers must validate
// the current routing/authorization before granting a new bounded lifetime.
func (s *Store) RetryNotificationDelivery(ctx context.Context, id string, now, deadline time.Time) (bool, error) {
	if !deadline.After(now) || deadline.Sub(now) > 7*24*time.Hour {
		return false, ErrInvalidNotification
	}
	result, err := s.db.ExecContext(ctx, `UPDATE notification_deliveries SET state='pending',next_attempt_at=?,deadline=?,updated_at=?,lease_token='',lease_until=NULL WHERE id=? AND state IN ('failed','expired')`, now.UnixMilli(), deadline.UnixMilli(), now.UnixMilli(), id)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n > 0, err
}

func (s *Store) CancelNotificationTarget(ctx context.Context, targetID string, now time.Time) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `UPDATE notification_deliveries SET state='suppressed',updated_at=?,lease_token='',lease_until=NULL,last_error='target_disabled' WHERE target_id=? AND state IN ('pending','retry','sending')`, now.UnixMilli(), targetID)
	if err != nil {
		return 0, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE notification_attempts SET state='suppressed',finished_at=?,error_class='target_disabled' WHERE state='sending' AND delivery_id IN (SELECT id FROM notification_deliveries WHERE target_id=? AND state='suppressed')`, now.UnixMilli(), targetID); err != nil {
		return 0, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

// AcceptedNotificationTargets returns only recipients that accepted a firing
// notification in this incident generation. A recovery cannot enroll new targets.
func (s *Store) AcceptedNotificationTargets(ctx context.Context, incidentID string) ([]NotificationTarget, error) {
	if incidentID == "" {
		return []NotificationTarget{}, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT d.target_id,d.channel FROM notification_deliveries d JOIN notification_events e ON e.id=d.event_id WHERE e.incident_id=? AND e.transition='firing' AND d.state='accepted' ORDER BY d.target_id`, incidentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]NotificationTarget, 0)
	for rows.Next() {
		var target NotificationTarget
		if err := rows.Scan(&target.ID, &target.Channel); err != nil {
			return nil, err
		}
		items = append(items, target)
	}
	return items, rows.Err()
}

// SupersedeNotificationIncident invalidates queued and leased firing messages.
// A provider request already in flight cannot be recalled. The old lease cannot
// later overwrite suppression, and the next occurrence has a separate event ID.
func (s *Store) SupersedeNotificationIncident(ctx context.Context, incidentID string, now time.Time) (int64, error) {
	if incidentID == "" {
		return 0, ErrInvalidNotification
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `UPDATE notification_deliveries SET state='suppressed',updated_at=?,lease_token='',lease_until=NULL,last_error='superseded' WHERE event_id IN (SELECT id FROM notification_events WHERE incident_id=? AND transition='firing') AND state IN ('pending','retry','sending')`, now.UnixMilli(), incidentID)
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE notification_attempts SET state='suppressed',finished_at=?,error_class='superseded' WHERE state='sending' AND delivery_id IN (SELECT d.id FROM notification_deliveries d JOIN notification_events e ON e.id=d.event_id WHERE e.incident_id=? AND d.state='suppressed' AND d.last_error='superseded')`, now.UnixMilli(), incidentID); err != nil {
		return 0, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

func (s *Store) NotificationQueueStats(ctx context.Context, now time.Time) (NotificationQueueStats, error) {
	var stats NotificationQueueStats
	rows, err := s.db.QueryContext(ctx, `SELECT state,COUNT(*),MIN(created_at) FROM notification_deliveries GROUP BY state`)
	if err != nil {
		return stats, err
	}
	for rows.Next() {
		var state string
		var count int
		var oldest int64
		if err := rows.Scan(&state, &count, &oldest); err != nil {
			rows.Close()
			return stats, err
		}
		switch state {
		case "pending", "retry":
			stats.Pending += count
		case "sending":
			stats.Sending += count
		case "accepted":
			stats.Accepted += count
		case "failed":
			stats.Failed += count
		case "expired":
			stats.Expired += count
		case "suppressed":
			stats.Suppressed += count
		}
		if state == "pending" || state == "retry" || state == "sending" {
			at := time.UnixMilli(oldest).UTC()
			if stats.OldestPendingAt == nil || at.Before(*stats.OldestPendingAt) {
				stats.OldestPendingAt = &at
			}
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return stats, err
	}
	rows.Close()
	err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM notification_sources WHERE processed_at IS NULL`).Scan(&stats.PendingSources)
	return stats, err
}

// CleanupNotifications never removes queued work. Source evidence stays until
// projection acknowledged it; the ordinary job retention also honors this hold.
func (s *Store) CleanupNotifications(ctx context.Context, eventCutoff, attemptCutoff time.Time) (NotificationCleanupResult, error) {
	var result NotificationCleanupResult
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	// An open incident retains accepted firing recipients beyond ordinary history
	// retention, otherwise a long-running fault could no longer deliver recovery.
	const closedEvents = `SELECT e.id FROM notification_events e WHERE e.created_at<?
 AND (e.incident_id='' OR EXISTS (SELECT 1 FROM notification_events resolved WHERE resolved.incident_id=e.incident_id AND resolved.transition='resolved'))
 AND NOT EXISTS (SELECT 1 FROM notification_deliveries live WHERE live.event_id=e.id AND live.state IN ('pending','retry','sending'))`
	steps := []struct {
		statement string
		args      []any
		count     *int64
	}{
		{`DELETE FROM notification_attempts WHERE started_at<? AND state!='sending'`, []any{attemptCutoff.UnixMilli()}, &result.Attempts},
		{`DELETE FROM notification_attempts WHERE delivery_id IN (SELECT d.id FROM notification_deliveries d WHERE d.event_id IN (` + closedEvents + `))`, []any{eventCutoff.UnixMilli()}, &result.Attempts},
		{`DELETE FROM notification_deliveries WHERE event_id IN (` + closedEvents + `)`, []any{eventCutoff.UnixMilli()}, &result.Deliveries},
		{`DELETE FROM notification_events WHERE id IN (` + closedEvents + `) AND NOT EXISTS (SELECT 1 FROM notification_deliveries WHERE event_id=notification_events.id)`, []any{eventCutoff.UnixMilli()}, &result.Events},
		{`DELETE FROM notification_sources WHERE processed_at IS NOT NULL AND processed_at<?`, []any{eventCutoff.UnixMilli()}, &result.Sources},
	}
	for _, step := range steps {
		r, err := tx.ExecContext(ctx, step.statement, step.args...)
		if err != nil {
			return NotificationCleanupResult{}, err
		}
		n, err := r.RowsAffected()
		if err != nil {
			return NotificationCleanupResult{}, err
		}
		*step.count += n
	}
	return result, tx.Commit()
}

func scanNotificationDeliveries(rows *sql.Rows) ([]NotificationDelivery, error) {
	defer rows.Close()
	items := make([]NotificationDelivery, 0)
	for rows.Next() {
		var item NotificationDelivery
		var created, updated, deadline, next int64
		var lease sql.NullInt64
		var envelope string
		if err := rows.Scan(&item.ID, &item.EventID, &item.TargetID, &item.Channel, &item.State, &created, &updated, &deadline, &next, &item.Attempts, &item.LeaseToken, &lease, &item.LastError, &item.HTTPStatus, &envelope, &item.Event.PayloadJSON); err != nil {
			return nil, err
		}
		payload := item.Event.PayloadJSON
		if err := json.Unmarshal([]byte(envelope), &item.Event); err != nil {
			return nil, fmt.Errorf("decode notification envelope: %w", err)
		}
		item.Event.PayloadJSON = payload
		item.CreatedAt = time.UnixMilli(created).UTC()
		item.UpdatedAt = time.UnixMilli(updated).UTC()
		item.Deadline = time.UnixMilli(deadline).UTC()
		item.NextAttemptAt = time.UnixMilli(next).UTC()
		if lease.Valid {
			at := time.UnixMilli(lease.Int64).UTC()
			item.LeaseUntil = &at
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func notificationID() (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	return "ntf_" + hex.EncodeToString(value[:]), nil
}

func notificationLimit(value, max int) int {
	if value <= 0 {
		return max
	}
	if value > max {
		return max
	}
	return value
}

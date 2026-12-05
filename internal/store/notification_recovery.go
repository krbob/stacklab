package store

import (
	"context"
	"time"
)

// ResetNotificationRecovery is performed before workers start on a supported
// state restore. A snapshot must never revive a previously revoked device or
// replay its historical delivery backlog, even on the same machine-id.
func (s *Store) ResetNotificationRecovery(ctx context.Context, settingsJSON string, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `INSERT INTO app_settings(key,value_json,updated_at) VALUES('notifications_v3',?,?) ON CONFLICT(key) DO UPDATE SET value_json=excluded.value_json,updated_at=excluded.updated_at`, settingsJSON, now.UTC().Format(time.RFC3339Nano)); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE notification_push_state SET generation=generation+1 WHERE id=1`); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE notification_deliveries SET state='suppressed',last_error='state_restored',lease_token='',lease_until=NULL,updated_at=? WHERE state IN ('pending','retry','sending','failed')`, now.UnixMilli()); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE notification_sources SET processed_at=? WHERE processed_at IS NULL`, now.UnixMilli()); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO app_settings(key,value_json,updated_at) VALUES('notification_restore_notice_v1','{"review_required":true}',?) ON CONFLICT(key) DO UPDATE SET value_json=excluded.value_json,updated_at=excluded.updated_at`, now.UTC().Format(time.RFC3339Nano)); err != nil {
		return err
	}
	return tx.Commit()
}

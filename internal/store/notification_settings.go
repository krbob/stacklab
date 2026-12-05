package store

import (
	"context"
	"time"
)

// SaveNotificationSettings publishes the private-file references and removes
// obsolete plaintext settings together. Files are durable before this call;
// failure leaves the previous complete configuration available for retry.
func (s *Store) SaveNotificationSettings(ctx context.Context, payload string, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `INSERT INTO app_settings(key,value_json,updated_at) VALUES('notifications_v3',?,?)
 ON CONFLICT(key) DO UPDATE SET value_json=excluded.value_json,updated_at=excluded.updated_at`, payload, now.UTC().Format(time.RFC3339Nano)); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM app_settings WHERE key IN ('notifications_v2','notifications_webhook_v1')`); err != nil {
		return err
	}
	return tx.Commit()
}

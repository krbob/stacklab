package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// CompareAndSetAppSettingWithGuard fences a reviewed inherited setting against
// both a concurrent override edit and a concurrent defaults edit in one statement.
func (s *Store) CompareAndSetAppSettingWithGuard(ctx context.Context, key, value, expectedRevision, guardKey, guardRevision string, updatedAt time.Time) (bool, error) {
	var result sql.Result
	var err error
	next := updatedAt.UTC().Format(time.RFC3339Nano)
	if expectedRevision == "" {
		result, err = s.db.ExecContext(ctx, `INSERT INTO app_settings(key,value_json,updated_at)
		 SELECT ?,?,? WHERE COALESCE((SELECT updated_at FROM app_settings WHERE key=?),'')=?
		 ON CONFLICT(key) DO NOTHING`, key, value, next, guardKey, guardRevision)
	} else {
		result, err = s.db.ExecContext(ctx, `UPDATE app_settings SET value_json=?,updated_at=?
		 WHERE key=? AND updated_at=? AND COALESCE((SELECT updated_at FROM app_settings WHERE key=?),'')=?`, value, next, key, expectedRevision, guardKey, guardRevision)
	}
	if err != nil {
		return false, fmt.Errorf("conditionally store guarded app setting %q: %w", key, err)
	}
	count, err := result.RowsAffected()
	return count == 1, err
}

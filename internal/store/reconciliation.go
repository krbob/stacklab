package store

import (
	"context"
	"time"
)

// ReconcileDeployment commits evidence, the file baseline and its audit event
// together. Never resurrect a missing receipt or apply an obsolete policy.
func (s *Store) ReconcileDeployment(ctx context.Context, key, revision, receipt string, guards map[string]string, previous, next StackDeployBaseline, event AuditEntry) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `UPDATE app_settings SET value_json=?,updated_at=?
 WHERE key=? AND updated_at=? AND EXISTS (SELECT 1 FROM stack_deploy_baselines
 WHERE stack_id=? AND compose_sha256=? AND env_sha256=? AND env_exists=? AND last_deployed_at=?)`,
		receipt, next.LastDeployedAt.UTC().Format(time.RFC3339Nano), key, revision, next.StackID, previous.ComposeSHA256, previous.EnvSHA256, boolInt(previous.EnvExists), previous.LastDeployedAt.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return false, err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return false, err
	}
	for key, want := range guards {
		var current string
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT updated_at FROM app_settings WHERE key=?),'')`, key).Scan(&current); err != nil || current != want {
			return false, err
		}
	}
	if err := upsertStackDeployBaseline(ctx, tx, next); err != nil {
		return false, err
	}
	if err := createAuditEntry(ctx, tx, event); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

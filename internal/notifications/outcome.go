package notifications

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"stacklab/internal/store"
)

func (s *Service) enrichOutcome(ctx context.Context, job store.Job, p *WebhookPayload) error {
	if job.Action == "update_stacks" && job.State != "succeeded" && job.Workflow != nil {
		restored, dataRestored, failed, blocked := 0, 0, 0, 0
		for _, step := range job.Workflow.Steps {
			if step.Action == "rollback_images" || step.Action == "rollback_images_and_data" {
				if step.State == "succeeded" {
					restored++
					if step.DataRestored {
						dataRestored++
					}
				}
				if step.State == "failed" || step.State == "timed_out" {
					failed++
				}
			}
			if step.Action == "backup_before" && step.State == "failed" {
				blocked++
			}
		}
		if failed > 0 {
			p.Summary = fmt.Sprintf("Image update failed; recovery failed for %d stack(s). Inspect affected services.", failed)
			p.Severity = "critical"
		} else if restored > 0 {
			p.Summary = fmt.Sprintf("Image update failed; previous images were restored and verified for %d stack(s).", restored)
			if dataRestored > 0 {
				p.Summary = fmt.Sprintf("Image update failed; previous images were restored and verified for %d stack(s), including approved pre-update data for %d stack(s).", restored, dataRestored)
			}
			p.Severity = "error"
		} else if blocked > 0 {
			p.Summary = "Image update could not proceed for protected stacks because the required backup failed."
			p.Severity = "error"
		}
	}
	if !strings.HasPrefix(job.Action, "backup_") {
		return nil
	}
	if job.Action != "backup_run" && job.Action != "backup_retry" {
		return nil
	}
	raw, found, err := s.store.AppSetting(ctx, "backup.v1")
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	var state struct {
		Runs map[string]struct {
			JobID        string `json:"job_id"`
			PlanID       string `json:"plan_id"`
			PlanName     string `json:"plan_name"`
			CaptureState string `json:"capture_state"`
			Copies       []struct {
				State        string     `json:"state"`
				Verification string     `json:"verification"`
				VerifiedAt   *time.Time `json:"verified_at"`
				SnapshotID   string     `json:"snapshot_id"`
				Retention    string     `json:"retention"`
			} `json:"copies"`
		} `json:"runs"`
	}
	if err := json.Unmarshal([]byte(raw), &state); err != nil {
		return err
	}
	for _, run := range state.Runs {
		if run.JobID != job.ID {
			continue
		}
		verified, retentionFailed := 0, 0
		for _, copy := range run.Copies {
			if copy.State == "succeeded" && copy.Verification == "recovery_objects_verified" && copy.VerifiedAt != nil && copy.SnapshotID != "" {
				verified++
			}
			if copy.Retention == "failed" {
				retentionFailed++
			}
		}
		name := boundedText(run.PlanName, 120)
		if job.State == "failed" || job.State == "timed_out" {
			if len(run.Copies) > 0 && verified == len(run.Copies) && retentionFailed > 0 {
				p.Summary = fmt.Sprintf("Backup %s: %d copies verified; retention failed for %d destination(s).", name, verified, retentionFailed)
				p.Severity = "warning"
			} else {
				p.Summary = fmt.Sprintf("Backup %s did not complete: %d of %d copies verified. Open the run for capture, transfer and recovery details.", name, verified, len(run.Copies))
				p.Severity = "error"
			}
		}
		p.ResourceID = "backup_plan:" + run.PlanID
		break
	}
	return nil
}

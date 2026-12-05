package notifications

import (
	"strings"
	"testing"

	"stacklab/internal/store"
)

func TestUpdateRecoveryOutcomeDistinguishesRestoredDataAndFailures(t *testing.T) {
	for _, tc := range []struct {
		name, state        string
		data               bool
		severity, contains string
	}{
		{"image sibling", "succeeded", false, "error", "previous images were restored"},
		{"approved data", "succeeded", true, "error", "approved pre-update data"},
		{"failed after data", "failed", true, "critical", "recovery failed"},
		{"timed out", "timed_out", false, "critical", "recovery failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			job := store.Job{Action: "update_stacks", State: "failed", Workflow: &store.JobWorkflow{Steps: []store.JobWorkflowStep{{Action: "rollback_images_and_data", State: tc.state, DataRestored: tc.data}}}}
			p := WebhookPayload{}
			if err := (&Service{}).enrichOutcome(t.Context(), job, &p); err != nil {
				t.Fatal(err)
			}
			if p.Severity != tc.severity || !strings.Contains(p.Summary, tc.contains) {
				t.Fatalf("unexpected outcome: %+v", p)
			}
			if !tc.data && strings.Contains(p.Summary, "pre-update data") {
				t.Fatalf("claimed data recovery: %s", p.Summary)
			}
		})
	}
}

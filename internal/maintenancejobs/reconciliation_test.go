package maintenancejobs

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"stacklab/internal/jobs"
	"stacklab/internal/stacks"
)

type reviewingReader struct {
	*fakeSelectedRecoveryReader
	requests        []stacks.ReconciliationRequest
	blocked, manual bool
}

func (r *reviewingReader) ReviewMaintenanceRollbackEligibility(context.Context, string, []string) (map[string]stacks.MaintenanceRollbackEligibility, error) {
	result := map[string]stacks.MaintenanceRollbackEligibility{"app": {ConfigurationDriftOnly: true, Reasons: []string{"drift"}}, "db": {Eligible: true}}
	if r.blocked {
		result["db"] = stacks.MaintenanceRollbackEligibility{Reasons: []string{"unhealthy"}}
	}
	return result, nil
}
func (r *reviewingReader) ReviewDeployment(context.Context, string, map[string]string) (stacks.DeploymentReview, error) {
	return stacks.DeploymentReview{Status: "ready", Revision: strings.Repeat("a", 64), ManualOnly: r.manual}, nil
}
func (r *reviewingReader) AcceptDeployment(_ context.Context, _ string, req stacks.ReconciliationRequest) (stacks.DeploymentReview, error) {
	r.requests = append(r.requests, req)
	if req.Automatic && r.manual {
		return stacks.DeploymentReview{ManualOnly: true}, stacks.ErrReconciliationChanged
	}
	return stacks.DeploymentReview{Status: "accepted"}, nil
}

func setReconciliation(t *testing.T, s *Service, mode string) {
	t.Helper()
	defaults, err := s.GetUpdateProtectionDefaults(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defaults.Reconciliation = mode
	if _, err := s.SetUpdateProtectionDefaults(t.Context(), defaults); err != nil {
		t.Fatal(err)
	}
}

func TestAutomaticReconciliationPreservesRecoveryAndFailsClosed(t *testing.T) {
	for _, test := range []struct {
		name, mode string
		attempts   int
		success    bool
	}{
		{"verified", "automatic", 1, true}, {"needs approval", "automatic", 1, false},
		{"partial", "automatic", 0, false}, {"other blocker", "automatic", 0, false},
		{"policy changed", "automatic", 0, false}, {"manual default", "review", 0, false}, {"strict", "strict", 0, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, old, b := recoveryMaintenance(t)
			r := &reviewingReader{fakeSelectedRecoveryReader: old, blocked: test.name == "other blocker", manual: test.name == "needs approval"}
			s.stackReader = r
			setReconciliation(t, s, test.mode)
			req := UpdateRequest{Target: UpdateTarget{Mode: "selected", StackIDs: []string{"demo"}}, Trigger: "scheduled"}
			if test.name == "partial" {
				req.Target.ExcludedServices = map[string][]string{"demo": {"db"}}
			}
			job, run, err := s.StartUpdate(t.Context(), req, "scheduler")
			if err != nil {
				t.Fatal(err)
			}
			if len(r.requests) > 0 {
				t.Fatal("admission modified deployment evidence")
			}
			if test.name == "policy changed" {
				setReconciliation(t, s, "strict")
			}
			result, err := s.ExecuteUpdate(t.Context(), job, run)
			if err != nil || (result.State == "succeeded") != test.success || len(r.requests) != test.attempts {
				t.Fatalf("state=%s calls=%d error=%v %s", result.State, len(r.requests), err, result.ErrorMessage)
			}
			if test.success {
				request := r.requests[0]
				if !request.Automatic || request.Job.ID != job.ID || len(request.Guards) != 2 || b.prepared != 1 || b.released != 1 || !slices.Equal(r.required, []string{"app", "db"}) || !b.request.AllowDataLoss {
					t.Fatalf("unexpected protection scope: %+v %+v", request, b)
				}
			} else if b.prepared != 0 || len(r.stepCalls) > 0 {
				t.Fatalf("blocked update continued: %+v", r.stepCalls)
			}
		})
	}
}

func TestReconciliationReviewAndStackLease(t *testing.T) {
	ctx := t.Context()
	s, old, _ := recoveryMaintenance(t)
	r := &reviewingReader{fakeSelectedRecoveryReader: old}
	s.stackReader = r
	review, err := s.ReviewDeployment(ctx, "demo")
	if err != nil || review.Status != "ready" || len(r.requests) != 0 {
		t.Fatalf("manual default: %+v %v", review, err)
	}
	job, err := s.jobs.Start(ctx, "demo", "up", "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AcceptDeployment(ctx, "demo", review.Revision); !errors.Is(err, jobs.ErrResourceConflict) {
		t.Fatalf("stack lease: %v", err)
	}
	if _, err := s.jobs.FinishSucceeded(ctx, job); err != nil {
		t.Fatal(err)
	}
	setReconciliation(t, s, "strict")
	strict, err := s.ReviewDeployment(ctx, "demo")
	if err != nil || strict.Status != "blocked" || strict.Revision != "" {
		t.Fatalf("strict review: %+v %v", strict, err)
	}
	if _, err := s.AcceptDeployment(ctx, "demo", review.Revision); !errors.Is(err, stacks.ErrReconciliationChanged) || len(r.requests) != 0 {
		t.Fatalf("strict acceptance: %v", err)
	}
	setReconciliation(t, s, "review")
	if _, err := s.AcceptDeployment(ctx, "demo", review.Revision); err != nil || len(r.requests) != 1 || r.requests[0].Automatic {
		t.Fatalf("manual acceptance: %v", err)
	}
}

func TestReconciliationDefaultsRemainCompatible(t *testing.T) {
	s := newMaintenanceTestService(t, fakeMaintenanceReader())
	setReconciliation(t, s, "strict")
	saved, _ := s.GetUpdateProtectionDefaults(t.Context())
	saved.Reconciliation = "unknown"
	if _, err := s.SetUpdateProtectionDefaults(t.Context(), saved); !errors.Is(err, ErrInvalidUpdateProtection) {
		t.Fatalf("invalid mode: %v", err)
	}
	saved.Reconciliation = ""
	saved.Mode = ProtectionImage
	got, err := s.SetUpdateProtectionDefaults(t.Context(), saved)
	if err != nil || got.Reconciliation != "strict" {
		t.Fatalf("legacy write changed strict mode: %+v %v", got, err)
	}
}

func TestReviewBlocksOnlySelectedImageServiceWithDrift(t *testing.T) {
	s, old, _ := recoveryMaintenance(t)
	r := &reviewingReader{fakeSelectedRecoveryReader: old}
	s.stackReader = r
	if _, err := s.SetUpdateProtection(t.Context(), "demo", UpdateProtectionPolicy{Mode: ProtectionImage}); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ exclude, want string }{{"db", "failed"}, {"app", "succeeded"}} {
		req := UpdateRequest{Target: UpdateTarget{Mode: "selected", StackIDs: []string{"demo"}, ExcludedServices: map[string][]string{"demo": {test.exclude}}}}
		job, err := s.RunUpdate(t.Context(), req, "local")
		if err != nil || job.State != test.want || len(r.requests) > 0 {
			t.Fatalf("exclude %s: %v %s", test.exclude, err, job.State)
		}
	}
}

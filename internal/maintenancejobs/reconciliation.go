package maintenancejobs

import (
	"context"
	"fmt"
	"maps"
	"regexp"

	"stacklab/internal/stacks"
	"stacklab/internal/store"
)

const (
	ReconciliationStrict    = "strict"
	ReconciliationReview    = "review"
	ReconciliationAutomatic = "automatic"
)

func validReconciliation(mode string) bool {
	return mode == ReconciliationStrict || mode == ReconciliationReview || mode == ReconciliationAutomatic
}

type deploymentReconciler interface {
	ReviewDeployment(context.Context, string, map[string]string) (stacks.DeploymentReview, error)
	AcceptDeployment(context.Context, string, stacks.ReconciliationRequest) (stacks.DeploymentReview, error)
}

func rawRevision(revision string) string {
	if revision == initialProtectionRevision {
		return ""
	}
	return revision
}

func (p UpdateProtectionPolicy) reconciliationGuards(id string) map[string]string {
	return map[string]string{store.StackUpdateProtectionKey(id): rawRevision(p.Revision), updateProtectionDefaultsKey: rawRevision(p.DefaultsRevision)}
}

func (s *Service) ReviewDeployment(ctx context.Context, id string) (stacks.DeploymentReview, error) {
	policy, err := s.loadUpdateProtection(ctx, id)
	if err != nil {
		return stacks.DeploymentReview{}, err
	}
	reader, ok := s.stackReader.(deploymentReconciler)
	if !ok {
		return stacks.DeploymentReview{}, stacks.ErrInvalidState
	}
	review, err := reader.ReviewDeployment(ctx, id, policy.reconciliationGuards(id))
	if err == nil && review.Status == "ready" && (policy.reconciliation == ReconciliationStrict || policy.policyBlocked) {
		review.Status, review.Revision = "blocked", ""
		review.Reason = "Resolve the update protection requirements before accepting a deployment."
		if policy.reconciliation == ReconciliationStrict {
			review.Reason = "Strict mode requires Deploy in Stacklab. Change the mode in Settings → Updates to allow review."
		}
	}
	return review, err
}

var reviewRevision = regexp.MustCompile(`^[a-f0-9]{64}$`)

func (s *Service) AcceptDeployment(ctx context.Context, id, revision string) (stacks.DeploymentReview, error) {
	if !stacks.IsValidStackID(id) {
		return stacks.DeploymentReview{}, stacks.ErrNotFound
	}
	if !reviewRevision.MatchString(revision) {
		return stacks.DeploymentReview{}, fmt.Errorf("%w: review the current deployment first", ErrInvalidUpdateProtection)
	}
	reader, ok := s.stackReader.(deploymentReconciler)
	if !ok {
		return stacks.DeploymentReview{}, stacks.ErrInvalidState
	}
	job, err := s.jobs.Start(ctx, id, "reconcile_deployment", "local")
	if err != nil {
		return stacks.DeploymentReview{}, err
	}
	// Hold the normal stack lease through inspection and the guarded commit.
	var review stacks.DeploymentReview
	policy, err := s.loadUpdateProtection(ctx, id)
	if err == nil {
		if policy.reconciliation == ReconciliationStrict || policy.policyBlocked {
			err = stacks.ErrReconciliationChanged
		} else {
			review, err = reader.AcceptDeployment(ctx, id, stacks.ReconciliationRequest{Job: job, Guards: policy.reconciliationGuards(id), Revision: revision})
		}
	}
	finish, cancel := jobFinalizationContext()
	defer cancel()
	if err != nil {
		failed, finishErr := s.jobs.FinishFailed(finish, job, "reconciliation_failed", "The deployment could not be accepted. Review it again.")
		if finishErr == nil {
			_ = s.audit.RecordStackJob(finish, failed)
		}
		return review, err
	}
	_, err = s.jobs.FinishSucceeded(finish, job)
	return review, err
}

func (s *Service) autoReconcile(ctx context.Context, job store.Job, id string, guards map[string]string) error {
	reader, ok := s.stackReader.(deploymentReconciler)
	if !ok {
		return stacks.ErrInvalidState
	}
	policy, err := s.loadUpdateProtection(ctx, id)
	if err != nil {
		return err
	}
	if !policy.driftOnly || policy.reconciliation != ReconciliationAutomatic || !maps.Equal(guards, policy.reconciliationGuards(id)) {
		return stacks.ErrReconciliationChanged
	}
	review, err := reader.AcceptDeployment(ctx, id, stacks.ReconciliationRequest{Automatic: true, Job: job, Guards: guards})
	if err != nil {
		if review.ManualOnly {
			return fmt.Errorf("review the external deployment in Backups before updating %s", id)
		}
		return fmt.Errorf("external deployment requires review for %s: %w", id, err)
	}
	return nil
}

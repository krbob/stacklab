package stacks

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"
)

// MaintenanceRollbackEligibility is a current observation, not an authorization
// to skip preparation. Preparation repeats these checks against its own baseline.
type MaintenanceRollbackEligibility struct {
	ConfigurationDriftOnly bool
	Eligible               bool
	Reasons                []string
}

type rollbackEligibilityReview struct {
	services  []string
	canonical map[string]string
	reasons   map[string][]string
	drifted   []string
	summary   string
}

// ReviewMaintenanceRollbackEligibility observes readiness and Compose identities
// without pinning images, writing archives, stopping containers or modifying data.
func (s *ServiceReader) ReviewMaintenanceRollbackEligibility(ctx context.Context, stackID string, names []string) (map[string]MaintenanceRollbackEligibility, error) {
	result := map[string]MaintenanceRollbackEligibility{}
	if names != nil && len(names) == 0 {
		return result, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	baseline, _, err := s.CaptureMaintenanceHealth(ctx, stackID, names)
	if err != nil {
		return nil, errors.New("Could not verify current readiness and deployed Compose configuration for image recovery.")
	}
	review, err := s.reviewMaintenanceRollbackBaseline(ctx, baseline, names)
	if err != nil {
		return nil, err
	}
	for name := range baseline.targets {
		result[name] = MaintenanceRollbackEligibility{ConfigurationDriftOnly: slices.Contains(review.drifted, name), Eligible: slices.Contains(review.services, name), Reasons: slices.Clone(review.reasons[name])}
	}
	return result, nil
}

func (s *ServiceReader) reviewMaintenanceRollbackBaseline(ctx context.Context, baseline MaintenanceHealthBaseline, selected []string) (rollbackEligibilityReview, error) {
	resolved, err := s.maintenanceHealthConfig(ctx, baseline.stackID, baseline.serviceNames)
	if err != nil || contentSHA256(string(resolved)) != baseline.configDigest {
		return rollbackEligibilityReview{}, errors.New("Compose configuration changed since the pre-update health check")
	}
	canonical, prior, hashErr := s.rollbackConfigHashes(ctx, baseline, resolved)
	if hashErr == nil {
		baseline, prior, hashErr = s.verifyMaintenanceConfiguration(ctx, baseline, resolved, prior)
	}
	if ctx.Err() != nil {
		return rollbackEligibilityReview{}, ctx.Err()
	}
	return evaluateRollbackEligibility(baseline, selected, canonical, prior, hashErr), nil
}

// This pure decision is shared by review and real image preparation. Keep the
// stricter data recovery requirements in the caller: image-only mode can skip
// ineligible services, while a data group requires every protected original.
func evaluateRollbackEligibility(baseline MaintenanceHealthBaseline, selected []string, canonical, prior map[string]string, hashErr error) rollbackEligibilityReview {
	review := rollbackEligibilityReview{canonical: canonical, reasons: map[string][]string{}}
	var skipped, unverifiable []string
	for _, name := range slices.Sorted(maps.Keys(baseline.targets)) {
		if selected != nil && !slices.Contains(selected, name) {
			continue
		}
		health, target := baseline.before[name], baseline.targets[name]
		var reasons []string
		if !health.ready || health.unverified || health.instances == 0 {
			reasons = append(reasons, "Current running replicas do not have confirmed readiness for image recovery.")
		}
		if health.instances != health.containerCount || (target.explicitScale && target.replicas != health.instances) || !rollbackImageID.MatchString(health.imageID) {
			reasons = append(reasons, "The running replica count or uniform original image identity is not verified.")
		}
		if target.completionExpected {
			reasons = append(reasons, "Completion-only services are not eligible for automatic image recovery.")
		}
		if target.externalDefinitions {
			reasons = append(reasons, "Compose secrets or configs prevent verifying the complete deployed configuration for automatic image recovery.")
		}
		if hashErr != nil || !validServiceHash.MatchString(health.configHash) || canonical[name] == "" {
			reasons = append(reasons, "The deployed Compose configuration hash could not be verified.")
		}
		if health.resourceDrift || (hashErr == nil && canonical[name] != "" && validServiceHash.MatchString(health.configHash) && health.configHash != canonical[name] && health.configHash != prior[name]) {
			reasons = append(reasons, "The working Compose configuration differs from the deployed configuration.")
		}
		review.reasons[name] = reasons
		switch {
		case !health.ready || health.unverified || health.instances == 0 || target.completionExpected || health.instances != health.containerCount || (target.explicitScale && target.replicas != health.instances) || !rollbackImageID.MatchString(health.imageID):
			skipped = append(skipped, name)
		case hashErr != nil || !validServiceHash.MatchString(health.configHash) || canonical[name] == "" || target.externalDefinitions:
			unverifiable = append(unverifiable, name)
		case health.resourceDrift || (health.configHash != canonical[name] && health.configHash != prior[name]):
			review.drifted = append(review.drifted, name)
		default:
			review.services = append(review.services, name)
		}
	}
	if len(skipped) > 0 {
		review.summary = "No verified uniform running image for " + strings.Join(skipped, ", ") + ". "
	}
	if len(review.drifted) > 0 {
		review.summary += "Working Compose configuration differs from the deployed configuration for " + strings.Join(review.drifted, ", ") + ". These services are excluded from image rollback. "
	}
	if len(unverifiable) > 0 {
		review.summary += "Could not verify the deployed Compose configuration for " + strings.Join(unverifiable, ", ") + ". These services are excluded from image rollback. "
	}
	return review
}

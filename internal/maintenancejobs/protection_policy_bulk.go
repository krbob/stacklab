package maintenancejobs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"stacklab/internal/stacks"
)

const maxProtectionBulkStacks = 200

type UpdateProtectionBulkTarget struct {
	Mode     string   `json:"mode"`
	StackIDs []string `json:"stack_ids,omitempty"`
}

type UpdateProtectionBulkPreviewRequest struct {
	Target          UpdateProtectionBulkTarget `json:"target"`
	Mode            string                     `json:"mode,omitempty"`
	DataLossConsent *bool                      `json:"data_loss_consent,omitempty"`
}

type UpdateProtectionBulkPreviewItem struct {
	StackID  string                 `json:"stack_id"`
	Policy   UpdateProtectionPolicy `json:"policy"`
	Warnings []string               `json:"warnings"`
	Error    string                 `json:"error,omitempty"`
}

type UpdateProtectionBulkPreview struct {
	Items []UpdateProtectionBulkPreviewItem `json:"items"`
}

type UpdateProtectionBulkApplyItem struct {
	StackID string                 `json:"stack_id"`
	Policy  UpdateProtectionPolicy `json:"policy"`
}

type UpdateProtectionBulkApplyRequest struct {
	Items []UpdateProtectionBulkApplyItem `json:"items"`
}

type UpdateProtectionBulkResultItem struct {
	StackID string                  `json:"stack_id"`
	Status  string                  `json:"status"`
	Policy  *UpdateProtectionPolicy `json:"policy,omitempty"`
	Error   string                  `json:"error,omitempty"`
}

type UpdateProtectionBulkResult struct {
	Items []UpdateProtectionBulkResultItem `json:"items"`
}

func (s *Service) protectionBulkTargets(ctx context.Context, target UpdateProtectionBulkTarget) ([]string, error) {
	var ids []string
	switch target.Mode {
	case "selected":
		ids = slices.Clone(target.StackIDs)
		if len(ids) == 0 {
			return nil, fmt.Errorf("%w: select at least one stack", ErrInvalidUpdateProtection)
		}
	case "all":
		if len(target.StackIDs) != 0 {
			return nil, fmt.Errorf("%w: all-stack review must not include a selection", ErrInvalidUpdateProtection)
		}
		list, err := s.stackReader.List(ctx, stacks.ListQuery{})
		if err != nil {
			return nil, err
		}
		for _, stack := range list.Items {
			if stack.RuntimeState != stacks.RuntimeStateOrphaned {
				ids = append(ids, stack.ID)
			}
		}
	default:
		return nil, fmt.Errorf("%w: target mode must be selected or all", ErrInvalidUpdateProtection)
	}
	if len(ids) > maxProtectionBulkStacks {
		return nil, fmt.Errorf("%w: review at most %d stacks at once", ErrInvalidUpdateProtection, maxProtectionBulkStacks)
	}
	seen := map[string]bool{}
	for _, id := range ids {
		if !stacks.IsValidStackID(id) || seen[id] {
			return nil, fmt.Errorf("%w: invalid or duplicate stack selection", ErrInvalidUpdateProtection)
		}
		seen[id] = true
	}
	slices.Sort(ids)
	return ids, nil
}

// Preview never edits a policy, selects a backup plan, changes its scope, or
// discards service overrides. Each result carries both reviewed CAS revisions.
func (s *Service) PreviewUpdateProtectionBulk(ctx context.Context, request UpdateProtectionBulkPreviewRequest) (UpdateProtectionBulkPreview, error) {
	result := UpdateProtectionBulkPreview{Items: []UpdateProtectionBulkPreviewItem{}}
	if request.Mode != "" && !validProtectionMode(request.Mode, true) {
		return result, fmt.Errorf("%w: unsupported recovery mode", ErrInvalidUpdateProtection)
	}
	ids, err := s.protectionBulkTargets(ctx, request.Target)
	if err != nil {
		return result, err
	}
	defaults, err := s.GetUpdateProtectionDefaults(ctx)
	if err != nil {
		return result, err
	}
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		item := UpdateProtectionBulkPreviewItem{StackID: id, Warnings: []string{}}
		detail, readErr := s.protectionDefinition(ctx, id)
		if readErr != nil {
			item.Error = "The stack definition is unavailable."
			result.Items = append(result.Items, item)
			continue
		}
		policy, _, readErr := s.readUpdateProtection(ctx, id)
		if readErr != nil {
			item.Error = "The saved update protection policy could not be read."
			result.Items = append(result.Items, item)
			continue
		}
		if request.Mode != "" {
			policy.Mode = request.Mode
		}
		if request.DataLossConsent != nil {
			policy.DataLossConsent = *request.DataLossConsent
		}
		item.Policy = s.resolveUpdateProtection(ctx, detail, policy, defaults)
		if len(policy.ServiceModes) != 0 {
			item.Warnings = append(item.Warnings, "Existing service overrides are preserved; the stack mode does not replace them.")
		}
		if policy.BackupPlanID != "" {
			item.Warnings = append(item.Warnings, "The existing backup plan and approved source selection are preserved.")
		}
		if item.Policy.RecoveryGroup != nil {
			item.Warnings = append(item.Warnings, "Data recovery restores the approved sources together and discards writes after the pre-update snapshot.")
		}
		if request.Mode != "" || request.DataLossConsent != nil {
			if _, validationErr := s.validateProtectionPolicy(ctx, detail, policy); validationErr != nil {
				item.Error = validationErr.Error()
			}
			explicitData := policy.Mode == ProtectionImageAndData
			for _, mode := range policy.ServiceModes {
				explicitData = explicitData || mode == ProtectionImageAndData
			}
			if explicitData && len(item.Policy.BlockedReasons) > 0 {
				item.Error = strings.Join(item.Policy.BlockedReasons, " ")
			}
		}
		item.Warnings = append(item.Warnings, item.Policy.BlockedReasons...)
		result.Items = append(result.Items, item)
	}
	return result, nil
}

// Apply uses the exact reviewed list, never resolves "all" again, and reports
// per-stack CAS conflicts without overwriting concurrent edits or plan changes.
func (s *Service) ApplyUpdateProtectionBulk(ctx context.Context, request UpdateProtectionBulkApplyRequest) (UpdateProtectionBulkResult, error) {
	result := UpdateProtectionBulkResult{Items: []UpdateProtectionBulkResultItem{}}
	if len(request.Items) == 0 || len(request.Items) > maxProtectionBulkStacks {
		return result, fmt.Errorf("%w: select 1 to %d reviewed stack policies", ErrInvalidUpdateProtection, maxProtectionBulkStacks)
	}
	seen := map[string]bool{}
	for _, item := range request.Items {
		if !stacks.IsValidStackID(item.StackID) || seen[item.StackID] || item.Policy.Revision == "" || item.Policy.DefaultsRevision == "" {
			return result, fmt.Errorf("%w: every stack needs unique identity and reviewed policy/default revisions", ErrInvalidUpdateProtection)
		}
		seen[item.StackID] = true
	}
	for _, item := range request.Items {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		policy, err := s.SetUpdateProtectionIfCurrent(ctx, item.StackID, item.Policy, &item.Policy.Revision)
		entry := UpdateProtectionBulkResultItem{StackID: item.StackID, Status: "applied", Policy: &policy}
		if err != nil {
			entry.Policy = nil
			entry.Status = "invalid"
			entry.Error = "Could not apply this stack policy. Review its definition and backup configuration."
			if errors.Is(err, ErrUpdateProtectionChanged) {
				entry.Status, entry.Error = "conflict", ErrUpdateProtectionChanged.Error()
			}
			if errors.Is(err, ErrInvalidUpdateProtection) {
				entry.Error = err.Error()
			}
		}
		result.Items = append(result.Items, entry)
	}
	return result, nil
}

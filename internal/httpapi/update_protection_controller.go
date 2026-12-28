package httpapi

import (
	"errors"
	"net/http"
	"time"

	"stacklab/internal/auth"
	"stacklab/internal/jobs"
	"stacklab/internal/maintenancejobs"
	"stacklab/internal/stacks"
)

func (c *maintenanceController) updateProtectionError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, maintenancejobs.ErrUpdateProtectionChanged):
		writeError(w, http.StatusConflict, "conflict", err.Error(), nil)
	case errors.Is(err, maintenancejobs.ErrInvalidUpdateProtection):
		writeError(w, http.StatusBadRequest, "validation_failed", err.Error(), nil)
	default:
		c.logger.Error("update protection configuration failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "Could not access update protection configuration.", nil)
	}
}

func protectionSameOrigin(w http.ResponseWriter, r *http.Request) bool {
	if auth.SameOrigin(r) {
		return true
	}
	writeError(w, http.StatusForbidden, "forbidden", "Cross-origin request rejected.", nil)
	return false
}

func (c *maintenanceController) handleUpdateProtectionDefaults(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		defaults, err := c.maintenanceJobs.GetUpdateProtectionDefaults(r.Context())
		if err != nil {
			c.updateProtectionError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, defaults)
		return
	}
	if !protectionSameOrigin(w, r) {
		return
	}
	var input maintenancejobs.UpdateProtectionDefaults
	if err := decodeJSON(w, r, &input); err != nil {
		writeDecodeJSONError(w, err)
		return
	}
	defaults, err := c.maintenanceJobs.SetUpdateProtectionDefaults(r.Context(), input)
	if err != nil {
		c.updateProtectionError(w, err)
		return
	}
	now := time.Now().UTC()
	if err := c.audit.RecordSystemEvent(r.Context(), "update_protection_defaults", "local", "succeeded", now, &now, map[string]any{"mode": defaults.Mode, "reconciliation": defaults.Reconciliation}); err != nil {
		c.logger.Warn("record update protection defaults audit failed", "err", err)
	}
	writeJSON(w, http.StatusOK, defaults)
}

func (c *maintenanceController) handleUpdateProtectionBulkPreview(w http.ResponseWriter, r *http.Request) {
	if !protectionSameOrigin(w, r) {
		return
	}
	var input maintenancejobs.UpdateProtectionBulkPreviewRequest
	if err := decodeJSON(w, r, &input); err != nil {
		writeDecodeJSONError(w, err)
		return
	}
	preview, err := c.maintenanceJobs.PreviewUpdateProtectionBulk(r.Context(), input)
	if err != nil {
		c.updateProtectionError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, preview)
}

func (c *maintenanceController) handleUpdateProtectionBulkApply(w http.ResponseWriter, r *http.Request) {
	if !protectionSameOrigin(w, r) {
		return
	}
	var input maintenancejobs.UpdateProtectionBulkApplyRequest
	if err := decodeJSON(w, r, &input); err != nil {
		writeDecodeJSONError(w, err)
		return
	}
	result, err := c.maintenanceJobs.ApplyUpdateProtectionBulk(r.Context(), input)
	if err != nil {
		c.updateProtectionError(w, err)
		return
	}
	for _, item := range result.Items {
		if item.Status != "applied" || item.Policy == nil {
			continue
		}
		now := time.Now().UTC()
		if err := c.audit.RecordSystemEvent(r.Context(), "update_protection", "local", "succeeded", now, &now, map[string]any{
			"stack_id": item.StackID, "mode": item.Policy.Mode, "service_modes": item.Policy.ServiceModes, "backup_plan_id": item.Policy.BackupPlanID,
			"backup_source_ids": item.Policy.BackupSourceIDs, "restore_source_ids": item.Policy.RestoreSourceIDs, "data_loss_consent": item.Policy.DataLossConsent, "bulk": true,
		}); err != nil {
			c.logger.Warn("record bulk update protection audit failed", "err", err)
		}
	}
	writeJSON(w, http.StatusOK, result)
}

func (c *maintenanceController) handleDeploymentReview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id := r.PathValue("stackId")
	var review stacks.DeploymentReview
	var err error
	if r.Method == http.MethodPost {
		if !protectionSameOrigin(w, r) {
			return
		}
		var input struct {
			Revision string `json:"revision"`
		}
		if err := decodeJSON(w, r, &input); err != nil {
			writeDecodeJSONError(w, err)
			return
		}
		review, err = c.maintenanceJobs.AcceptDeployment(r.Context(), id, input.Revision)
	} else {
		review, err = c.maintenanceJobs.ReviewDeployment(r.Context(), id)
	}
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, review)
	case errors.Is(err, stacks.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "Stack was not found.", nil)
	case errors.Is(err, jobs.ErrResourceConflict):
		writeError(w, http.StatusConflict, "stack_locked", "Another operation is using this stack. Review it again when the operation finishes.", nil)
	case errors.Is(err, stacks.ErrReconciliationChanged):
		writeError(w, http.StatusConflict, "conflict", "The deployment or protection settings changed. Review the current deployment again.", nil)
	default:
		c.updateProtectionError(w, err)
	}
}

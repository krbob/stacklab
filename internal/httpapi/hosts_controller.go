package httpapi

import (
	"context"
	"errors"
	"net/http"
	"time"

	"stacklab/internal/auth"
	"stacklab/internal/hosts"
)

func (h *systemController) handleHosts(w http.ResponseWriter, r *http.Request) {
	state, err := h.hosts.State(r.Context())
	if err != nil {
		h.hostsError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, state)
}

func (h *systemController) handleHostsEdit(apply bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !auth.SameOrigin(r) {
			writeError(w, http.StatusForbidden, "forbidden", "Cross-origin request rejected.", nil)
			return
		}
		var req hosts.Request
		if err := decodeJSONWithLimit(w, r, &req, 2<<20); err != nil {
			writeDecodeJSONErrorWithLimit(w, err, 2<<20)
			return
		}
		ctx := r.Context()
		if apply {
			if !h.workspaceWriteMu.TryLock() {
				writeError(w, http.StatusConflict, "operation_in_progress", "Wait for the other workspace operation to finish.", nil)
				return
			}
			defer h.workspaceWriteMu.Unlock()
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), 45*time.Second)
			defer cancel()
		}
		started := time.Now().UTC()
		preview, err := h.hosts.Review(ctx, req, apply)
		if apply {
			result := "succeeded"
			if err != nil {
				result = "failed"
			}
			finished := time.Now().UTC()
			if auditErr := h.audit.RecordSystemEvent(ctx, "apply_hosts", "local", result, started, &finished, map[string]any{"restore": req.Restore, "moved_lines": len(req.Move)}); auditErr != nil {
				h.logger.Warn("record hosts update failed", "err", auditErr)
			}
		}
		if err != nil {
			h.hostsError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, preview)
	}
}

func (h *systemController) hostsError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, hosts.ErrApply):
		h.logger.Error("hosts activation failed", "err", err)
		writeError(w, http.StatusConflict, "hosts_apply_failed", hosts.ErrApply.Error(), nil)
	case errors.Is(err, hosts.ErrInvalid):
		writeError(w, http.StatusBadRequest, "validation_failed", err.Error(), nil)
	case errors.Is(err, hosts.ErrConflict), errors.Is(err, hosts.ErrDisabled):
		writeError(w, http.StatusConflict, "hosts_unavailable", err.Error(), nil)
	default:
		h.logger.Error("hosts configuration failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "Check permissions and file types for /etc/hosts and config/host/hosts.", nil)
	}
}

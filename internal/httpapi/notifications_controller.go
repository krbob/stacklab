package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"stacklab/internal/auth"
	"stacklab/internal/notifications"
	"stacklab/internal/push"
	"stacklab/internal/store"
)

const pushBindingCookieName = "stacklab_push_device"

type notificationsController struct{ *Handler }

func (c *notificationsController) registerRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/notifications/deliveries", c.withAuth(c.history))
	mux.HandleFunc("POST /api/notifications/deliveries/{id}/retry", c.withAuth(c.retry))
	mux.HandleFunc("POST /api/settings/notifications/monitoring-token", c.withAuth(c.monitoringToken))
	mux.HandleFunc("POST /api/integrations/alertmanager/events", c.monitoringEvents)
	mux.HandleFunc("GET /api/notifications/push/capabilities", c.withAuth(c.pushCapabilities))
	mux.HandleFunc("GET /api/notifications/push/devices", c.withAuth(c.pushDevices))
	mux.HandleFunc("POST /api/notifications/push/devices", c.withAuth(c.pushEnroll))
	mux.HandleFunc("DELETE /api/notifications/push/devices", c.withAuth(c.pushRevokeAll))
	mux.HandleFunc("DELETE /api/notifications/push/devices/{id}", c.withAuth(c.pushRevoke))
	mux.HandleFunc("POST /api/notifications/push/devices/{id}/test", c.withAuth(c.pushTest))
}

func sameOriginMutation(w http.ResponseWriter, r *http.Request) bool {
	if !auth.SameOrigin(r) {
		writeError(w, http.StatusForbidden, "forbidden", "Cross-origin request rejected.", nil)
		return false
	}
	return true
}
func (c *notificationsController) auditAction(r *http.Request, action, result string, details map[string]any) {
	now := time.Now().UTC()
	if err := c.audit.RecordSystemEvent(r.Context(), action, "local", result, now, &now, details); err != nil {
		c.logger.Warn("record notification action audit failed", "action", action)
	}
}
func (c *notificationsController) history(w http.ResponseWriter, r *http.Request) {
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 || value > 200 {
			writeError(w, 400, "validation_failed", "Limit must be between 1 and 200.", nil)
			return
		}
		limit = value
	}
	state := r.URL.Query().Get("state")
	if state != "" && !slices.Contains([]string{"pending", "sending", "retry", "accepted", "failed", "expired", "suppressed"}, state) {
		writeError(w, 400, "validation_failed", "Unsupported delivery state.", nil)
		return
	}
	result, err := c.notifications.History(r.Context(), limit, state)
	if err != nil {
		writeError(w, 500, "internal_error", "Failed to read notification history.", nil)
		return
	}
	writeJSON(w, 200, result)
}
func (c *notificationsController) retry(w http.ResponseWriter, r *http.Request) {
	if !sameOriginMutation(w, r) {
		return
	}
	ok, err := c.notifications.RetryDelivery(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, 500, "internal_error", "Failed to retry notification.", nil)
		return
	}
	if !ok {
		writeError(w, 409, "conflict", "This delivery cannot be retried under the current policy and deadline.", nil)
		return
	}
	c.auditAction(r, "retry_notification", "succeeded", map[string]any{"delivery_id": r.PathValue("id")})
	writeJSON(w, 202, map[string]bool{"queued": true})
}
func (c *notificationsController) monitoringToken(w http.ResponseWriter, r *http.Request) {
	if !sameOriginMutation(w, r) {
		return
	}
	token, err := c.notifications.RotateMonitoringToken(r.Context())
	if err != nil {
		writeError(w, 500, "internal_error", "Failed to create monitoring token.", nil)
		return
	}
	c.auditAction(r, "rotate_notification_monitoring_token", "succeeded", nil)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, map[string]string{"token": token})
}
func (c *notificationsController) monitoringEvents(w http.ResponseWriter, r *http.Request) {
	// This machine endpoint never accepts a browser session as authentication.
	values := r.Header.Values("Authorization")
	if len(values) != 1 || !strings.HasPrefix(values[0], "Bearer ") {
		writeError(w, 401, "unauthorized", "Monitoring token required.", nil)
		return
	}
	token := strings.TrimPrefix(values[0], "Bearer ")
	if token == "" || len(token) > 256 || strings.ContainsAny(token, " \t\r\n") {
		writeError(w, 401, "unauthorized", "Invalid monitoring token.", nil)
		return
	}
	var body json.RawMessage
	const bodyLimit int64 = 256 << 10
	if err := decodeJSONWithLimit(w, r, &body, bodyLimit); err != nil {
		writeDecodeJSONErrorWithLimit(w, err, bodyLimit)
		return
	}
	if err := c.notifications.IngestMonitoring(r.Context(), token, body); err != nil {
		switch {
		case errors.Is(err, notifications.ErrMonitoringUnauthorized):
			writeError(w, 401, "unauthorized", "Invalid monitoring token or integration disabled.", nil)
		case errors.Is(err, notifications.ErrInvalidConfig):
			writeError(w, 400, "validation_failed", "Invalid monitoring payload.", nil)
		default:
			writeError(w, 503, "service_unavailable", "Monitoring ingestion is unavailable.", nil)
		}
		return
	}
	writeJSON(w, 202, map[string]bool{"accepted": true})
}
func (c *notificationsController) pushAvailable(w http.ResponseWriter) bool {
	if c.push == nil {
		writeError(w, 503, "service_unavailable", "Web Push is unavailable.", nil)
		return false
	}
	return true
}
func (c *notificationsController) pushCapabilities(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if c.push == nil {
		writeJSON(w, 200, push.Capabilities{Reason: "push_unavailable"})
		return
	}
	writeJSON(w, 200, c.push.Capabilities())
}
func (c *notificationsController) pushDevices(w http.ResponseWriter, r *http.Request) {
	if !c.pushAvailable(w) {
		return
	}
	devices, err := c.push.List(r.Context())
	if err != nil {
		writeError(w, 500, "internal_error", "Failed to list notification devices.", nil)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, map[string]any{"items": devices})
}
func (c *notificationsController) pushEnroll(w http.ResponseWriter, r *http.Request) {
	if !sameOriginMutation(w, r) || !c.pushAvailable(w) {
		return
	}
	var input push.Enrollment
	if err := decodeJSONWithLimit(w, r, &input, 16<<10); err != nil {
		writeDecodeJSONErrorWithLimit(w, err, 16<<10)
		return
	}
	sessionCookie, err := r.Cookie(c.cfg.SessionCookieName)
	if err != nil {
		writeError(w, 401, "unauthorized", "Authentication required.", nil)
		return
	}
	binding := ""
	if cookie, err := r.Cookie(pushBindingCookieName); err == nil {
		binding = cookie.Value
	}
	device, newBinding, err := c.push.Enroll(r.Context(), sessionCookie.Value, binding, input)
	if err != nil {
		switch {
		case errors.Is(err, push.ErrRevoked):
			writeError(w, 410, "device_revoked", "Device authorization expired or was revoked. Enable notifications explicitly to enroll again.", nil)
		case errors.Is(err, push.ErrDeviceLimit):
			writeError(w, 409, "device_limit", "Revoke an unused device before enrolling another.", nil)
		case errors.Is(err, push.ErrDisabled):
			writeError(w, 409, "push_disabled", "Web Push is unavailable. Check notification device settings for recovery instructions.", nil)
		case errors.Is(err, push.ErrInvalid):
			writeError(w, 400, "validation_failed", "Invalid Web Push subscription or device name.", nil)
		default:
			writeError(w, 500, "internal_error", "Failed to enroll notification device.", nil)
		}
		return
	}
	http.SetCookie(w, c.pushBindingCookie(newBinding, false, r))
	if !input.RefreshOnly {
		c.auditAction(r, "enroll_notification_device", "succeeded", map[string]any{"device_id": device.ID})
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, map[string]any{"device": device})
}
func (h *Handler) pushBindingCookie(value string, clear bool, r *http.Request) *http.Cookie {
	cookie := &http.Cookie{Name: pushBindingCookieName, Value: value, Path: "/", Secure: h.cfg.CookieSecure || h.auth.SecureRequest(r), HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: 365 * 24 * 60 * 60}
	if clear {
		cookie.Value = ""
		cookie.MaxAge = -1
		cookie.Expires = time.Unix(1, 0)
	}
	return cookie
}
func (c *notificationsController) pushRevoke(w http.ResponseWriter, r *http.Request) {
	if !sameOriginMutation(w, r) || !c.pushAvailable(w) {
		return
	}
	err := c.push.Revoke(r.Context(), r.PathValue("id"))
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		writeError(w, 500, "internal_error", "Failed to revoke notification device.", nil)
		return
	}
	c.auditAction(r, "revoke_notification_device", "succeeded", map[string]any{"device_id": r.PathValue("id")})
	w.WriteHeader(http.StatusNoContent)
}
func (c *notificationsController) pushRevokeAll(w http.ResponseWriter, r *http.Request) {
	if !sameOriginMutation(w, r) || !c.pushAvailable(w) {
		return
	}
	if err := c.push.RevokeAll(r.Context()); err != nil {
		writeError(w, 500, "internal_error", "Failed to revoke notification devices.", nil)
		return
	}
	http.SetCookie(w, c.pushBindingCookie("", true, r))
	c.auditAction(r, "revoke_all_notification_devices", "succeeded", nil)
	w.WriteHeader(http.StatusNoContent)
}
func (c *notificationsController) pushTest(w http.ResponseWriter, r *http.Request) {
	if !sameOriginMutation(w, r) || !c.pushAvailable(w) {
		return
	}
	outcome := c.push.Test(r.Context(), r.PathValue("id"))
	c.auditAction(r, "test_notification_device", outcome.Status, map[string]any{"device_id": r.PathValue("id")})
	writeJSON(w, 200, outcome)
}

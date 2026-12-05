package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"stacklab/internal/notifications"
	"stacklab/internal/push"
	"stacklab/internal/store"
)

func attachTestPush(t *testing.T, h *Handler) {
	t.Helper()
	service, err := push.NewService(h.jobs.Store(), push.Config{StateDir: h.cfg.DataDir, Subject: "mailto:operator@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	h.push = service
}
func seedPushDevice(t *testing.T, h *Handler, cookies []*http.Cookie, id string) (string, store.PushDeviceRecord) {
	t.Helper()
	sessionID := ""
	for _, cookie := range cookies {
		if cookie.Name == h.cfg.SessionCookieName {
			sessionID = cookie.Value
		}
	}
	binding := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))
	sum := sha256.Sum256([]byte(binding))
	capabilities := h.push.Capabilities()
	vapid := sha256.Sum256([]byte(capabilities.PublicKey))
	d, err := h.jobs.Store().EnrollPushDevice(context.Background(), store.PushDeviceRecord{ID: id, EndpointHash: id, Endpoint: "https://web.push.apple.com/private-endpoint", P256dh: "private-subscription-key", Auth: "private-auth", Name: "iPhone", BindingHash: hex.EncodeToString(sum[:]), SessionID: sessionID, VAPIDGeneration: base64.RawURLEncoding.EncodeToString(vapid[:16])}, false, 10, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	return binding, d
}

func TestNotificationDeviceHTTPPrivacyAndLogout(t *testing.T) {
	h, served, _ := newInternalTestHandler(t)
	attachTestPush(t, h)
	cookies := loginInternalTestUser(t, served, "test-password")
	binding, device := seedPushDevice(t, h, cookies, "device-1")
	cookies = append(cookies, &http.Cookie{Name: pushBindingCookieName, Value: binding})
	list := performInternalJSONRequest(t, served, http.MethodGet, "/api/notifications/push/devices", nil, cookies)
	if list.Code != 200 {
		t.Fatalf("list = %d: %s", list.Code, list.Body)
	}
	for _, secret := range []string{device.Endpoint, device.P256dh, device.Auth, binding, device.BindingHash, cookies[0].Value} {
		if strings.Contains(list.Body.String(), secret) {
			t.Fatalf("device list leaked %q", secret)
		}
	}
	if !strings.Contains(list.Body.String(), `"revoked":false`) {
		t.Fatalf("device not active: %s", list.Body)
	}
	logout := performInternalJSONRequest(t, served, http.MethodPost, "/api/auth/logout", nil, cookies)
	if logout.Code != 200 {
		t.Fatalf("logout = %d: %s", logout.Code, logout.Body)
	}
	record, err := h.jobs.Store().PushDevice(context.Background(), device.ID)
	if err != nil || record.Authorized {
		t.Fatalf("logout retained device grant: %+v %v", record, err)
	}
	cleared := false
	for _, cookie := range logout.Result().Cookies() {
		if cookie.Name == pushBindingCookieName && cookie.MaxAge < 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Fatal("logout retained binding cookie")
	}
}

func TestNotificationLogoutSessionFallbackAndRemoteRevocation(t *testing.T) {
	h, served, _ := newInternalTestHandler(t)
	attachTestPush(t, h)
	cookies := loginInternalTestUser(t, served, "test-password")
	_, device := seedPushDevice(t, h, cookies, "device-2")
	logout := performInternalJSONRequest(t, served, http.MethodPost, "/api/auth/logout", nil, cookies)
	if logout.Code != 200 {
		t.Fatalf("logout = %d: %s", logout.Code, logout.Body)
	}
	record, err := h.jobs.Store().PushDevice(context.Background(), device.ID)
	if err != nil || record.Authorized {
		t.Fatal("logout without binding cookie retained session device")
	}
	cookies = loginInternalTestUser(t, served, "test-password")
	_, device = seedPushDevice(t, h, cookies, "device-3")
	result := performInternalJSONRequest(t, served, http.MethodDelete, "/api/notifications/push/devices", nil, cookies)
	if result.Code != 204 {
		t.Fatalf("revoke all = %d: %s", result.Code, result.Body)
	}
	result = performInternalJSONRequest(t, served, http.MethodPost, "/api/notifications/push/devices/"+device.ID+"/test", nil, cookies)
	if result.Code != 200 || !strings.Contains(result.Body.String(), `"status":"revoked"`) {
		t.Fatalf("test revoked = %d: %s", result.Code, result.Body)
	}
}

func TestNotificationMutationRequiresSameOriginAndNeverEchoesSubscription(t *testing.T) {
	h, served, _ := newInternalTestHandler(t)
	attachTestPush(t, h)
	cookies := loginInternalTestUser(t, served, "test-password")
	for _, route := range []struct{ method, path string }{
		{http.MethodPost, "/api/notifications/push/devices"}, {http.MethodDelete, "/api/notifications/push/devices/device"},
		{http.MethodDelete, "/api/notifications/push/devices"}, {http.MethodPost, "/api/notifications/push/devices/device/test"},
		{http.MethodPost, "/api/settings/notifications/monitoring-token"}, {http.MethodPost, "/api/notifications/deliveries/test/retry"},
	} {
		r := httptest.NewRequest(route.method, "http://stacklab.test"+route.path, strings.NewReader("{}"))
		r.Header.Set("Origin", "https://evil.example")
		r.Header.Set("Content-Type", "application/json")
		for _, cookie := range cookies {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		served.ServeHTTP(w, r)
		if w.Code != 403 {
			t.Fatalf("%s %s = %d: %s", route.method, route.path, w.Code, w.Body)
		}
	}
	input := map[string]any{"name": "Phone", "subscription": map[string]any{"endpoint": "https://web.push.apple.com/private-secret", "keys": map[string]any{"p256dh": "private-invalid-key", "auth": "private-auth"}}}
	result := performInternalJSONRequest(t, served, http.MethodPost, "/api/notifications/push/devices", input, cookies)
	if result.Code != 400 || strings.Contains(result.Body.String(), "private-") {
		t.Fatalf("invalid enrollment = %d: %s", result.Code, result.Body)
	}
	request := httptest.NewRequest(http.MethodGet, "https://stacklab.test/", nil)
	cookie := h.pushBindingCookie("binding", false, request)
	if !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteStrictMode || cookie.MaxAge <= 0 {
		t.Fatalf("unsafe binding cookie: %+v", cookie)
	}
}

type monitoringRecorder struct {
	NotificationsManager
	calls int
	token string
	body  []byte
	err   error
}

func (m *monitoringRecorder) IngestMonitoring(_ context.Context, token string, body []byte) error {
	m.calls++
	m.token = token
	m.body = append([]byte(nil), body...)
	return m.err
}

func TestMonitoringIngressUsesDedicatedBearerAndBoundsBody(t *testing.T) {
	h, served, _ := newInternalTestHandler(t)
	cookies := loginInternalTestUser(t, served, "test-password")
	manager := &monitoringRecorder{NotificationsManager: h.notifications}
	h.notifications = manager
	result := performInternalJSONRequest(t, served, http.MethodPost, "/api/integrations/alertmanager/events", map[string]any{"alerts": []any{}}, cookies)
	if result.Code != 401 || manager.calls != 0 {
		t.Fatal("browser cookie authorized monitoring ingress")
	}
	request := func(body, token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "http://stacklab.test/api/integrations/alertmanager/events", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		served.ServeHTTP(w, r)
		return w
	}
	result = request(`{"alerts":[]}`, "integration-token")
	if result.Code != 202 || manager.calls != 1 || manager.token != "integration-token" {
		t.Fatalf("ingress = %d: %s", result.Code, result.Body)
	}
	if len(result.Result().Cookies()) != 0 || strings.Contains(result.Body.String(), "integration-token") {
		t.Fatal("machine endpoint leaked credentials")
	}
	result = request(`{"padding":"`+strings.Repeat("x", 256<<10)+`"}`, "integration-token")
	if result.Code != 413 || manager.calls != 1 {
		t.Fatalf("oversized ingress = %d, calls=%d", result.Code, manager.calls)
	}
	manager.err = notifications.ErrMonitoringUnauthorized
	result = request(`{"alerts":[]}`, "wrong-token")
	if result.Code != 401 {
		t.Fatalf("unauthorized ingress = %d", result.Code)
	}
}

func TestMonitoringTokenIsReturnedOnceAndHistoryValidation(t *testing.T) {
	h, served, _ := newInternalTestHandler(t)
	cookies := loginInternalTestUser(t, served, "test-password")
	result := performInternalJSONRequest(t, served, http.MethodPost, "/api/settings/notifications/monitoring-token", nil, cookies)
	if result.Code != 200 || result.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("rotate token = %d: %s", result.Code, result.Body)
	}
	var token struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(result.Body.Bytes(), &token); err != nil || len(token.Token) != 64 {
		t.Fatal("invalid monitoring token response")
	}
	settings, err := h.notifications.GetSettings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(settings)
	if strings.Contains(string(data), token.Token) {
		t.Fatal("read settings returned secret token")
	}
	for _, query := range []string{"?limit=0", "?limit=201", "?state=unknown"} {
		result = performInternalJSONRequest(t, served, http.MethodGet, "/api/notifications/deliveries"+query, nil, cookies)
		if result.Code != 400 {
			t.Fatalf("history %s = %d", query, result.Code)
		}
	}
	result = performInternalJSONRequest(t, served, http.MethodGet, "/api/notifications/deliveries", nil, cookies)
	if result.Code != 200 {
		t.Fatalf("history = %d: %s", result.Code, result.Body)
	}
}

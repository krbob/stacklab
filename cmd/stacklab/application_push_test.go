package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"stacklab/internal/config"
	"stacklab/internal/push"
)

func TestNewApplicationWithCorruptPushKeyKeepsPanelAndWebhook(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Config{RootDir: filepath.Join(dir, "root"), DataDir: filepath.Join(dir, "var"), DatabasePath: filepath.Join(dir, "var", "stacklab.db"), FrontendDistDir: filepath.Join(dir, "frontend"), BootstrapPassword: "test-password", SessionCookieName: "stacklab_session", SessionIdleTimeout: 30 * time.Minute, SessionAbsoluteLifetime: 24 * time.Hour, WebPushSubject: "mailto:operator@example.com"}
	keyPath := filepath.Join(cfg.DataDir, "notifications", "push", "vapid.json")
	if err := os.MkdirAll(filepath.Dir(keyPath), 0700); err != nil {
		t.Fatal(err)
	}
	broken := []byte(`{"private":"never-log-this-key","public":`)
	if err := os.WriteFile(keyPath, broken, 0600); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	app, err := newApplication(context.Background(), cfg, slog.New(slog.NewTextHandler(&logs, nil)))
	if err != nil {
		t.Fatalf("corrupt Web Push key prevented application startup: %v", err)
	}
	t.Cleanup(func() { _ = app.Shutdown(context.Background()) })
	if !strings.Contains(logs.String(), "vapid_key_unavailable") || strings.Contains(logs.String(), "never-log-this-key") {
		t.Fatalf("missing safe startup diagnostic: %s", &logs)
	}
	session, err := app.auth.Login(context.Background(), "test-password", "test", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	request := func(method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://stacklab.test"+path, strings.NewReader(body))
		r.Header.Set("Origin", "http://stacklab.test")
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(&http.Cookie{Name: cfg.SessionCookieName, Value: session.ID})
		w := httptest.NewRecorder()
		app.handler.ServeHTTP(w, r)
		return w
	}
	capabilities := request(http.MethodGet, "/api/notifications/push/capabilities", "")
	var parsed push.Capabilities
	if capabilities.Code != 200 || json.Unmarshal(capabilities.Body.Bytes(), &parsed) != nil || parsed.Enabled || parsed.Reason != "vapid_key_unavailable" {
		t.Fatalf("degraded capabilities unavailable: %d %s", capabilities.Code, capabilities.Body)
	}
	devices := request(http.MethodGet, "/api/notifications/push/devices", "")
	if devices.Code != 200 {
		t.Fatalf("device management unavailable: %d %s", devices.Code, devices.Body)
	}
	var deliveries atomic.Int32
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		deliveries.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer receiver.Close()
	response := request(http.MethodPost, "/api/settings/notifications/test", `{"channel":"webhook","channels":{"webhook":{"enabled":true,"url":"`+receiver.URL+`"}}}`)
	if response.Code != 200 || deliveries.Load() != 1 {
		t.Fatalf("corrupt push key broke another channel: %d %s, deliveries=%d", response.Code, response.Body, deliveries.Load())
	}
	current, err := os.ReadFile(keyPath)
	if err != nil || string(current) != string(broken) {
		t.Fatal("application overwrote damaged key")
	}
}

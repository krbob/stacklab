package push

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestUnavailableVAPIDKeysDisableOnlySendingAndPreserveDevices(t *testing.T) {
	original, database, dir := newTestService(t)
	device, binding := enroll(t, original, enrollment(t, "key-recovery"))
	path := filepath.Join(dir, "notifications", "push", "vapid.json")
	valid, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	broken := []byte(`{"private":"secret-broken-key","public":"incomplete`)
	if err := os.WriteFile(path, broken, 0600); err != nil {
		t.Fatal(err)
	}
	for _, subject := range []string{"", "mailto:operator@example.com"} {
		service, err := NewService(database, Config{StateDir: dir, Subject: subject})
		if err != nil {
			t.Fatalf("unavailable keys prevented service startup: %v", err)
		}
		capabilities := service.Capabilities()
		if !capabilities.Supported || capabilities.Enabled || capabilities.PublicKey != "" || capabilities.Reason != "vapid_key_unavailable" {
			t.Fatalf("incorrect degraded capabilities: %+v", capabilities)
		}
		serialized, _ := json.Marshal(capabilities)
		if strings.Contains(string(serialized), "secret-broken-key") || service.keys != (vapidKeys{}) {
			t.Fatal("partially decoded key retained or exposed")
		}
		service.client = clientFunc(func(*http.Request) (*http.Response, error) {
			t.Fatal("unavailable key reached provider")
			return nil, nil
		})
		if result := service.Send(context.Background(), device.ID, Message{Title: "test"}, time.Minute); result.Status != "permanent" || result.Code != "push_disabled" {
			t.Fatalf("disabled send outcome: %+v", result)
		}
		if _, _, err := service.Enroll(context.Background(), "session", binding, enrollment(t, "key-recovery")); !errors.Is(err, ErrDisabled) {
			t.Fatalf("disabled service enrolled: %v", err)
		}
		devices, err := service.List(context.Background())
		if err != nil || len(devices) != 1 || devices[0].Revoked {
			t.Fatalf("key failure hid or revoked existing devices: %+v %v", devices, err)
		}
		current, err := os.ReadFile(path)
		if err != nil || string(current) != string(broken) {
			t.Fatal("startup replaced corrupt key without operator intervention")
		}
	}
	if err := os.WriteFile(path, valid, 0600); err != nil {
		t.Fatal(err)
	}
	restored, err := NewService(database, Config{StateDir: dir, Subject: "mailto:operator@example.com"})
	if err != nil || !restored.Capabilities().Enabled || restored.keys != original.keys {
		t.Fatalf("restoring original key failed: %v", err)
	}
	devices, err := restored.List(context.Background())
	if err != nil || len(devices) != 1 || devices[0].Revoked {
		t.Fatalf("original key did not retain device authorization: %+v %v", devices, err)
	}
}

func TestUnsafeKeyFileDegradesButDoesNotMaskDatabaseErrors(t *testing.T) {
	_, database, dir := newTestService(t)
	path := filepath.Join(dir, "notifications", "push", "vapid.json")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	service, err := NewService(database, Config{StateDir: dir, Subject: "mailto:operator@example.com"})
	if err != nil || service.Capabilities().Reason != "vapid_key_unavailable" {
		t.Fatalf("unsafe key file blocked startup: %v", err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := service.List(context.Background()); err == nil {
		t.Fatal("degraded service masked database failure")
	}
	if err := service.RevokeAll(context.Background()); err == nil {
		t.Fatal("degraded service masked revoke failure")
	}
}

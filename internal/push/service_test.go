package push

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"stacklab/internal/store"
)

type resolverFunc func(context.Context, string, string) ([]netip.Addr, error)

func (f resolverFunc) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	return f(ctx, network, host)
}

type clientFunc func(*http.Request) (*http.Response, error)

func (f clientFunc) Do(r *http.Request) (*http.Response, error) { return f(r) }

func newTestService(t *testing.T) (*Service, *store.Store, string) {
	t.Helper()
	dir := t.TempDir()
	database, err := store.Open(filepath.Join(dir, "stacklab.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	now := time.Now().UTC()
	if err := database.SetPasswordHash(context.Background(), "test-hash", now); err != nil {
		t.Fatal(err)
	}
	createSession(t, database, "session", 1, now)
	s, err := NewService(database, Config{StateDir: dir, Subject: "mailto:operator@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	s.resolver = resolverFunc(func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("8.8.8.8")}, nil
	})
	s.client = clientFunc(func(*http.Request) (*http.Response, error) { return response(201), nil })
	return s, database, dir
}
func createSession(t *testing.T, database *store.Store, id string, version int, now time.Time) {
	t.Helper()
	if err := database.CreateSessionAtPasswordVersion(context.Background(), store.Session{ID: id, UserID: "local", CreatedAt: now, LastSeenAt: now, ExpiresAt: now.Add(time.Hour), PasswordVersion: version}, version); err != nil {
		t.Fatal(err)
	}
}
func enrollment(t *testing.T, suffix string) Enrollment {
	t.Helper()
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return Enrollment{Name: "iPhone", Subscription: Subscription{Endpoint: "https://web.push.apple.com/" + suffix, Keys: SubscriptionKeys{
		P256dh: base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()), Auth: base64.RawURLEncoding.EncodeToString(make([]byte, 16)),
	}}}
}
func enroll(t *testing.T, s *Service, input Enrollment) (Device, string) {
	t.Helper()
	device, binding, err := s.Enroll(context.Background(), "session", "", input)
	if err != nil {
		t.Fatal(err)
	}
	return device, binding
}
func response(status int) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("provider body never exposed"))}
}

func TestVAPIDKeysPersistPrivatelyAcrossRestart(t *testing.T) {
	s, database, dir := newTestService(t)
	restarted, err := NewService(database, Config{StateDir: dir, Subject: "mailto:operator@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if s.keys != restarted.keys {
		t.Fatal("restart rotated VAPID keys")
	}
	for path, want := range map[string]os.FileMode{filepath.Join(dir, "notifications"): 0o700, filepath.Join(dir, "notifications", "push"): 0o700, filepath.Join(dir, "notifications", "push", "vapid.json"): 0o600} {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != want {
			t.Fatalf("mode %s = %v, %v", path, info, err)
		}
	}
	data, err := json.Marshal(s.Capabilities())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), s.keys.Private) {
		t.Fatal("capabilities leaked private key")
	}
	disabled, err := NewService(database, Config{StateDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if disabled.Capabilities().Enabled || disabled.Capabilities().Reason != "configure_web_push_subject" {
		t.Fatal("missing contact silently enabled push")
	}
}

func TestNaturalSessionExpirySurvivesButExplicitRevokeDoesNot(t *testing.T) {
	s, database, _ := newTestService(t)
	input := enrollment(t, "expiry")
	device, binding := enroll(t, s, input)
	now := time.Now().UTC().Add(2 * time.Hour)
	s.now = func() time.Time { return now }
	if result := s.Test(context.Background(), device.ID); result.Status != "accepted" {
		t.Fatalf("natural expiry stopped alerts: %+v", result)
	}
	if _, _, err := s.Enroll(context.Background(), "session", binding, input); !errors.Is(err, ErrRevoked) {
		t.Fatalf("expired session enrolled: %v", err)
	}
	if err := s.RevokeBinding(context.Background(), binding); err != nil {
		t.Fatal(err)
	}
	s.client = clientFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("revoked device reached provider")
		return nil, nil
	})
	if result := s.Test(context.Background(), device.ID); result.Status != "revoked" {
		t.Fatalf("revoked binding: %+v", result)
	}
	createSession(t, database, "next-session", 1, now)
	input.RefreshOnly = true
	if _, _, err := s.Enroll(context.Background(), "next-session", binding, input); !errors.Is(err, ErrRevoked) {
		t.Fatalf("silent refresh resurrected: %v", err)
	}
	input.RefreshOnly = false
	newDevice, newBinding, err := s.Enroll(context.Background(), "next-session", binding, input)
	if err != nil {
		t.Fatal(err)
	}
	if newDevice.ID != device.ID || newBinding != binding || newDevice.Revoked {
		t.Fatal("explicit re-enrollment lost stable identity")
	}
	if err := s.RevokeSession(context.Background(), "next-session"); err != nil {
		t.Fatal(err)
	}
	if result := s.Test(context.Background(), device.ID); result.Status != "revoked" {
		t.Fatalf("logout session did not revoke: %+v", result)
	}
}

func TestPasswordChangeAndRevokeAllInvalidateDurableGrants(t *testing.T) {
	for _, kind := range []string{"password", "all"} {
		t.Run(kind, func(t *testing.T) {
			s, database, _ := newTestService(t)
			device, _ := enroll(t, s, enrollment(t, kind))
			if kind == "password" {
				if err := database.UpdatePasswordAndRevokeSessions(context.Background(), 1, "new-hash", time.Now().UTC()); err != nil {
					t.Fatal(err)
				}
			} else if err := s.RevokeAll(context.Background()); err != nil {
				t.Fatal(err)
			}
			s.client = clientFunc(func(*http.Request) (*http.Response, error) {
				t.Fatal("invalid grant reached provider")
				return nil, nil
			})
			if result := s.Test(context.Background(), device.ID); result.Status != "revoked" {
				t.Fatalf("send = %+v", result)
			}
			devices, err := s.List(context.Background())
			if err != nil || len(devices) != 1 || !devices[0].Revoked {
				t.Fatalf("list = %+v, %v", devices, err)
			}
		})
	}
}

func TestRefreshDoesNotEnrollUnknownSubscriptionOrExceedLimit(t *testing.T) {
	s, _, _ := newTestService(t)
	unknown := enrollment(t, "unknown")
	unknown.RefreshOnly = true
	if _, _, err := s.Enroll(context.Background(), "session", "", unknown); !errors.Is(err, ErrRevoked) {
		t.Fatalf("unknown silent enrollment: %v", err)
	}
	first := enrollment(t, "0")
	device, binding := enroll(t, s, first)
	for i := 1; i < 10; i++ {
		enroll(t, s, enrollment(t, strconv.Itoa(i)))
	}
	if _, _, err := s.Enroll(context.Background(), "session", "", enrollment(t, "eleven")); !errors.Is(err, ErrDeviceLimit) {
		t.Fatalf("device limit = %v", err)
	}
	first.RefreshOnly = true
	refreshed, _, err := s.Enroll(context.Background(), "session", binding, first)
	if err != nil || refreshed.ID != device.ID {
		t.Fatalf("refresh at limit = %+v, %v", refreshed, err)
	}
}

func TestSendEncryptsPayloadBoundsTTLAndCollapsesIncident(t *testing.T) {
	s, _, _ := newTestService(t)
	device, _ := enroll(t, s, enrollment(t, "headers"))
	s.client = clientFunc(func(r *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(body), "sensitive summary") || r.Header.Get("Content-Encoding") != "aes128gcm" {
			t.Fatal("payload not encrypted")
		}
		if r.Header.Get("TTL") != "86400" {
			t.Fatalf("TTL = %q", r.Header.Get("TTL"))
		}
		if len(r.Header.Get("Topic")) != 32 {
			t.Fatalf("Topic = %q", r.Header.Get("Topic"))
		}
		if !strings.HasPrefix(r.Header.Get("Authorization"), "vapid ") {
			t.Fatal("missing VAPID")
		}
		return response(201), nil
	})
	result := s.Send(context.Background(), device.ID, Message{Title: "Failure", Body: "sensitive summary", URL: "/settings/notifications?job_id=abc", Tag: "incident/generation"}, 48*time.Hour)
	if result.Status != "accepted" {
		t.Fatalf("send = %+v", result)
	}
	devices, err := s.List(context.Background())
	if err != nil || devices[0].LastSuccessAt == nil {
		t.Fatalf("accepted status not persisted: %+v, %v", devices, err)
	}
	encoded, _ := json.Marshal(devices)
	for _, private := range []string{"web.push.apple.com", "p256dh", "auth", "provider body"} {
		if strings.Contains(string(encoded), private) {
			t.Fatalf("private data in list: %s", encoded)
		}
	}
}

func TestProviderClassificationAndStaleRevocation(t *testing.T) {
	for _, tc := range []struct {
		status int
		want   string
	}{{201, "accepted"}, {404, "revoked"}, {410, "revoked"}, {408, "retry"}, {429, "retry"}, {503, "retry"}, {401, "permanent"}, {403, "permanent"}, {413, "permanent"}, {302, "permanent"}, {400, "permanent"}} {
		t.Run(strconv.Itoa(tc.status), func(t *testing.T) {
			s, _, _ := newTestService(t)
			device, _ := enroll(t, s, enrollment(t, "status"))
			s.client = clientFunc(func(*http.Request) (*http.Response, error) {
				r := response(tc.status)
				r.Header.Set("Retry-After", "7200")
				return r, nil
			})
			out := s.Test(context.Background(), device.ID)
			if out.Status != tc.want {
				t.Fatalf("got %+v", out)
			}
			if tc.want == "retry" && out.RetryAfterSeconds != 3600 {
				t.Fatalf("unbounded retry: %+v", out)
			}
			devices, err := s.List(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if devices[0].Revoked != (tc.want == "revoked") {
				t.Fatal("wrong revocation state")
			}
		})
	}
	t.Run("old request cannot revoke renewed grant", func(t *testing.T) {
		s, _, _ := newTestService(t)
		input := enrollment(t, "old")
		device, binding := enroll(t, s, input)
		s.client = clientFunc(func(*http.Request) (*http.Response, error) {
			input.RefreshOnly = true
			if _, _, err := s.Enroll(context.Background(), "session", binding, input); err != nil {
				t.Fatal(err)
			}
			return response(410), nil
		})
		if out := s.Test(context.Background(), device.ID); out.Status != "revoked" {
			t.Fatalf("outcome = %+v", out)
		}
		devices, err := s.List(context.Background())
		if err != nil || devices[0].Revoked {
			t.Fatalf("old request revoked renewed grant: %+v %v", devices, err)
		}
	})
}

func TestAuthorizationRecheckedBeforeHTTPRequest(t *testing.T) {
	s, database, _ := newTestService(t)
	device, _ := enroll(t, s, enrollment(t, "race"))
	record, err := database.PushDevice(context.Background(), device.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RevokeAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	s.client = clientFunc(func(*http.Request) (*http.Response, error) { t.Fatal("stale grant sent"); return nil, nil })
	request, _ := http.NewRequest("POST", record.Endpoint, nil)
	if _, err := (authorizedClient{s: s, device: record}).Do(request); !errors.Is(err, ErrRevoked) {
		t.Fatalf("race guard = %v", err)
	}
}

func TestInvalidPayloadNeverReachesProvider(t *testing.T) {
	s, _, _ := newTestService(t)
	device, _ := enroll(t, s, enrollment(t, "invalid"))
	s.client = clientFunc(func(*http.Request) (*http.Response, error) { t.Fatal("invalid payload sent"); return nil, nil })
	for _, value := range []string{"https://evil.example/", "//evil.example/", "/\\evil.example/", "/%2f%2fevil.example/", "/%5cevil.example/"} {
		if out := s.Send(context.Background(), device.ID, Message{URL: value}, time.Minute); out.Code != "invalid_click_url" {
			t.Fatalf("%q: %+v", value, out)
		}
	}
	if out := s.Send(context.Background(), device.ID, Message{Body: strings.Repeat("x", 4000)}, time.Minute); out.Code != "payload_too_large" {
		t.Fatalf("large payload = %+v", out)
	}
	if out := s.Send(context.Background(), device.ID, Message{}, 0); out.Status != "expired" {
		t.Fatalf("expired = %+v", out)
	}
}

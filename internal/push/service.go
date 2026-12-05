// Package push manages revocable Web Push devices. The notification dispatcher
// owns durable retries; this package performs one bounded provider attempt.
package push

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	webpush "github.com/SherClockHolmes/webpush-go"
	"stacklab/internal/store"
)

var (
	ErrDisabled            = errors.New("Web Push is unavailable")
	ErrInvalid             = errors.New("invalid push enrollment")
	ErrRevoked             = store.ErrPushDeviceRevoked
	ErrDeviceLimit         = store.ErrPushDeviceLimit
	errSubscriptionChanged = errors.New("push subscription changed during delivery")
)

type Config struct{ StateDir, Subject, PublicBaseURL string }
type Capabilities struct {
	Supported bool   `json:"supported"`
	Enabled   bool   `json:"enabled"`
	PublicKey string `json:"public_key,omitempty"`
	Reason    string `json:"reason,omitempty"`
}
type Subscription struct {
	Endpoint string           `json:"endpoint"`
	Keys     SubscriptionKeys `json:"keys"`
}
type SubscriptionKeys struct {
	P256dh string `json:"p256dh"`
	Auth   string `json:"auth"`
}
type Enrollment struct {
	Name         string       `json:"name"`
	Subscription Subscription `json:"subscription"`
	RefreshOnly  bool         `json:"refresh_only,omitempty"`
}
type Device struct {
	ID            string     `json:"id"`
	Name          string     `json:"name"`
	CreatedAt     time.Time  `json:"created_at"`
	LastSeenAt    time.Time  `json:"last_seen_at"`
	LastSuccessAt *time.Time `json:"last_success_at,omitempty"`
	LastError     string     `json:"last_error,omitempty"`
	Revoked       bool       `json:"revoked"`
}
type Message struct {
	Title      string     `json:"title"`
	Body       string     `json:"body"`
	URL        string     `json:"url"`
	Tag        string     `json:"tag,omitempty"`
	OccurredAt *time.Time `json:"occurred_at,omitempty"`
}
type Outcome struct {
	Status            string `json:"status"`
	Code              string `json:"code,omitempty"`
	RetryAfterSeconds int    `json:"retry_after_seconds,omitempty"`
}
type Service struct {
	store   *store.Store
	keys    vapidKeys
	subject string
	// Key failures disable this channel without taking down the diagnostic panel
	// or changing existing device grants. This contains only a public reason code.
	unavailableReason string
	resolver          ipResolver
	client            webpush.HTTPClient
	now               func() time.Time
}

func NewService(database *store.Store, cfg Config) (*Service, error) {
	if database == nil {
		return nil, errors.New("push store is required")
	}
	subject := strings.TrimSpace(cfg.Subject)
	if subject == "" {
		// A plain HTTP panel is still valid for local operation. It simply cannot
		// supply the HTTPS identity required as the VAPID subject fallback.
		if candidate, err := url.Parse(strings.TrimSpace(cfg.PublicBaseURL)); err == nil && candidate.Scheme == "https" {
			subject = candidate.String()
		}
	}
	if subject != "" {
		u, err := url.Parse(subject)
		if err != nil || u.User != nil || u.Fragment != "" ||
			!((u.Scheme == "https" && u.Hostname() != "") || (u.Scheme == "mailto" && strings.Contains(u.Opaque, "@"))) {
			return nil, errors.New("invalid Web Push subject")
		}
	}
	s := &Service{store: database, subject: subject, resolver: net.DefaultResolver, now: func() time.Time { return time.Now().UTC() }}
	keys, err := loadVAPIDKeys(cfg.StateDir)
	if err != nil {
		// Do not rotate or retain any partially decoded keys. Operators can restore
		// the original key file and restart, keeping existing subscriptions valid.
		s.unavailableReason = "vapid_key_unavailable"
	} else {
		s.keys = keys
	}
	s.client = providerHTTPClient(s.resolver)
	return s, nil
}

func (s *Service) Capabilities() Capabilities {
	if s.unavailableReason != "" {
		return Capabilities{Supported: true, Reason: s.unavailableReason}
	}
	if s.subject == "" {
		return Capabilities{Supported: true, Reason: "configure_web_push_subject"}
	}
	return Capabilities{Supported: true, Enabled: true, PublicKey: s.keys.Public}
}

func safeDevice(d store.PushDeviceRecord, generation string) Device {
	return Device{ID: d.ID, Name: d.Name, CreatedAt: d.CreatedAt, LastSeenAt: d.LastSeenAt, LastSuccessAt: d.LastSuccessAt, LastError: d.LastError, Revoked: !d.Authorized || generation != "" && d.VAPIDGeneration != generation}
}
func (s *Service) List(ctx context.Context) ([]Device, error) {
	rows, err := s.store.PushDevices(ctx)
	if err != nil {
		return nil, err
	}
	devices := make([]Device, 0, len(rows))
	for _, d := range rows {
		devices = append(devices, safeDevice(d, s.keys.generation()))
	}
	return devices, nil
}

func randomToken() (string, error) {
	b := make([]byte, 32)
	_, err := rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b), err
}
func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
func validBinding(token string) bool {
	b, err := base64.RawURLEncoding.DecodeString(token)
	return err == nil && len(b) == 32
}

func (s *Service) Enroll(ctx context.Context, sessionID, bindingToken string, input Enrollment) (Device, string, error) {
	if !s.Capabilities().Enabled {
		return Device{}, "", ErrDisabled
	}
	input.Name = strings.TrimSpace(input.Name)
	if input.Name == "" || !utf8.ValidString(input.Name) || utf8.RuneCountInString(input.Name) > 80 || strings.IndexFunc(input.Name, unicode.IsControl) >= 0 {
		return Device{}, "", ErrInvalid
	}
	public, err := base64.RawURLEncoding.DecodeString(input.Subscription.Keys.P256dh)
	if err != nil {
		return Device{}, "", ErrInvalid
	}
	if _, err := ecdh.P256().NewPublicKey(public); err != nil {
		return Device{}, "", ErrInvalid
	}
	auth, err := base64.RawURLEncoding.DecodeString(input.Subscription.Keys.Auth)
	if err != nil || len(auth) != 16 {
		return Device{}, "", ErrInvalid
	}
	if err := validateEndpoint(ctx, s.resolver, input.Subscription.Endpoint); err != nil {
		return Device{}, "", errors.Join(ErrInvalid, err)
	}
	if !validBinding(bindingToken) {
		bindingToken, err = randomToken()
		if err != nil {
			return Device{}, "", err
		}
	}
	id, err := randomToken()
	if err != nil {
		return Device{}, "", err
	}
	d, err := s.store.EnrollPushDevice(ctx, store.PushDeviceRecord{ID: id, EndpointHash: tokenHash(input.Subscription.Endpoint), Endpoint: input.Subscription.Endpoint,
		P256dh: input.Subscription.Keys.P256dh, Auth: input.Subscription.Keys.Auth, Name: input.Name, SessionID: sessionID,
		BindingHash: tokenHash(bindingToken), VAPIDGeneration: s.keys.generation()}, input.RefreshOnly, 10, s.now())
	if err != nil {
		return Device{}, "", err
	}
	return safeDevice(d, s.keys.generation()), bindingToken, nil
}

func (s *Service) Revoke(ctx context.Context, id string) error {
	return s.store.RevokePushDevice(ctx, id, s.now())
}
func (s *Service) RevokeBinding(ctx context.Context, token string) error {
	if !validBinding(token) {
		return nil
	}
	return s.store.RevokePushBinding(ctx, tokenHash(token), s.now())
}
func (s *Service) RevokeSession(ctx context.Context, id string) error {
	if id == "" {
		return nil
	}
	return s.store.RevokePushSession(ctx, id, s.now())
}
func (s *Service) RevokeAll(ctx context.Context) error { return s.store.RevokeAllPushDevices(ctx) }

// ListActiveIDs is the dispatcher's target expansion; delivery must still call
// Send, which re-checks authorization immediately before the provider request.
func (s *Service) ListActiveIDs(ctx context.Context) ([]string, error) {
	devices, err := s.List(ctx)
	if err != nil {
		return nil, err
	}
	ids := []string{}
	for _, d := range devices {
		if !d.Revoked {
			ids = append(ids, d.ID)
		}
	}
	return ids, nil
}

func safeClickURL(value string) bool {
	if value == "" {
		return true
	}
	if !strings.HasPrefix(value, "/") || strings.HasPrefix(value, "//") || strings.ContainsAny(value, "\\\r\n\x00") {
		return false
	}
	u, err := url.Parse(value)
	if err != nil || u.IsAbs() || u.Host != "" {
		return false
	}
	decoded, err := url.PathUnescape(u.Path)
	return err == nil && !strings.ContainsAny(decoded, "\\\r\n\x00") && !strings.HasPrefix(decoded, "//")
}

type authorizedClient struct {
	s      *Service
	device store.PushDeviceRecord
}

func (c authorizedClient) Do(request *http.Request) (*http.Response, error) {
	if _, err := endpointURL(request.URL.String()); err != nil {
		return nil, err
	}
	current, err := c.s.store.PushDevice(request.Context(), c.device.ID)
	if err != nil {
		return nil, err
	}
	if !current.Authorized || current.VAPIDGeneration != c.s.keys.generation() {
		return nil, ErrRevoked
	}
	if current.Revision != c.device.Revision {
		return nil, errSubscriptionChanged
	}
	return c.s.client.Do(request)
}

func (s *Service) Send(ctx context.Context, id string, message Message, ttl time.Duration) Outcome {
	if !s.Capabilities().Enabled {
		return Outcome{Status: "permanent", Code: "push_disabled"}
	}
	if ttl <= 0 {
		return Outcome{Status: "expired", Code: "deadline_expired"}
	}
	if ttl > 24*time.Hour {
		ttl = 24 * time.Hour
	}
	if !safeClickURL(message.URL) {
		return Outcome{Status: "permanent", Code: "invalid_click_url"}
	}
	if message.URL == "" {
		message.URL = "/settings/notifications"
	}
	if message.Title == "" {
		message.Title = "Stacklab"
	}
	data, err := json.Marshal(message)
	if err != nil || len(data) > 3000 {
		return Outcome{Status: "permanent", Code: "payload_too_large"}
	}
	d, err := s.store.PushDevice(ctx, id)
	if errors.Is(err, store.ErrNotFound) || err == nil && (!d.Authorized || d.VAPIDGeneration != s.keys.generation()) {
		return Outcome{Status: "revoked", Code: "device_revoked"}
	}
	if err != nil {
		return Outcome{Status: "retry", Code: "store_unavailable"}
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	topic := ""
	if message.Tag != "" {
		hash := sha256.Sum256([]byte(message.Tag))
		topic = base64.RawURLEncoding.EncodeToString(hash[:24])
	}
	seconds := int(ttl / time.Second)
	if seconds < 1 {
		seconds = 1
	}
	response, err := webpush.SendNotificationWithContext(ctx, data, &webpush.Subscription{Endpoint: d.Endpoint, Keys: webpush.Keys{P256dh: d.P256dh, Auth: d.Auth}}, &webpush.Options{
		HTTPClient: authorizedClient{s: s, device: d}, Subscriber: s.subject, VAPIDPublicKey: s.keys.Public, VAPIDPrivateKey: s.keys.Private, TTL: seconds, Topic: topic,
	})
	outcome := Outcome{Status: "retry", Code: "provider_unavailable"}
	if errors.Is(err, ErrRevoked) || errors.Is(err, store.ErrNotFound) {
		outcome = Outcome{Status: "revoked", Code: "device_revoked"}
	} else if errors.Is(err, errSubscriptionChanged) {
		outcome = Outcome{Status: "retry", Code: "subscription_changed"}
	} else if errors.Is(err, webpush.ErrMaxPadExceeded) {
		outcome = Outcome{Status: "permanent", Code: "payload_too_large"}
	} else if errors.Is(err, errEndpoint) {
		outcome = Outcome{Status: "permanent", Code: "invalid_endpoint"}
	} else if err == nil && response != nil {
		outcome = classifyResponse(response, s.now())
		if response.Body != nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
			_ = response.Body.Close()
		}
	}
	code := outcome.Code
	if outcome.Status == "accepted" {
		code = ""
	}
	if err := s.store.RecordPushOutcome(ctx, id, d.Revision, outcome.Status == "accepted", outcome.Status == "revoked", code, s.now()); err != nil {
		// Never repeat an accepted provider call just because recording its status
		// failed. The durable dispatcher owns its own attempt commit semantics.
		if outcome.Status != "accepted" {
			return Outcome{Status: "retry", Code: "store_unavailable"}
		}
	}
	return outcome
}

func classifyResponse(response *http.Response, now time.Time) Outcome {
	status := response.StatusCode
	switch {
	case status >= 200 && status < 300:
		return Outcome{Status: "accepted"}
	case status == 404 || status == 410:
		return Outcome{Status: "revoked", Code: "subscription_expired"}
	case status == 408 || status == 429 || status >= 500:
		retry := 0
		value := response.Header.Get("Retry-After")
		if seconds, err := strconv.Atoi(value); err == nil && seconds > 0 {
			retry = seconds
		} else if date, err := http.ParseTime(value); err == nil && date.After(now) {
			retry = int(date.Sub(now) / time.Second)
		}
		if retry > 3600 {
			retry = 3600
		}
		code := "provider_unavailable"
		if status == 429 {
			code = "rate_limited"
		}
		return Outcome{Status: "retry", Code: code, RetryAfterSeconds: retry}
	case status == 401 || status == 403:
		return Outcome{Status: "permanent", Code: "provider_authorization_failed"}
	case status == 413:
		return Outcome{Status: "permanent", Code: "payload_too_large"}
	case status >= 300 && status < 400:
		return Outcome{Status: "permanent", Code: "provider_redirect_rejected"}
	default:
		return Outcome{Status: "permanent", Code: "provider_request_rejected"}
	}
}

func (s *Service) Test(ctx context.Context, id string) Outcome {
	now := s.now()
	return s.Send(ctx, id, Message{Title: "Stacklab", Body: "Test notification. Your device is subscribed to Stacklab alerts.", URL: "/settings/notifications", Tag: "stacklab-notification-test", OccurredAt: &now}, 5*time.Minute)
}

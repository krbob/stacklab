package store

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

func pushStoreFixture(t *testing.T) (*Store, time.Time) {
	t.Helper()
	s := openTestStore(t)
	now := time.Now().UTC()
	if err := s.SetPasswordHash(context.Background(), "test-hash", now); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateSessionAtPasswordVersion(context.Background(), Session{ID: "push-session", UserID: "local", CreatedAt: now, LastSeenAt: now, ExpiresAt: now.Add(time.Hour), PasswordVersion: 1}, 1); err != nil {
		t.Fatal(err)
	}
	return s, now
}
func pushRecord(id string) PushDeviceRecord {
	return PushDeviceRecord{ID: id, EndpointHash: id, Endpoint: "https://web.push.apple.com/" + id, P256dh: "test-key", Auth: "test-auth", Name: "Phone", BindingHash: id, SessionID: "push-session", VAPIDGeneration: "vapid"}
}

func TestPushEnrollmentLimitIsTransactionalAndAllowsEndpointRotation(t *testing.T) {
	s, now := pushStoreFixture(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	results := make(chan error, 12)
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			_, err := s.EnrollPushDevice(ctx, pushRecord(fmt.Sprint(id)), false, 10, now)
			results <- err
		}(i)
	}
	wg.Wait()
	close(results)
	accepted, limited := 0, 0
	for err := range results {
		switch {
		case err == nil:
			accepted++
		case errors.Is(err, ErrPushDeviceLimit):
			limited++
		default:
			t.Fatal(err)
		}
	}
	if accepted != 10 || limited != 2 {
		t.Fatalf("accepted=%d limited=%d", accepted, limited)
	}
	devices, err := s.PushDevices(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rotated := pushRecord("rotated")
	rotated.BindingHash = devices[0].BindingHash
	if _, err := s.EnrollPushDevice(ctx, rotated, false, 10, now.Add(time.Second)); err != nil {
		t.Fatalf("endpoint rotation at limit failed: %v", err)
	}
	previous, err := s.PushDevice(ctx, devices[0].ID)
	if err != nil || previous.Authorized {
		t.Fatalf("previous endpoint kept authorization: %+v %v", previous, err)
	}
}

func TestPushEnrollmentAndOutcomeCASPreserveRevocation(t *testing.T) {
	s, now := pushStoreFixture(t)
	ctx := context.Background()
	record, err := s.EnrollPushDevice(ctx, pushRecord("phone"), false, 10, now)
	if err != nil {
		t.Fatal(err)
	}
	refreshed, err := s.EnrollPushDevice(ctx, record, true, 10, now.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RecordPushOutcome(ctx, record.ID, record.Revision, false, true, "subscription_expired", now); err != nil {
		t.Fatal(err)
	}
	current, err := s.PushDevice(ctx, record.ID)
	if err != nil || !current.Authorized || current.Revision != refreshed.Revision {
		t.Fatalf("stale provider outcome revoked new enrollment: %+v %v", current, err)
	}
	if err := s.RevokeAllPushDevices(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.EnrollPushDevice(ctx, record, true, 10, now); !errors.Is(err, ErrPushDeviceRevoked) {
		t.Fatalf("refresh restored revoked grant: %v", err)
	}
	if _, err := s.EnrollPushDevice(ctx, record, false, 10, now.Add(2*time.Hour)); !errors.Is(err, ErrPushDeviceRevoked) {
		t.Fatalf("expired session enrolled grant: %v", err)
	}
}

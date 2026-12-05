package store

import (
	"testing"
	"time"
)

func TestGuardedAppSettingCASRejectsChangedDefaultsForInsertAndUpdate(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	const key, guard = "policy.stack", "policy.defaults"
	now := time.Now().UTC()
	if ok, err := s.CompareAndSetAppSettingWithGuard(ctx, key, "initial", "", guard, "", now); err != nil || !ok {
		t.Fatalf("initial insert: %t %v", ok, err)
	}
	if err := s.SetAppSetting(ctx, guard, "new default", now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.CompareAndSetAppSettingWithGuard(ctx, "another", "stale", "", guard, "", now.Add(2*time.Second)); err != nil || ok {
		t.Fatalf("stale insert: %t %v", ok, err)
	}
	if ok, err := s.CompareAndSetAppSettingWithGuard(ctx, key, "stale", now.Format(time.RFC3339Nano), guard, "", now.Add(2*time.Second)); err != nil || ok {
		t.Fatalf("stale update: %t %v", ok, err)
	}
	_, guardRevision, _ := s.AppSettingWithRevision(ctx, guard)
	if ok, err := s.CompareAndSetAppSettingWithGuard(ctx, key, "current", now.Format(time.RFC3339Nano), guard, guardRevision, now.Add(3*time.Second)); err != nil || !ok {
		t.Fatalf("reviewed update: %t %v", ok, err)
	}
	if got, _, _ := s.AppSettingWithRevision(ctx, key); got != "current" {
		t.Fatalf("wrong stored policy: %s", got)
	}
}

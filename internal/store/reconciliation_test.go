package store

import (
	"path/filepath"
	"testing"
	"time"
)

func TestReconciliationAtomicEvidenceBaselineAndAudit(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := t.Context()
	at := time.Now().UTC()
	old := StackDeployBaseline{StackID: "demo", ComposeSHA256: "old", LastDeployedAt: at}
	if err := db.UpsertStackDeployBaseline(ctx, old); err != nil {
		t.Fatal(err)
	}
	if err := db.SetAppSetting(ctx, "receipt", "first", at); err != nil {
		t.Fatal(err)
	}
	if err := db.SetAppSetting(ctx, "policy", "settings", at); err != nil {
		t.Fatal(err)
	}
	next := old
	next.ComposeSHA256 = "new"
	next.LastDeployedAt = at.Add(time.Second)
	rev := at.Format(time.RFC3339Nano)
	event := AuditEntry{ID: "collision", Action: "reconcile_deployment", TargetType: "stack", RequestedBy: "local", Result: "succeeded", RequestedAt: at, StackID: &old.StackID}
	if err := db.CreateAuditEntry(ctx, event); err != nil {
		t.Fatal(err)
	}
	check := func(expected StackDeployBaseline, receipt string, events int) {
		t.Helper()
		got, ok, err := db.StackDeployBaseline(ctx, "demo")
		if err != nil || !ok || got != expected {
			t.Fatalf("baseline: %+v %v", got, err)
		}
		data, _, err := db.AppSettingWithRevision(ctx, "receipt")
		if err != nil || data != receipt {
			t.Fatalf("receipt: %q %v", data, err)
		}
		audit, err := db.ListAuditEntries(ctx, AuditQuery{StackID: "demo", Limit: 10})
		if err != nil || len(audit.Items) != events {
			t.Fatalf("audit: %d %v", len(audit.Items), err)
		}
	}
	guards := map[string]string{"policy": rev, "defaults": ""}
	commit := func(revision string, previous StackDeployBaseline) (bool, error) {
		return db.ReconcileDeployment(ctx, "receipt", revision, "second", guards, previous, next, event)
	}
	if ok, err := commit(rev, old); ok || err == nil {
		t.Fatal("failed audit insert must abort the entire transaction")
	}
	check(old, "first", 1)
	event.ID = "accepted"
	guards["policy"] = ""
	if ok, err := commit(rev, old); ok || err != nil {
		t.Fatalf("stale policy: %v %v", ok, err)
	}
	guards["policy"] = rev
	if ok, err := commit(rev, next); ok || err != nil {
		t.Fatalf("stale baseline: %v %v", ok, err)
	}
	if ok, err := commit("", old); ok || err != nil {
		t.Fatalf("stale evidence: %v %v", ok, err)
	}
	check(old, "first", 1)
	if ok, err := commit(rev, old); !ok || err != nil {
		t.Fatalf("valid commit: %v %v", ok, err)
	}
	check(next, "second", 2)
	if ok, err := commit(rev, old); ok || err != nil {
		t.Fatalf("replayed evidence: %v %v", ok, err)
	}
	check(next, "second", 2)
}

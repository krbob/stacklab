package backup

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"stacklab/internal/config"
	"stacklab/internal/jobs"
	"stacklab/internal/store"
)

// TestNativeUpdateRecoveryOfflineRoundTrip is opt-in because it exercises the
// actual root helper. It needs no Docker daemon and never accesses installed
// Stacklab state. Cross-build backup.test and the helper, with helper ldflags:
// -X main.configurationPath=$ROOT/stacklab.env
// -X main.restoreSpoolRoot=$ROOT/helper-spool
// Then run backup.test as root with STACKLAB_UPDATE_RECOVERY_TEST_ROOT=$ROOT and
// STACKLAB_UPDATE_RECOVERY_TEST_HELPER=/absolute/path/to/the/built/helper.
// ROOT must be a nonexistent /var/lib/stacklab-update-recovery-test-<unique>.
func TestNativeUpdateRecoveryOfflineRoundTrip(t *testing.T) {
	base := os.Getenv("STACKLAB_UPDATE_RECOVERY_TEST_ROOT")
	helper := os.Getenv("STACKLAB_UPDATE_RECOVERY_TEST_HELPER")
	if runtime.GOOS != "linux" || os.Geteuid() != 0 || base == "" || helper == "" {
		t.Skip("requires opt-in root Linux helper integration")
	}
	if filepath.Dir(base) != "/var/lib" || !strings.HasPrefix(filepath.Base(base), "stacklab-update-recovery-test-") || !filepath.IsAbs(helper) {
		t.Fatal("integration requires an isolated, new /var/lib/stacklab-update-recovery-test-* root and an absolute helper path")
	}
	if _, err := exec.LookPath("restic"); err != nil {
		t.Skip("requires local restic")
	}
	if err := os.Mkdir(base, 0700); err != nil {
		t.Fatalf("test root must not already exist: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	cfg := config.Config{RootDir: filepath.Join(base, "workspace"), DataDir: filepath.Join(base, "state"), DatabasePath: filepath.Join(base, "state", "stacklab.db"), BackupHelperPath: helper}
	if err := os.WriteFile(filepath.Join(base, "stacklab.env"), []byte("STACKLAB_ROOT="+cfg.RootDir+"\nSTACKLAB_DATA_DIR="+cfg.DataDir+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(cfg.RootDir, "config", "app")
	outside := filepath.Join(cfg.RootDir, "config", "unrelated")
	for _, path := range []string{target, outside, cfg.DataDir, filepath.Join(base, "repository-parent")} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	before := []byte("version=old\n")
	if err := os.WriteFile(filepath.Join(target, "app.conf"), before, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "keep"), []byte("unrelated"), 0600); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(cfg.DatabasePath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	jobService := jobs.NewService(st)
	capture := NewNativeCapture(cfg, nil, nil)
	capture.stacks = captureReaderFixture{root: cfg.RootDir, compose: "services:\n  server:\n    image: example.invalid/fixture:before\n"}
	var writer captureContainer
	writer.ID = "before-update"
	writer.Config.Labels = map[string]string{"com.docker.compose.project": "app", "com.docker.compose.service": "server"}
	writer.State.Running = true
	writer.Mounts = append(writer.Mounts, struct {
		Type, Source, Destination, Name string
		RW                              bool
	}{Type: "bind", Source: target, Destination: "/config", RW: true})
	recoveryPhase := false
	capture.command = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if name != "docker" {
			return captureCommand(ctx, name, args...)
		}
		switch args[0] {
		case "ps":
			return []byte(writer.ID), nil
		case "inspect":
			return json.Marshal([]captureContainer{writer})
		case "stop":
			if recoveryPhase {
				t.Fatal("data recovery stopped a container")
			}
			writer.State.Running = false
			return nil, nil
		case "start":
			if recoveryPhase {
				t.Fatal("data recovery started a container")
			}
			writer.State.Running = true
			return nil, nil
		}
		return nil, errors.New("unexpected Docker command in isolated recovery test")
	}
	s := NewService(cfg, jobService, capture)
	if s.initErr != nil {
		t.Fatal(s.initErr)
	}
	repository := filepath.Join(base, "repository-parent", "repository")
	filesystem, err := FilesystemIdentity(filepath.Dir(repository))
	if err != nil {
		t.Fatal(err)
	}
	destination, err := s.SaveDestination(t.Context(), "", DestinationInput{Name: "isolated integration", Kind: "local", Repository: repository, ExpectedFilesystem: filesystem, Secrets: &Secrets{Password: "integration-fixture-only"}})
	if err != nil {
		t.Fatal(err)
	}
	initJob, err := s.StartRepositoryJob(t.Context(), destination.ID, "backup_repository_init", "integration")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.ExecuteRepositoryJob(t.Context(), initJob, destination.ID, "backup_repository_init", CheckRequest{}, RestoreRequest{}); err != nil {
		t.Fatal(err)
	}
	plan, err := s.SavePlan(t.Context(), "", Plan{Name: "isolated configuration", Enabled: true, Consistency: "stop", Sources: []Source{{ID: "config", Kind: "managed_config", StackID: "app", Path: target}}, Destinations: []Assignment{{Enabled: true, DestinationID: destination.ID}}})
	if err != nil {
		t.Fatal(err)
	}
	request := UpdateRecoveryRequest{StackID: "app", PlanID: plan.ID, SourceIDs: []string{"config"}, RestoreSourceIDs: []string{"config"}, ExpectedServices: []string{"server"}, AllowDataLoss: true}
	request.ExpectedFingerprint, err = s.ValidateUpdateBackup(t.Context(), "app", plan.ID, request.SourceIDs)
	if err != nil {
		t.Fatal(err)
	}
	parent, err := jobService.StartWithResources(t.Context(), "", "update_stacks", "integration", jobs.GlobalResource())
	if err != nil {
		t.Fatal(err)
	}
	ref, err := s.PrepareUpdateRecovery(t.Context(), parent, request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = jobService.StartWithResources(t.Context(), "", "unrelated_mutation", "integration", jobs.StackResource("other")); !errors.Is(err, jobs.ErrResourceConflict) {
		t.Fatalf("child backup released its parent's global reservation: %v", err)
	}
	if !writer.State.Running {
		t.Fatal("capture did not resume the original service")
	}
	if err = os.WriteFile(filepath.Join(target, "app.conf"), []byte("version=incompatible-new\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(target, "new-schema-file"), []byte("must disappear"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.RemoveAll(repository); err != nil {
		t.Fatal(err)
	}
	if err = os.RemoveAll(filepath.Join(s.directory, "staging")); err != nil {
		t.Fatal(err)
	}
	writer.ID, writer.State.Running = "after-update", false
	recoveryPhase = true
	restarted := NewService(cfg, jobService, capture)
	restarted.runner = offlineRecoveryRunner{t}
	if err = restarted.RestoreUpdateRecovery(t.Context(), parent, ref.ID); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(target, "app.conf"))
	if err != nil || string(data) != string(before) {
		t.Fatalf("original configuration was not recovered: %v", err)
	}
	info, err := os.Stat(filepath.Join(target, "app.conf"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("original permissions were not recovered")
	}
	if _, err = os.Stat(filepath.Join(target, "new-schema-file")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("new schema data survived exact replacement")
	}
	if data, err = os.ReadFile(filepath.Join(outside, "keep")); err != nil || string(data) != "unrelated" {
		t.Fatal("unapproved sibling changed")
	}
	if writer.State.Running {
		t.Fatal("recovery started candidate or original image")
	}
	if journals, err := capture.RecoveryJournals(t.Context()); err != nil || len(journals) != 0 {
		t.Fatalf("completed recovery journal remains: %v", err)
	}
	if err = restarted.ReleaseUpdateRecovery(t.Context(), parent, ref.ID); err != nil {
		t.Fatal(err)
	}
	t.Log("verified backup -> local retained archives -> restart -> offline exact restore passed; no Docker daemon or installed Stacklab paths used")
}

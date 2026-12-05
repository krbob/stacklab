package backup

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"stacklab/internal/jobs"
	"stacklab/internal/store"
)

type updateRecoveryFixture struct {
	writers   []Writer
	applied   int
	applyErr  error
	pathDrift bool
}

func (c *updateRecoveryFixture) Recover(context.Context) error { return nil }
func (c *updateRecoveryFixture) Preview(_ context.Context, plan Plan) ([]ManifestSource, error) {
	result := make([]ManifestSource, 0, len(plan.Sources))
	for i, source := range plan.Sources {
		item := ManifestSource{Source: source, OriginalPath: source.Path, SavedPath: fmt.Sprintf("source-%d.tar", i), Archive: true}
		if source.Kind != "stack_definition" {
			item.Writers = slices.Clone(c.writers)
		}
		if c.pathDrift {
			item.OriginalPath += "-changed"
		}
		result = append(result, item)
	}
	return result, nil
}
func (c *updateRecoveryFixture) PreviewRestore(_ context.Context, manifest Manifest, mappings []RestoreMapping) (RestorePreview, error) {
	preview := RestorePreview{Mappings: mappings}
	for _, source := range manifest.Sources {
		preview.Writers = append(preview.Writers, source.Writers...)
	}
	return preview, nil
}
func (c *updateRecoveryFixture) Prepare(ctx context.Context, plan Plan, id, directory string) (Manifest, error) {
	manifest := Manifest{Version: 1, RunID: id, PlanID: plan.ID, Consistency: plan.Consistency, CapturedAt: time.Now().UTC()}
	if err := os.MkdirAll(directory, 0700); err != nil {
		return manifest, err
	}
	sources, err := c.Preview(ctx, plan)
	if err != nil {
		return manifest, err
	}
	for _, source := range sources {
		path := filepath.Join(directory, source.SavedPath)
		file, createErr := os.Create(path)
		if createErr != nil {
			return manifest, createErr
		}
		if err = file.Close(); err != nil {
			return manifest, err
		}
		// A complete directory archive is also required by the real helper.
		if err = writeRecoveryFixtureTar(path); err != nil {
			return manifest, err
		}
		info, statErr := os.Stat(path)
		if statErr != nil {
			return manifest, statErr
		}
		source.SizeBytes = info.Size()
		manifest.Sources = append(manifest.Sources, source)
	}
	return manifest, nil
}

func writeRecoveryFixtureTar(path string) error {
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	archive := tar.NewWriter(file)
	content := "pre-update configuration"
	if err = archive.WriteHeader(&tar.Header{Name: ".", Typeflag: tar.TypeDir, Mode: 0700}); err == nil {
		err = archive.WriteHeader(&tar.Header{Name: "app.conf", Typeflag: tar.TypeReg, Mode: 0600, Size: int64(len(content))})
	}
	if err == nil {
		_, err = archive.Write([]byte(content))
	}
	return errors.Join(err, archive.Close(), file.Close())
}
func (c *updateRecoveryFixture) ApplyUpdateRecovery(ctx context.Context, manifest Manifest, mappings []RestoreMapping, directory, runID, stackID string, services []string) error {
	if err := validateUpdateRecoveryWriters(c.writers, stackID, services, true); err != nil {
		return err
	}
	c.applied++
	return c.applyErr
}

func newUpdateRecoveryFixture(t *testing.T) (*Service, *updateRecoveryFixture, store.Job, UpdateRecoveryRequest) {
	t.Helper()
	s, _, runner := newTestService(t)
	capture := &updateRecoveryFixture{writers: []Writer{{ContainerID: "old-container", StackID: "app", Service: "server", Running: true}}}
	s.capture = capture
	s.runner = updateRepositoryFixture{runner}
	destination := addDestination(t, s, "local")
	for _, kind := range []string{"config", "stacks"} {
		if err := os.MkdirAll(filepath.Join(s.cfg.RootDir, kind, "app"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	plan, err := s.SavePlan(t.Context(), "", Plan{Name: "app recovery", Enabled: true, Consistency: "stop", Sources: []Source{
		{ID: "config", Kind: "managed_config", StackID: "app", Path: filepath.Join(s.cfg.RootDir, "config", "app")},
		{ID: "definition", Kind: "stack_definition", StackID: "app", Path: filepath.Join(s.cfg.RootDir, "stacks", "app")},
	}, Destinations: []Assignment{{Enabled: true, DestinationID: destination.ID}}})
	if err != nil {
		t.Fatal(err)
	}
	request := UpdateRecoveryRequest{StackID: "app", PlanID: plan.ID, SourceIDs: []string{"config", "definition"}, RestoreSourceIDs: []string{"config"}, ExpectedServices: []string{"server"}, AllowDataLoss: true}
	request.ExpectedFingerprint, err = s.ValidateUpdateBackup(t.Context(), "app", plan.ID, request.SourceIDs)
	if err != nil {
		t.Fatal(err)
	}
	parent, err := s.jobs.StartWithResources(t.Context(), "", "update_stacks", "operator", jobs.StackResource("app"))
	if err != nil {
		t.Fatal(err)
	}
	return s, capture, parent, request
}

type offlineRecoveryRunner struct{ t *testing.T }

func (r offlineRecoveryRunner) Run(context.Context, string, []string, []string, string) ([]byte, error) {
	r.t.Fatal("automatic recovery attempted repository or network access")
	return nil, errors.New("offline")
}

func TestUpdateRecoverySurvivesStagingExpiryAndServiceRestartWithoutRepository(t *testing.T) {
	s, capture, parent, request := newUpdateRecoveryFixture(t)
	ref, err := s.PrepareUpdateRecovery(t.Context(), parent, request)
	if err != nil {
		t.Fatal(err)
	}
	if ref.RunID == "" || len(ref.SnapshotID) != 64 || ref.DestinationID == "" || !slices.Equal(ref.WriterServices, []string{"server"}) {
		t.Fatalf("incomplete durable reference: %+v", ref)
	}
	// Ordinary successful backup cleanup already removes staging. Recovery
	// must not depend on either that directory or a configured remote target.
	if err = os.RemoveAll(filepath.Join(s.directory, "staging")); err != nil {
		t.Fatal(err)
	}
	restarted := NewService(s.cfg, s.jobs, capture)
	restarted.runner = offlineRecoveryRunner{t}
	for id := range restarted.state.Destinations {
		delete(restarted.state.Destinations, id)
	}
	capture.writers[0].ContainerID = "new-container"
	capture.writers[0].Running = false
	if err = restarted.RestoreUpdateRecovery(t.Context(), parent, ref.ID); err != nil {
		t.Fatal(err)
	}
	if capture.applied != 1 {
		t.Fatal("local recovery was not applied")
	}
	_, record, err := restarted.readUpdateRecovery(parent.ID, ref.ID)
	if err != nil || record.State != "restored" || len(record.Manifest.Sources) != 1 || record.Manifest.Sources[0].Source.ID != "config" {
		t.Fatalf("recovery exceeded the approved subset or lost state: %+v %v", record, err)
	}
	if err = restarted.ReleaseUpdateRecovery(t.Context(), parent, ref.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(s.directory, "update-recovery", ref.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("completed local recovery was not released")
	}
}

func TestUpdateRecoveryValidationRejectsUnreviewedAndInexactScope(t *testing.T) {
	s, capture, _, request := newUpdateRecoveryFixture(t)
	for name, change := range map[string]func(*UpdateRecoveryRequest){
		"no consent":              func(r *UpdateRecoveryRequest) { r.AllowDataLoss = false },
		"missing selected source": func(r *UpdateRecoveryRequest) { r.RestoreSourceIDs = nil },
		"unknown source":          func(r *UpdateRecoveryRequest) { r.RestoreSourceIDs = []string{"other"} },
		"definition replacement":  func(r *UpdateRecoveryRequest) { r.RestoreSourceIDs = []string{"definition"} },
		"duplicate source":        func(r *UpdateRecoveryRequest) { r.RestoreSourceIDs = []string{"config", "config"} },
		"unknown writer":          func(r *UpdateRecoveryRequest) { r.ExpectedServices = []string{"other"} },
		"missing group":           func(r *UpdateRecoveryRequest) { r.ExpectedServices = nil },
		"stale plan":              func(r *UpdateRecoveryRequest) { r.ExpectedFingerprint = "stale" },
	} {
		t.Run(name, func(t *testing.T) {
			modified := clone(request)
			change(&modified)
			if err := s.ValidateUpdateRecoveryRequest(t.Context(), modified); err == nil {
				t.Fatal("unsafe recovery policy accepted")
			}
		})
	}
	plan := s.state.Plans[request.PlanID]
	for _, change := range []func(*Plan){func(p *Plan) { p.Consistency = "files" }, func(p *Plan) { p.Sources[0].Excludes = []string{"cache"} }} {
		modified := clone(plan)
		change(&modified)
		s.state.Plans[modified.ID] = modified
		r := clone(request)
		r.ExpectedFingerprint, _ = s.ValidateUpdateBackup(t.Context(), "app", modified.ID, r.SourceIDs)
		if err := s.ValidateUpdateRecoveryRequest(t.Context(), r); err == nil {
			t.Fatal("inexact recovery plan accepted")
		}
	}
	s.state.Plans[plan.ID] = plan
	capture.writers = append(capture.writers, Writer{StackID: "other", Service: "server"})
	if err := s.ValidateUpdateRecoveryRequest(t.Context(), request); err == nil {
		t.Fatal("cross-stack shared data accepted")
	}
	if len(s.state.Runs) != 0 {
		t.Fatal("read-only policy validation started a backup")
	}
}

func TestUpdateRecoveryRejectsChangedWritersPathsAndParentBeforeAnyWrite(t *testing.T) {
	s, capture, parent, request := newUpdateRecoveryFixture(t)
	ref, err := s.PrepareUpdateRecovery(t.Context(), parent, request)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.RestoreUpdateRecovery(t.Context(), parent, ref.ID); err == nil {
		t.Fatal("running writer accepted")
	}
	capture.writers[0].Running = false
	capture.writers[0].Service = "another-service"
	if err = s.RestoreUpdateRecovery(t.Context(), parent, ref.ID); err == nil {
		t.Fatal("unapproved replacement writer accepted")
	}
	capture.writers[0].Service = "server"
	capture.pathDrift = true
	if err = s.RestoreUpdateRecovery(t.Context(), parent, ref.ID); err == nil {
		t.Fatal("changed source path accepted")
	}
	capture.pathDrift = false
	wrong := parent
	wrong.ID = "different-parent"
	if err = s.RestoreUpdateRecovery(t.Context(), wrong, ref.ID); err == nil {
		t.Fatal("different maintenance job accepted")
	}
	if capture.applied != 0 {
		t.Fatal("rejected recovery changed data")
	}
}

func TestUpdateRecoveryCorruptionAndInterruptedWritesRetainArtifacts(t *testing.T) {
	for _, failure := range []string{"checksum", "partial write", "interrupted"} {
		t.Run(failure, func(t *testing.T) {
			s, capture, parent, request := newUpdateRecoveryFixture(t)
			ref, err := s.PrepareUpdateRecovery(t.Context(), parent, request)
			if err != nil {
				t.Fatal(err)
			}
			directory, record, err := s.readUpdateRecovery(parent.ID, ref.ID)
			if err != nil {
				t.Fatal(err)
			}
			capture.writers[0].Running = false
			switch failure {
			case "checksum":
				archive := filepath.Join(directory, record.Manifest.Sources[0].SavedPath)
				file, openErr := os.OpenFile(archive, os.O_APPEND|os.O_WRONLY, 0600)
				if openErr != nil {
					t.Fatal(openErr)
				}
				_, _ = file.WriteString("changed")
				_ = file.Close()
			case "partial write":
				capture.applyErr = errors.New("partial replacement")
			case "interrupted":
				record.State = "restoring"
				if err = writeUpdateRecoveryRecord(directory, record); err != nil {
					t.Fatal(err)
				}
			}
			if err = s.RestoreUpdateRecovery(t.Context(), parent, ref.ID); err == nil {
				t.Fatal("unsafe recovery succeeded")
			}
			if err = s.ReleaseUpdateRecovery(t.Context(), parent, ref.ID); err == nil {
				t.Fatal("failed recovery artifacts were released")
			}
			if _, err = os.Stat(filepath.Join(directory, record.Manifest.Sources[0].SavedPath)); err != nil {
				t.Fatal("failed recovery archive lost")
			}
			if failure != "partial write" && capture.applied != 0 {
				t.Fatal("unverified/interrupted recovery reached helper")
			}
		})
	}
}

func TestNativeUpdateRecoveryNeverStopsUnexpectedWritersAndHoldsPartialWrites(t *testing.T) {
	for _, mode := range []string{"running", "outside group", "partial", "success", "restart during preflight", "checksum changed"} {
		t.Run(mode, func(t *testing.T) {
			capture, data, _ := captureFixture(t)
			stage := t.TempDir()
			writeReviewTar(t, filepath.Join(stage, "source.tar"), "recovery")
			helper := filepath.Join(t.TempDir(), "helper")
			if err := os.WriteFile(helper, []byte("#!/bin/sh\ncat >/dev/null\nprintf '0123456789abcdef0123456789abcdef0123456789abcdef\n'\n"), 0700); err != nil {
				t.Fatal(err)
			}
			capture.cfg.BackupHelperPath = helper
			var writer captureContainer
			writer.ID = "replacement"
			writer.Config.Labels = map[string]string{"com.docker.compose.project": "demo", "com.docker.compose.service": "app"}
			writer.State.Running = mode == "running"
			if mode == "outside group" {
				writer.Config.Labels["com.docker.compose.service"] = "other"
			}
			writer.Mounts = append(writer.Mounts, struct {
				Type, Source, Destination, Name string
				RW                              bool
			}{Type: "bind", Source: data, Destination: "/data", RW: true})
			applied, released := 0, 0
			capture.command = func(_ context.Context, _ string, args ...string) ([]byte, error) {
				switch args[0] {
				case "ps":
					return []byte(writer.ID), nil
				case "inspect":
					return json.Marshal([]captureContainer{writer})
				case "check-target":
					return nil, nil
				case "check-restores":
					if mode == "restart during preflight" {
						writer.State.Running = true
					}
					return nil, nil
				case "apply-restore":
					applied++
					if mode == "partial" {
						return nil, errors.New("partial write")
					}
					return nil, nil
				case "release-restore":
					released++
					return nil, nil
				case "stop", "start":
					t.Fatalf("automatic restore changed container lifecycle: %v", args)
				}
				return nil, fmt.Errorf("unexpected command %v", args)
			}
			manifest := Manifest{Version: 1, Sources: []ManifestSource{{Source: Source{ID: "source", Kind: "managed_config"}, SavedPath: "source.tar", Archive: true}}}
			archiveBytes, readErr := os.ReadFile(filepath.Join(stage, "source.tar"))
			if readErr != nil {
				t.Fatal(readErr)
			}
			digest := sha256.Sum256(archiveBytes)
			manifest.Sources[0].recoverySHA256 = hex.EncodeToString(digest[:])
			if mode == "checksum changed" {
				manifest.Sources[0].recoverySHA256 = strings.Repeat("0", 64)
			}
			err := capture.ApplyUpdateRecovery(t.Context(), manifest, []RestoreMapping{{SourceID: "source", Target: data, Mode: "replace"}}, stage, "auto-recovery", "demo", []string{"app"})
			if mode == "success" {
				if err != nil || applied != 1 || released != 1 {
					t.Fatalf("success: applied=%d released=%d err=%v", applied, released, err)
				}
			} else if err == nil {
				t.Fatal("unsafe recovery succeeded")
			}
			if mode == "partial" {
				journal, readErr := capture.readRecoveryJournal("auto-recovery")
				if readErr != nil || !journal.HoldStopped || len(journal.Writers) != 1 || len(journal.PreparedTokens) != 1 || released != 0 || !strings.Contains(err.Error(), "remain stopped") {
					t.Fatalf("partial write lost containment: %+v %v released=%d err=%v", journal, readErr, released, err)
				}
				if recoverErr := capture.Recover(t.Context()); recoverErr == nil {
					t.Fatal("restart auto-recovered partial writes")
				}
			} else if mode != "success" && applied != 0 {
				t.Fatal("unapproved writer reached apply")
			}
		})
	}
}

package maintenancejobs

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"stacklab/internal/backup"
	"stacklab/internal/stacks"
	"stacklab/internal/store"
)

type fakeRecoveryBackups struct {
	fakeUpdateBackups
	request                      backup.UpdateRecoveryRequest
	prepared, restored, released int
	restoreErr                   error
	parentID, recoveryID         string
}

func (b *fakeRecoveryBackups) ValidateUpdateRecoveryRequest(context.Context, backup.UpdateRecoveryRequest) error {
	return nil
}
func (b *fakeRecoveryBackups) PrepareUpdateRecovery(_ context.Context, job store.Job, request backup.UpdateRecoveryRequest) (backup.UpdateRecovery, error) {
	b.prepared++
	b.request = request
	b.parentID, b.recoveryID = job.ID, "update_local"
	return backup.UpdateRecovery{ID: b.recoveryID, RunID: "run_local", StackID: request.StackID, DestinationID: "repo", SnapshotID: strings.Repeat("d", 64), WriterServices: []string{"db"}}, nil
}
func (b *fakeRecoveryBackups) RestoreUpdateRecovery(_ context.Context, job store.Job, id string) error {
	if job.ID != b.parentID || id != b.recoveryID {
		return errors.New("wrong recovery owner")
	}
	b.restored++
	return b.restoreErr
}
func (b *fakeRecoveryBackups) ReleaseUpdateRecovery(_ context.Context, job store.Job, id string) error {
	if job.ID != b.parentID || id != b.recoveryID {
		return errors.New("wrong recovery owner")
	}
	b.released++
	return nil
}

type fakeSelectedRecoveryReader struct {
	*fakeMaintenanceStackReader
	selected, required, dataServices []string
	dataCalls                        int
}

func (r *fakeSelectedRecoveryReader) PrepareMaintenanceRollbackForServices(ctx context.Context, jobID string, baseline stacks.MaintenanceHealthBaseline, names, required []string) (stacks.MaintenanceRollback, string, error) {
	r.selected, r.required = slices.Clone(names), slices.Clone(required)
	return r.PrepareMaintenanceRollback(ctx, jobID, baseline)
}
func (r *fakeSelectedRecoveryReader) RollbackMaintenanceImagesAndData(ctx context.Context, images stacks.MaintenanceRollback, after stacks.MaintenanceHealthReport, upFailed bool, data []string, restore func(context.Context) error) (stacks.MaintenanceImageRecovery, error) {
	r.dataCalls++
	r.dataServices = slices.Clone(data)
	if err := restore(ctx); err != nil {
		return stacks.MaintenanceImageRecovery{}, err
	}
	return stacks.MaintenanceImageRecovery{Summary: "Original data and images verified", DataRestored: true}, nil
}

func recoveryMaintenance(t *testing.T) (*Service, *fakeSelectedRecoveryReader, *fakeRecoveryBackups) {
	t.Helper()
	reader := &fakeSelectedRecoveryReader{fakeMaintenanceStackReader: fakeMaintenanceReader()}
	s := newMaintenanceTestService(t, reader.fakeMaintenanceStackReader)
	s.stackReader = reader
	b := &fakeRecoveryBackups{fakeUpdateBackups: fakeUpdateBackups{fingerprint: strings.Repeat("a", 64)}}
	s.ConfigureUpdateProtection(b)
	_, err := s.SetUpdateProtection(t.Context(), "demo", UpdateProtectionPolicy{
		Mode: ProtectionImageAndData, ServiceModes: map[string]string{"db": ProtectionImage},
		BackupPlanID: "plan", BackupSourceIDs: []string{"data", "definition"}, BackupPlanFingerprint: b.fingerprint,
		RestoreSourceIDs: []string{"data"}, DataLossConsent: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return s, reader, b
}

func TestLocalRecoveryFrozenAtAdmissionAndReleasedOnSuccessfulUpdate(t *testing.T) {
	s, r, b := recoveryMaintenance(t)
	job, run, err := s.StartUpdate(t.Context(), UpdateRequest{Target: UpdateTarget{Mode: "selected", StackIDs: []string{"demo"}}}, "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.SetUpdateProtection(t.Context(), "demo", UpdateProtectionPolicy{Mode: ProtectionOff}); err != nil {
		t.Fatal(err)
	}
	finished, err := s.ExecuteUpdate(t.Context(), job, run)
	if err != nil || finished.State != "succeeded" {
		t.Fatalf("job %+v: %v", finished, err)
	}
	if b.prepared != 1 || b.restored != 0 || b.released != 1 || r.released != 1 {
		t.Fatalf("unexpected recovery lifecycle: %+v %+v", b, r)
	}
	if !slices.Equal(b.request.SourceIDs, []string{"data", "definition"}) || !slices.Equal(b.request.RestoreSourceIDs, []string{"data"}) || !b.request.AllowDataLoss {
		t.Fatalf("lost approved scope: %+v", b.request)
	}
	if !slices.Equal(r.required, []string{"app", "db"}) {
		t.Fatalf("incomplete required images: %v", r.required)
	}
	persisted, _ := s.jobs.Get(t.Context(), job.ID)
	for _, step := range persisted.Workflow.Steps {
		if step.Action == "backup_before" && (step.UpdateRecoveryID != "update_local" || step.BackupSnapshotID == "") {
			t.Fatalf("missing durable recovery reference: %+v", step)
		}
	}
}

func TestFailedDeploymentRestoresDataWritersAndImagesTogether(t *testing.T) {
	s, r, b := recoveryMaintenance(t)
	r.stepResults["demo/up"] = []maintenanceStepResult{{Err: errors.New("candidate failed to start")}}
	finished, err := s.RunUpdate(t.Context(), UpdateRequest{Target: UpdateTarget{Mode: "selected", StackIDs: []string{"demo"}}}, "test")
	if err != nil || finished.State != "failed" {
		t.Fatalf("job %+v: %v", finished, err)
	}
	if b.restored != 1 || b.released != 1 || r.dataCalls != 1 || !slices.Equal(r.dataServices, []string{"app", "db"}) {
		t.Fatalf("writer group or lifecycle lost: %+v %+v", r, b)
	}
	if !strings.Contains(finished.ErrorMessage, "data recovery") {
		t.Fatalf("missing outcome: %s", finished.ErrorMessage)
	}
	last := finished.Workflow.Steps[len(finished.Workflow.Steps)-1]
	if last.Action != "rollback_images_and_data" || last.State != "succeeded" || !last.DataRestored || last.UpdateRecoveryID != "update_local" {
		t.Fatalf("wrong durable recovery outcome: %+v", last)
	}
}

func TestFailedDataRestoreRetainsBothRecoverySets(t *testing.T) {
	s, r, b := recoveryMaintenance(t)
	r.stepResults["demo/up"] = []maintenanceStepResult{{Err: errors.New("candidate failed")}}
	b.restoreErr = errors.New("local archive could not be applied")
	finished, err := s.RunUpdate(t.Context(), UpdateRequest{Target: UpdateTarget{Mode: "selected", StackIDs: []string{"demo"}}}, "test")
	if err != nil || finished.State != "failed" {
		t.Fatalf("job %+v: %v", finished, err)
	}
	if b.restored != 1 || b.released != 0 || r.released != 0 {
		t.Fatalf("recovery material was discarded: %+v %+v", b, r)
	}
	last := finished.Workflow.Steps[len(finished.Workflow.Steps)-1]
	if last.State != "failed" || last.DataRestored {
		t.Fatalf("restore failure hidden: %+v", last)
	}
}

func TestPrepareImagesFailureCleansLocalDataWithoutDeploying(t *testing.T) {
	s, r, b := recoveryMaintenance(t)
	r.prepareErr = errors.New("a required original image is ineligible")
	finished, err := s.RunUpdate(t.Context(), UpdateRequest{Target: UpdateTarget{Mode: "selected", StackIDs: []string{"demo"}}, Options: UpdateOptions{PullImages: true}}, "test")
	if err != nil || finished.State != "failed" {
		t.Fatalf("job %+v: %v", finished, err)
	}
	if b.prepared != 1 || b.released != 1 || b.restored != 0 {
		t.Fatalf("bad pre-deploy cleanup: %+v", b)
	}
	for _, call := range r.stepCalls {
		if call.Action == "pull" || call.Action == "up" {
			t.Fatalf("unprotected deployment continued: %+v", call)
		}
	}
}

func TestStatelessSiblingUpdateDoesNotCaptureOrRestoreData(t *testing.T) {
	s, r, b := recoveryMaintenance(t)
	finished, err := s.RunUpdate(t.Context(), UpdateRequest{Target: UpdateTarget{Mode: "selected", StackIDs: []string{"demo"}, ExcludedServices: map[string][]string{"demo": {"app"}}}}, "test")
	if err != nil || finished.State != "succeeded" {
		t.Fatalf("job %+v: %v", finished, err)
	}
	if b.prepared != 0 || b.called || b.restored != 0 || len(r.required) != 0 || !slices.Equal(r.selected, []string{"db"}) {
		t.Fatalf("stateless sibling captured unrelated data: %+v %+v", b, r)
	}
	for _, step := range finished.Workflow.Steps {
		if step.Action == "backup_before" || step.Action == "rollback_images_and_data" {
			t.Fatalf("wrong workflow: %+v", step)
		}
	}
}

func TestIncompleteDataGroupBlocksOnlyItsStack(t *testing.T) {
	s, r, b := recoveryMaintenance(t)
	p, err := s.GetUpdateProtection(t.Context(), "demo")
	if err != nil {
		t.Fatal(err)
	}
	p.ServiceModes = nil
	if _, err = s.SetUpdateProtection(t.Context(), "demo", p); err != nil {
		t.Fatal(err)
	}
	other := r.details["demo"]
	other.Stack.ID = "other"
	r.details["other"] = other
	finished, err := s.RunUpdate(t.Context(), UpdateRequest{Target: UpdateTarget{Mode: "all", ExcludedServices: map[string][]string{"demo": {"db"}}}}, "test")
	if err != nil || finished.State != "failed" {
		t.Fatalf("job %+v: %v", finished, err)
	}
	if b.prepared != 0 {
		t.Fatal("partial data group was captured")
	}
	otherUp := false
	for _, call := range r.stepCalls {
		if call.StackID == "demo" {
			t.Fatalf("blocked stack executed work: %+v", call)
		}
		otherUp = otherUp || call.StackID == "other" && call.Action == "up"
	}
	if !otherUp || !strings.Contains(finished.ErrorMessage, "recovery group") {
		t.Fatalf("independent update blocked: %+v", finished)
	}
}

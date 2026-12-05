package maintenancejobs

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"stacklab/internal/backup"
	"stacklab/internal/stacks"
	"stacklab/internal/store"
)

type policyRecoveryBackups struct {
	fakeUpdateBackups
	reviewed      backup.UpdateRecoveryRequest
	validationErr error
}

type policyEligibilityReader struct {
	*fakeMaintenanceStackReader
	review map[string]stacks.MaintenanceRollbackEligibility
	err    error
	names  []string
}

func (r *policyEligibilityReader) ReviewMaintenanceRollbackEligibility(_ context.Context, _ string, names []string) (map[string]stacks.MaintenanceRollbackEligibility, error) {
	r.names = slices.Clone(names)
	return r.review, r.err
}

func TestProtectionOriginalEligibilityBlocksDataButWarnsForImages(t *testing.T) {
	reader := &policyEligibilityReader{fakeMaintenanceStackReader: fakeMaintenanceReader(), review: map[string]stacks.MaintenanceRollbackEligibility{
		"app": {Eligible: true},
		"db":  {Reasons: []string{"Compose secrets or configs prevent verifying the complete deployed configuration for automatic image recovery."}},
	}}
	s := newMaintenanceTestService(t, reader.fakeMaintenanceStackReader)
	s.stackReader = reader
	backups := &policyRecoveryBackups{fakeUpdateBackups: fakeUpdateBackups{fingerprint: strings.Repeat("d", 64)}}
	s.ConfigureUpdateProtection(backups)
	image, err := s.SetUpdateProtection(t.Context(), "demo", UpdateProtectionPolicy{Mode: ProtectionImage})
	if err != nil || len(image.BlockedReasons) != 0 || len(image.EffectiveServices[1].BlockedReasons) != 1 || image.EffectiveServices[0].Readiness != "healthy" {
		t.Fatalf("image eligibility should be a service warning; HTTP readiness may be healthy: %+v %v", image, err)
	}
	data := UpdateProtectionPolicy{Mode: ProtectionImageAndData, ServiceModes: map[string]string{"db": ProtectionImage}, BackupPlanID: "plan", BackupPlanFingerprint: backups.fingerprint, BackupSourceIDs: []string{"data"}, RestoreSourceIDs: []string{"data"}, DataLossConsent: true}
	if _, err := s.SetUpdateProtection(t.Context(), "demo", data); !errors.Is(err, ErrInvalidUpdateProtection) || !strings.Contains(err.Error(), "Service db: Compose secrets") {
		t.Fatalf("ineligible image-mode writer accepted for data recovery: %v", err)
	}
	current, err := s.GetUpdateProtection(t.Context(), "demo")
	if err != nil || current.Revision != image.Revision || current.Mode != ProtectionImage {
		t.Fatalf("rejected data policy persisted: %+v %v", current, err)
	}
	setTestProtectionDefault(t, s, ProtectionImageAndData)
	data.Mode = ProtectionInherit
	inherited, err := s.SetUpdateProtection(t.Context(), "demo", data)
	if err != nil || len(inherited.BlockedReasons) != 1 || !strings.Contains(inherited.BlockedReasons[0], "Service db:") {
		t.Fatalf("inherited policy must report current blockers: %+v %v", inherited, err)
	}
	reader.err = errors.New("private diagnostic must not appear in policy")
	failedReview, err := s.GetUpdateProtection(t.Context(), "demo")
	if err != nil || len(failedReview.BlockedReasons) != 2 || strings.Contains(strings.Join(failedReview.BlockedReasons, " "), "private diagnostic") {
		t.Fatalf("failed review not safely reported: %+v %v", failedReview, err)
	}
	reader.err = nil
	off, err := s.SetUpdateProtection(t.Context(), "demo", UpdateProtectionPolicy{Mode: ProtectionImage, ServiceModes: map[string]string{"db": ProtectionOff}})
	if err != nil || !slices.Equal(reader.names, []string{"app"}) || len(off.EffectiveServices[1].BlockedReasons) != 0 {
		t.Fatalf("off service must not affect image review: %+v %v names=%v", off, err, reader.names)
	}
}

func (b *policyRecoveryBackups) ValidateUpdateRecoveryRequest(_ context.Context, request backup.UpdateRecoveryRequest) error {
	b.reviewed = request
	return b.validationErr
}

func setTestProtectionDefault(t *testing.T, s *Service, mode string) UpdateProtectionDefaults {
	t.Helper()
	defaults, err := s.GetUpdateProtectionDefaults(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defaults.Mode = mode
	defaults, err = s.SetUpdateProtectionDefaults(t.Context(), defaults)
	if err != nil {
		t.Fatal(err)
	}
	return defaults
}

func TestProtectionDefaultsPreserveLegacyChoicesAndReachFutureStacks(t *testing.T) {
	reader := fakeMaintenanceReader()
	s := newMaintenanceTestService(t, reader)
	ctx := t.Context()
	initial, err := s.GetUpdateProtection(ctx, "demo")
	if err != nil || initial.Mode != ProtectionInherit || initial.EffectiveMode != ProtectionOff || initial.AutoRollback {
		t.Fatalf("initial: %+v %v", initial, err)
	}
	if err := s.jobs.Store().SetAppSetting(ctx, store.StackUpdateProtectionKey("demo"), `{"auto_rollback":false}`, time.Now()); err != nil {
		t.Fatal(err)
	}
	defaults := setTestProtectionDefault(t, s, ProtectionImage)
	legacy, err := s.GetUpdateProtection(ctx, "demo")
	if err != nil || legacy.Mode != ProtectionOff || legacy.EffectiveMode != ProtectionOff || legacy.AutoRollback {
		t.Fatalf("legacy choice inherited unexpectedly: %+v %v", legacy, err)
	}
	future := reader.details["demo"]
	future.Stack.ID = "future"
	reader.details["future"] = future
	inherited, err := s.GetUpdateProtection(ctx, "future")
	if err != nil || inherited.Mode != ProtectionInherit || inherited.EffectiveMode != ProtectionImage || !inherited.AutoRollback || inherited.DefaultsRevision != defaults.Revision || inherited.DefaultsMode != defaults.Mode {
		t.Fatalf("future inheritance: %+v %v", inherited, err)
	}
	for _, service := range inherited.EffectiveServices {
		if service.Mode != ProtectionImage {
			t.Fatalf("service mode %+v", service)
		}
	}
	if _, err := s.SetUpdateProtectionDefaults(ctx, UpdateProtectionDefaults{Revision: initial.DefaultsRevision, Mode: ProtectionOff}); !errors.Is(err, ErrUpdateProtectionChanged) {
		t.Fatalf("stale defaults write: %v", err)
	}
}

func TestProtectionConsentRestoreScopeAndCoupledServices(t *testing.T) {
	reader := fakeMaintenanceReader()
	s := newMaintenanceTestService(t, reader)
	backups := &policyRecoveryBackups{fakeUpdateBackups: fakeUpdateBackups{fingerprint: strings.Repeat("d", 64)}}
	s.ConfigureUpdateProtection(backups)
	policy := UpdateProtectionPolicy{Mode: ProtectionImage, ServiceModes: map[string]string{"db": ProtectionImageAndData}, BackupPlanID: "plan", BackupPlanFingerprint: backups.fingerprint, BackupSourceIDs: []string{"definition", "data"}, RestoreSourceIDs: []string{"data"}}
	if _, err := s.SetUpdateProtection(t.Context(), "demo", policy); !errors.Is(err, ErrInvalidUpdateProtection) || !strings.Contains(err.Error(), "Approve discarding") {
		t.Fatalf("data recovery accepted without loss consent: %v", err)
	}
	policy.DataLossConsent = true
	policy.EffectiveMode = ProtectionOff // Client-supplied derived fields are never trusted.
	policy.RecoveryGroup = &UpdateProtectionRecoveryGroup{Services: []string{"outsider"}}
	saved, err := s.SetUpdateProtection(t.Context(), "demo", policy)
	if err != nil {
		t.Fatal(err)
	}
	if !saved.AutoRollback || saved.EffectiveMode != ProtectionImage || saved.RecoveryGroup == nil || !slices.Equal(saved.RecoveryGroup.Services, []string{"db"}) {
		t.Fatalf("resolved policy: %+v", saved)
	}
	if !slices.Equal(backups.reviewed.ExpectedServices, []string{"app", "db"}) || !slices.Equal(backups.reviewed.RestoreSourceIDs, []string{"data"}) || !backups.reviewed.AllowDataLoss {
		t.Fatalf("wrong coupled writer approval: %+v", backups.reviewed)
	}
	for _, ids := range [][]string{{}, {"unknown"}, {"data", "data"}} {
		invalid := policy
		invalid.RestoreSourceIDs = ids
		if _, err := s.SetUpdateProtection(t.Context(), "demo", invalid); !errors.Is(err, ErrInvalidUpdateProtection) {
			t.Fatalf("invalid restore source selection %v accepted: %v", ids, err)
		}
	}
	backups.validationErr = errors.New("selected restore source has exclusions")
	if _, err := s.SetUpdateProtection(t.Context(), "demo", policy); !errors.Is(err, ErrInvalidUpdateProtection) {
		t.Fatalf("unsafe backup engine scope accepted: %v", err)
	}
	loaded, err := s.GetUpdateProtection(t.Context(), "demo")
	if err != nil || len(loaded.BlockedReasons) != 1 || !strings.Contains(loaded.BlockedReasons[0], "exclusions") {
		t.Fatalf("newly ineligible saved policy hidden: %+v %v", loaded, err)
	}
	if loaded.EffectiveServices[0].Name != "app" || len(loaded.EffectiveServices[0].BlockedReasons) != 0 {
		t.Fatal("data-only failure incorrectly blocks the image-only service")
	}
}

func TestProtectionInheritedDataIsBlockedWithoutInventingApproval(t *testing.T) {
	s := newMaintenanceTestService(t, fakeMaintenanceReader())
	setTestProtectionDefault(t, s, ProtectionImageAndData)
	policy, err := s.GetUpdateProtection(t.Context(), "demo")
	if err != nil || policy.Mode != ProtectionInherit || policy.RecoveryGroup == nil || len(policy.BlockedReasons) < 3 || policy.BackupPlanID != "" || policy.DataLossConsent {
		t.Fatalf("unsafe inherited data default: %+v %v", policy, err)
	}
	policy.ServiceModes = map[string]string{"app": ProtectionOff, "db": ProtectionImage}
	saved, err := s.SetUpdateProtectionIfCurrent(t.Context(), "demo", policy, &policy.Revision)
	if err != nil || len(saved.BlockedReasons) != 0 || saved.RecoveryGroup != nil || !saved.AutoRollback {
		t.Fatalf("all services overridden safely: %+v %v", saved, err)
	}
	policy.ServiceModes["renamed"] = ProtectionImage
	if _, err := s.SetUpdateProtection(t.Context(), "demo", policy); !errors.Is(err, ErrInvalidUpdateProtection) {
		t.Fatalf("unknown service accepted: %v", err)
	}
}

func TestProtectionBulkReviewPreservesScopeAndAppliesIndividualCAS(t *testing.T) {
	reader := fakeMaintenanceReader()
	second := reader.details["demo"]
	second.Stack.ID = "second"
	reader.details["second"] = second
	s := newMaintenanceTestService(t, reader)
	backups := &fakeUpdateBackups{fingerprint: strings.Repeat("f", 64)}
	s.ConfigureUpdateProtection(backups)
	old := UpdateProtectionPolicy{Mode: ProtectionOff, ServiceModes: map[string]string{"db": ProtectionOff}, BackupPlanID: "dedicated", BackupPlanFingerprint: backups.fingerprint, BackupSourceIDs: []string{"definition", "data"}, RestoreSourceIDs: []string{"data"}, DataLossConsent: true}
	if _, err := s.SetUpdateProtection(t.Context(), "demo", old); err != nil {
		t.Fatal(err)
	}
	before, _ := s.GetUpdateProtection(t.Context(), "demo")
	preview, err := s.PreviewUpdateProtectionBulk(t.Context(), UpdateProtectionBulkPreviewRequest{Target: UpdateProtectionBulkTarget{Mode: "all"}, Mode: ProtectionImage})
	if err != nil || len(preview.Items) != 2 {
		t.Fatalf("preview: %+v %v", preview, err)
	}
	after, _ := s.GetUpdateProtection(t.Context(), "demo")
	if !reflect.DeepEqual(before, after) {
		t.Fatal("preview mutated the policy")
	}
	proposed := preview.Items[0].Policy
	if proposed.BackupPlanID != old.BackupPlanID || proposed.BackupPlanFingerprint != old.BackupPlanFingerprint || !slices.Equal(proposed.BackupSourceIDs, before.BackupSourceIDs) || proposed.ServiceModes["db"] != ProtectionOff || !slices.Equal(proposed.RestoreSourceIDs, old.RestoreSourceIDs) || !proposed.DataLossConsent {
		t.Fatalf("bulk changed approved scope: %+v", proposed)
	}
	if _, err := s.SetUpdateProtection(t.Context(), "demo", UpdateProtectionPolicy{Mode: ProtectionOff}); err != nil {
		t.Fatal(err)
	}
	late := second
	late.Stack.ID = "created-after-review"
	reader.details[late.Stack.ID] = late
	request := UpdateProtectionBulkApplyRequest{}
	for _, item := range preview.Items {
		request.Items = append(request.Items, UpdateProtectionBulkApplyItem{StackID: item.StackID, Policy: item.Policy})
	}
	result, err := s.ApplyUpdateProtectionBulk(t.Context(), request)
	if err != nil || result.Items[0].Status != "conflict" || result.Items[1].Status != "applied" {
		t.Fatalf("partial CAS: %+v %v", result, err)
	}
	unchanged, _ := s.GetUpdateProtection(t.Context(), "created-after-review")
	if unchanged.Mode != ProtectionInherit || unchanged.AutoRollback {
		t.Fatalf("bulk affected unreviewed future stack: %+v", unchanged)
	}
	current, _ := s.GetUpdateProtection(t.Context(), "second")
	if current.Mode != ProtectionImage || !current.AutoRollback {
		t.Fatalf("successful item not applied: %+v", current)
	}
}

func TestProtectionBulkDefaultsChangeAndMalformedReviewCannotOverwrite(t *testing.T) {
	s := newMaintenanceTestService(t, fakeMaintenanceReader())
	preview, err := s.PreviewUpdateProtectionBulk(t.Context(), UpdateProtectionBulkPreviewRequest{Target: UpdateProtectionBulkTarget{Mode: "selected", StackIDs: []string{"demo"}}, Mode: ProtectionInherit})
	if err != nil {
		t.Fatal(err)
	}
	setTestProtectionDefault(t, s, ProtectionImage)
	request := UpdateProtectionBulkApplyRequest{Items: []UpdateProtectionBulkApplyItem{{StackID: "demo", Policy: preview.Items[0].Policy}}}
	result, err := s.ApplyUpdateProtectionBulk(t.Context(), request)
	if err != nil || result.Items[0].Status != "conflict" {
		t.Fatalf("stale inherited defaults accepted: %+v %v", result, err)
	}
	if _, revision, _ := s.jobs.Store().AppSettingWithRevision(t.Context(), store.StackUpdateProtectionKey("demo")); revision != "" {
		t.Fatal("conflict created a saved override")
	}
	request.Items[0].Policy.Revision = ""
	if _, err := s.ApplyUpdateProtectionBulk(t.Context(), request); !errors.Is(err, ErrInvalidUpdateProtection) {
		t.Fatalf("unreviewed apply accepted: %v", err)
	}
	if _, err := s.PreviewUpdateProtectionBulk(t.Context(), UpdateProtectionBulkPreviewRequest{Target: UpdateProtectionBulkTarget{Mode: "selected", StackIDs: []string{"demo", "demo"}}}); !errors.Is(err, ErrInvalidUpdateProtection) {
		t.Fatalf("duplicate selection accepted: %v", err)
	}
}

func TestProtectionBulkDataModeNeverSelectsPlanOrSources(t *testing.T) {
	s := newMaintenanceTestService(t, fakeMaintenanceReader())
	consent := true
	preview, err := s.PreviewUpdateProtectionBulk(t.Context(), UpdateProtectionBulkPreviewRequest{Target: UpdateProtectionBulkTarget{Mode: "all"}, Mode: ProtectionImageAndData, DataLossConsent: &consent})
	if err != nil || len(preview.Items) != 1 || preview.Items[0].Error == "" || preview.Items[0].Policy.BackupPlanID != "" || len(preview.Items[0].Policy.RestoreSourceIDs) != 0 {
		t.Fatalf("data bulk invented recovery approval: %+v %v", preview, err)
	}
	result, err := s.ApplyUpdateProtectionBulk(t.Context(), UpdateProtectionBulkApplyRequest{Items: []UpdateProtectionBulkApplyItem{{StackID: "demo", Policy: preview.Items[0].Policy}}})
	if err != nil || result.Items[0].Status != "invalid" {
		t.Fatalf("invalid data policy applied: %+v %v", result, err)
	}
}

func TestProtectionReadinessDoesNotInventProbeEvidence(t *testing.T) {
	healthy, unhealthy := "healthy", "unhealthy"
	detail := stacks.StackDetail{Containers: []stacks.Container{{ServiceName: "healthy", Status: "running", HealthStatus: &healthy}, {ServiceName: "bad", Status: "running", HealthStatus: &unhealthy}, {ServiceName: "off", Status: "exited"}, {ServiceName: "no-probe", Status: "running"}}}
	for name, expected := range map[string]string{"healthy": "healthy", "bad": "unhealthy", "off": "inactive", "no-probe": "unknown", "absent": "missing"} {
		if got := serviceReadiness(detail, name); got != expected {
			t.Fatalf("%s: %s, expected %s", name, got, expected)
		}
	}
}

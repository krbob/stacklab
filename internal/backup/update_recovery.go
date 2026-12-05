package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"stacklab/internal/atomicfile"
	"stacklab/internal/limitedio"
	"stacklab/internal/store"
)

// UpdateRecoveryRequest is the policy frozen by the maintenance workflow. Data
// loss consent covers writes made after capture, including successful writes by
// the new version before it failed its readiness checks.
type UpdateRecoveryRequest struct {
	StackID             string   `json:"stack_id"`
	PlanID              string   `json:"plan_id"`
	ExpectedFingerprint string   `json:"expected_fingerprint"`
	SourceIDs           []string `json:"source_ids"`
	RestoreSourceIDs    []string `json:"restore_source_ids"`
	ExpectedServices    []string `json:"expected_services"`
	AllowDataLoss       bool     `json:"allow_data_loss"`
}

// UpdateRecovery identifies a retained local recovery set. It is independent of
// staging expiry and repository retention, and does not require the network.
type UpdateRecovery struct {
	ID               string   `json:"id"`
	RunID            string   `json:"run_id"`
	StackID          string   `json:"stack_id"`
	SourceIDs        []string `json:"source_ids"`
	ExpectedServices []string `json:"expected_services"`
	WriterServices   []string `json:"writer_services"`
	DestinationID    string   `json:"destination_id"`
	SnapshotID       string   `json:"snapshot_id"`
}

type retainedUpdateRecovery struct {
	UpdateRecovery
	Version   int                   `json:"version"`
	ParentID  string                `json:"parent_id"`
	State     string                `json:"state"`
	CreatedAt time.Time             `json:"created_at"`
	Request   UpdateRecoveryRequest `json:"request"`
	Manifest  Manifest              `json:"manifest"`
	Selection []Source              `json:"selection"`
	SHA256    map[string]string     `json:"sha256"`
}

type updateRecoveryCaptureKey struct{}

type updateRecoveryCapturer interface {
	Preview(context.Context, Plan) ([]ManifestSource, error)
	PreviewRestore(context.Context, Manifest, []RestoreMapping) (RestorePreview, error)
	ApplyUpdateRecovery(context.Context, Manifest, []RestoreMapping, string, string, string, []string) error
}

// ValidateUpdateRecoveryRequest is read-only. It deliberately refuses merge
// recovery, excluded files and single-file sources: restoring a database must
// also remove files created by the failed version, without touching siblings.
func (s *Service) ValidateUpdateRecoveryRequest(ctx context.Context, request UpdateRecoveryRequest) error {
	_, _, err := s.validateUpdateRecoveryRequest(ctx, request)
	return err
}

func (s *Service) validateUpdateRecoveryRequest(ctx context.Context, request UpdateRecoveryRequest) (Plan, []ManifestSource, error) {
	invalid := func(message string) (Plan, []ManifestSource, error) {
		return Plan{}, nil, fmt.Errorf("%w: %s", ErrInvalid, message)
	}
	if !request.AllowDataLoss {
		return invalid("automatic data recovery requires explicit consent to discard writes made after backup")
	}
	if len(request.RestoreSourceIDs) == 0 || len(request.ExpectedServices) == 0 {
		return invalid("select recovery sources and every service in their recovery group")
	}
	services := map[string]bool{}
	for _, name := range request.ExpectedServices {
		if !safeID.MatchString(name) || services[name] {
			return invalid("recovery services must be unique valid service names")
		}
		services[name] = true
	}
	s.mu.Lock()
	plan, found := s.state.Plans[request.PlanID]
	plan = clone(plan)
	var fingerprint string
	var err error
	if s.initErr != nil {
		err = s.initErr
	} else if !found {
		err = ErrNotFound
	} else {
		fingerprint, err = s.validateUpdateBackupLocked(request.StackID, plan, request.SourceIDs)
	}
	s.mu.Unlock()
	if err != nil {
		return Plan{}, nil, err
	}
	if fingerprint == "" || fingerprint != request.ExpectedFingerprint {
		return invalid("the backup plan changed; review its current sources and destinations")
	}
	if plan.Consistency != "stop" {
		return invalid("automatic data recovery requires a stop-consistent backup plan")
	}
	selected := map[string]bool{}
	for _, id := range request.RestoreSourceIDs {
		if selected[id] || !safeID.MatchString(id) {
			return invalid("recovery source IDs must be unique valid identifiers")
		}
		selected[id] = true
	}
	for _, source := range plan.Sources {
		if !selected[source.ID] {
			continue
		}
		if source.Kind != "managed_config" && source.Kind != "service_mount" {
			return invalid("automatic data recovery supports only managed configuration and service mounts")
		}
		if len(source.Excludes) != 0 {
			return invalid("automatic data recovery requires complete sources without backup exclusions")
		}
		delete(selected, source.ID)
	}
	if len(selected) != 0 {
		return invalid("recovery sources must be a subset of the approved backup plan")
	}
	capture, ok := s.capture.(updateRecoveryCapturer)
	if !ok {
		return invalid("native automatic data recovery is unavailable")
	}
	ctx = context.WithValue(ctx, updateBackupStackKey{}, request.StackID)
	preview, err := capture.Preview(ctx, plan)
	if err != nil {
		return invalid("could not verify current backup sources and their writers")
	}
	sources, err := selectUpdateRecoverySources(request, preview)
	if err != nil {
		return Plan{}, nil, err
	}
	manifest := Manifest{Version: 1, Consistency: "stop", Sources: sources}
	if _, err = capture.PreviewRestore(ctx, manifest, updateRecoveryMappings(manifest)); err != nil {
		return invalid("the backup helper cannot safely replace the selected recovery targets")
	}
	return plan, sources, nil
}

func selectUpdateRecoverySources(request UpdateRecoveryRequest, sources []ManifestSource) ([]ManifestSource, error) {
	wanted := map[string]bool{}
	for _, id := range request.RestoreSourceIDs {
		wanted[id] = true
	}
	result := []ManifestSource{}
	for _, source := range sources {
		var selected []Source
		for _, alias := range append([]Source{source.Source}, source.Aliases...) {
			if wanted[alias.ID] {
				selected = append(selected, alias)
				delete(wanted, alias.ID)
			}
		}
		if len(selected) == 0 {
			continue
		}
		if source.FileName != "" || !source.Archive || len(source.RecoveryRestrictions) != 0 || !filepath.IsAbs(source.OriginalPath) {
			return nil, fmt.Errorf("%w: automatic data recovery requires complete restorable directories", ErrInvalid)
		}
		for _, alias := range selected {
			if alias.StackID != request.StackID || len(alias.Excludes) != 0 || alias.Kind != "managed_config" && alias.Kind != "service_mount" {
				return nil, fmt.Errorf("%w: captured source differs from the approved recovery scope", ErrInvalid)
			}
		}
		if err := validateUpdateRecoveryWriters(source.Writers, request.StackID, request.ExpectedServices, false); err != nil {
			return nil, err
		}
		source.Source, source.Aliases = selected[0], selected[1:]
		result = append(result, source)
	}
	if len(wanted) != 0 {
		return nil, fmt.Errorf("%w: captured recovery sources differ from the approved selection", ErrInvalid)
	}
	for i, source := range result {
		for _, previous := range result[:i] {
			if pathsOverlapData(source.OriginalPath, previous.OriginalPath) {
				return nil, fmt.Errorf("%w: recovery source directories must not overlap", ErrInvalid)
			}
		}
	}
	return result, nil
}

func validateUpdateRecoveryWriters(writers []Writer, stackID string, services []string, stopped bool) error {
	for _, writer := range writers {
		if writer.StackID != stackID || !slices.Contains(services, writer.Service) {
			return fmt.Errorf("%w: selected recovery data has a writer outside the approved service group", ErrInvalid)
		}
		if stopped && writer.Running {
			return fmt.Errorf("%w: all writers of selected recovery data must already be stopped", ErrBusy)
		}
	}
	return nil
}

func updateRecoveryMappings(manifest Manifest) []RestoreMapping {
	mappings := make([]RestoreMapping, 0, len(manifest.Sources))
	for _, source := range manifest.Sources {
		mappings = append(mappings, RestoreMapping{SourceID: source.Source.ID, Target: source.OriginalPath, VolumeName: source.VolumeName, Mode: "replace"})
	}
	return mappings
}

// PrepareUpdateRecovery captures once through the ordinary verified backup
// lifecycle. Local archives are fsynced before ExecuteRun can expire staging.
func (s *Service) PrepareUpdateRecovery(ctx context.Context, parent store.Job, request UpdateRecoveryRequest) (UpdateRecovery, error) {
	s.updateRecoveryMu.Lock()
	defer s.updateRecoveryMu.Unlock()
	plan, _, err := s.validateUpdateRecoveryRequest(ctx, request)
	if err != nil {
		return UpdateRecovery{}, err
	}
	if !safeID.MatchString(parent.ID) {
		return UpdateRecovery{}, fmt.Errorf("%w: invalid parent maintenance job", ErrInvalid)
	}
	record := retainedUpdateRecovery{UpdateRecovery: UpdateRecovery{ID: newID("update_"), StackID: request.StackID, SourceIDs: slices.Clone(request.RestoreSourceIDs), ExpectedServices: slices.Clone(request.ExpectedServices)}, Version: 1, ParentID: parent.ID, State: "capturing", CreatedAt: s.now(), Request: clone(request), SHA256: map[string]string{}}
	for _, source := range plan.Sources {
		if slices.Contains(request.RestoreSourceIDs, source.ID) {
			record.Selection = append(record.Selection, source)
		}
	}
	directory, err := s.updateRecoveryDirectory(record.ID, true)
	if err != nil {
		return record.UpdateRecovery, err
	}
	if err = writeUpdateRecoveryRecord(directory, record); err != nil {
		return record.UpdateRecovery, err
	}
	ctx = context.WithValue(ctx, updateRecoveryCaptureKey{}, &record)
	backup, err := s.CreateUpdateBackup(ctx, parent, request.StackID, request.PlanID, request.SourceIDs, request.ExpectedFingerprint)
	record.RunID = backup.RunID
	if err != nil {
		record.State = "failed"
		return record.UpdateRecovery, errors.Join(err, writeUpdateRecoveryRecord(directory, record))
	}
	record.DestinationID, record.SnapshotID = backup.DestinationID, backup.SnapshotID
	if record.State != "captured" {
		return record.UpdateRecovery, errors.New("verified backup did not retain its local recovery archives")
	}
	if err = verifyRetainedUpdateRecovery(ctx, directory, record); err != nil {
		record.State = "failed"
		return record.UpdateRecovery, errors.Join(err, writeUpdateRecoveryRecord(directory, record))
	}
	record.State = "prepared"
	return record.UpdateRecovery, writeUpdateRecoveryRecord(directory, record)
}

func (s *Service) retainUpdateRecoveryCapture(ctx context.Context, record *retainedUpdateRecovery, stage string, manifest Manifest) error {
	sources, err := selectUpdateRecoverySources(record.Request, manifest.Sources)
	if err != nil {
		return err
	}
	directory, err := s.updateRecoveryDirectory(record.ID, false)
	if err != nil {
		return err
	}
	record.Manifest = clone(manifest)
	record.Manifest.Sources = nil
	record.RunID = manifest.RunID
	writers := map[string]bool{}
	for index, source := range sources {
		archive, pathErr := ManifestArchivePath(stage, source)
		if pathErr != nil {
			return pathErr
		}
		if err = checkCaptureSpace(directory, source.SizeBytes); err != nil {
			return err
		}
		source.SavedPath = fmt.Sprintf("source-%04d.tar", index)
		source.IndexPath = ""
		digest, size, copyErr := copyUpdateRecoveryArchive(ctx, archive, filepath.Join(directory, source.SavedPath))
		if copyErr != nil {
			return copyErr
		}
		if size != source.SizeBytes {
			return errors.New("captured recovery archive size changed")
		}
		record.SHA256[source.Source.ID] = digest
		record.Manifest.Sources = append(record.Manifest.Sources, source)
		for _, writer := range source.Writers {
			writers[writer.Service] = true
		}
	}
	for name := range writers {
		record.WriterServices = append(record.WriterServices, name)
	}
	slices.Sort(record.WriterServices)
	record.State = "captured"
	return writeUpdateRecoveryRecord(directory, *record)
}

func copyUpdateRecoveryArchive(ctx context.Context, source, target string) (string, int64, error) {
	input, err := os.Open(source)
	if err != nil {
		return "", 0, err
	}
	defer input.Close()
	if err = ValidateArchive(contextReader{ctx: ctx, reader: input}, ""); err != nil {
		return "", 0, errors.New("captured recovery archive cannot be restored automatically")
	}
	if _, err = input.Seek(0, io.SeekStart); err != nil {
		return "", 0, err
	}
	output, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", 0, err
	}
	hash := sha256.New()
	size, copyErr := io.Copy(io.MultiWriter(output, hash), contextReader{ctx: ctx, reader: input})
	err = errors.Join(copyErr, output.Sync(), output.Close())
	return hex.EncodeToString(hash.Sum(nil)), size, err
}

func verifyRetainedUpdateRecovery(ctx context.Context, directory string, record retainedUpdateRecovery) error {
	if record.Manifest.Version != 1 || record.Manifest.Consistency != "stop" || record.Manifest.RunID != record.RunID || len(record.Manifest.Sources) == 0 {
		return errors.New("retained recovery manifest is incomplete")
	}
	if _, err := selectUpdateRecoverySources(record.Request, record.Manifest.Sources); err != nil {
		return err
	}
	for _, source := range record.Manifest.Sources {
		archive, err := ManifestArchivePath(directory, source)
		if err != nil {
			return err
		}
		file, err := os.Open(archive)
		if err != nil {
			return err
		}
		hash := sha256.New()
		size, readErr := io.Copy(hash, contextReader{ctx: ctx, reader: file})
		if err = errors.Join(readErr, file.Close()); err != nil {
			return err
		}
		if size != source.SizeBytes || hex.EncodeToString(hash.Sum(nil)) != record.SHA256[source.Source.ID] {
			return errors.New("retained recovery archive failed its checksum or size verification")
		}
	}
	return nil
}

// RestoreUpdateRecovery never starts or stops a service. The maintenance owner
// must stop the approved group before calling and may start old images only
// after this returns success. Failed/uncertain writes retain both recovery sets
// and the native helper journal; subsequent automatic attempts are prohibited.
func (s *Service) RestoreUpdateRecovery(ctx context.Context, parent store.Job, recoveryID string) error {
	s.updateRecoveryMu.Lock()
	defer s.updateRecoveryMu.Unlock()
	directory, record, err := s.readUpdateRecovery(parent.ID, recoveryID)
	if err != nil {
		return err
	}
	if record.State != "prepared" {
		return fmt.Errorf("%w: recovery is not prepared; inspect retained artifacts before further writes", ErrBusy)
	}
	if err = verifyRetainedUpdateRecovery(ctx, directory, record); err != nil {
		record.State = "failed"
		return errors.Join(err, writeUpdateRecoveryRecord(directory, record))
	}
	capture, ok := s.capture.(updateRecoveryCapturer)
	if !ok {
		return errors.New("native automatic data recovery is unavailable")
	}
	// Resolve the frozen logical selection again, never a later edited plan.
	// Container IDs may change during an update; paths and writer service
	// identities must still match the approved group.
	ctx = context.WithValue(ctx, updateBackupStackKey{}, record.StackID)
	current, err := capture.Preview(ctx, Plan{Consistency: "stop", Sources: record.Selection})
	if err != nil {
		return errors.New("could not verify current recovery source paths and writers")
	}
	selected, err := selectUpdateRecoverySources(record.Request, current)
	if err != nil {
		return err
	}
	if !sameUpdateRecoveryTargets(record.Manifest.Sources, selected) {
		return errors.New("recovery source paths or volumes changed after capture")
	}
	for _, source := range selected {
		if err = validateUpdateRecoveryWriters(source.Writers, record.StackID, record.ExpectedServices, true); err != nil {
			return err
		}
	}
	record.State = "restoring"
	if err = writeUpdateRecoveryRecord(directory, record); err != nil {
		return err
	}
	for i := range record.Manifest.Sources {
		source := &record.Manifest.Sources[i]
		source.recoverySHA256 = record.SHA256[source.Source.ID]
	}
	err = capture.ApplyUpdateRecovery(ctx, record.Manifest, updateRecoveryMappings(record.Manifest), directory, record.ID, record.StackID, record.ExpectedServices)
	if err != nil {
		record.State = "failed"
		s.recordRecoveryFailure(err)
	} else {
		record.State = "restored"
	}
	return errors.Join(err, writeUpdateRecoveryRecord(directory, record))
}

func sameUpdateRecoveryTargets(before, after []ManifestSource) bool {
	if len(before) != len(after) {
		return false
	}
	for _, original := range before {
		index := slices.IndexFunc(after, func(current ManifestSource) bool { return current.Source.ID == original.Source.ID })
		if index < 0 || original.OriginalPath != after[index].OriginalPath || original.VolumeName != after[index].VolumeName {
			return false
		}
	}
	return true
}

// ReleaseUpdateRecovery is called only after the new deployment or complete
// rollback has been verified healthy. Failed/interrupted sets require operator
// inspection and cannot be removed through this automatic cleanup path.
func (s *Service) ReleaseUpdateRecovery(ctx context.Context, parent store.Job, recoveryID string) error {
	s.updateRecoveryMu.Lock()
	defer s.updateRecoveryMu.Unlock()
	directory, record, err := s.readUpdateRecovery(parent.ID, recoveryID)
	if err != nil {
		return err
	}
	if record.State != "prepared" && record.State != "restored" {
		return fmt.Errorf("%w: failed or interrupted recovery artifacts must be retained for inspection", ErrBusy)
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	root, err := os.OpenRoot(filepath.Dir(directory))
	if err != nil {
		return err
	}
	defer root.Close()
	return root.RemoveAll(filepath.Base(directory))
}

func (s *Service) updateRecoveryDirectory(id string, create bool) (string, error) {
	if !safeID.MatchString(id) || !strings.HasPrefix(id, "update_") {
		return "", fmt.Errorf("%w: invalid local recovery ID", ErrInvalid)
	}
	base := filepath.Join(s.directory, "update-recovery")
	if create {
		if err := os.MkdirAll(base, 0700); err != nil {
			return "", err
		}
		if err := syncUpdateRecoveryDirectory(s.directory); err != nil {
			return "", err
		}
	}
	canonical, err := filepath.EvalSymlinks(base)
	if err != nil || canonical != base {
		return "", errors.New("local recovery storage is unavailable or contains a symlink")
	}
	directory := filepath.Join(base, id)
	if create {
		if err = os.Mkdir(directory, 0700); err != nil {
			return "", err
		}
		if err = syncUpdateRecoveryDirectory(base); err != nil {
			return "", err
		}
	}
	info, err := os.Lstat(directory)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("local recovery directory is unavailable or unsafe")
	}
	return directory, nil
}

func syncUpdateRecoveryDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(directory.Sync(), directory.Close())
}

func writeUpdateRecoveryRecord(directory string, record retainedUpdateRecovery) error {
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return atomicfile.WriteBytesMode(filepath.Join(directory, "recovery.json"), data, ".recovery-*", 0600)
}

func (s *Service) readUpdateRecovery(parentID, id string) (string, retainedUpdateRecovery, error) {
	directory, err := s.updateRecoveryDirectory(id, false)
	if err != nil {
		return "", retainedUpdateRecovery{}, err
	}
	path := filepath.Join(directory, "recovery.json")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", retainedUpdateRecovery{}, errors.New("local recovery record is unavailable or unsafe")
	}
	data, err := limitedio.ReadFile(path, 8<<20)
	var record retainedUpdateRecovery
	if err != nil || json.Unmarshal(data, &record) != nil || record.Version != 1 || record.ID != id || record.ParentID != parentID || !record.Request.AllowDataLoss || record.StackID != record.Request.StackID || !slices.Equal(record.SourceIDs, record.Request.RestoreSourceIDs) || !slices.Equal(record.ExpectedServices, record.Request.ExpectedServices) {
		return "", retainedUpdateRecovery{}, errors.New("local recovery does not match the authorized maintenance job and scope")
	}
	return directory, record, nil
}

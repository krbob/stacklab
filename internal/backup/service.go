package backup

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"stacklab/internal/atomicfile"
	"stacklab/internal/config"
	"stacklab/internal/jobs"
	"stacklab/internal/store"
)

const settingKey = "backup.v1"

type persistedRun struct {
	Run
	PlanSnapshot Plan `json:"plan_snapshot"`
}
type state struct {
	IgnoredSources           map[string]string                  `json:"ignored_sources,omitempty"`
	MaintenanceStartFailures map[string]maintenanceStartFailure `json:"maintenance_start_failures,omitempty"`
	SnapshotClassifications  map[string]snapshotClassification  `json:"snapshot_classifications,omitempty"`
	RetentionCursors         map[string]string                  `json:"retention_cursors,omitempty"`
	CopyAttempts             map[string]copyAttempt             `json:"copy_attempts,omitempty"`
	CopyAttemptsVersion      int                                `json:"copy_attempts_version,omitempty"`
	MaintenanceAttempts      map[string]copyAttempt             `json:"maintenance_attempts,omitempty"`
	VerifiedSnapshots        map[string]time.Time               `json:"verified_snapshots,omitempty"`
	RestoreTests             map[string]time.Time               `json:"restore_tests,omitempty"`
	CopyCheckpoints          map[string]copyCheckpoint          `json:"copy_checkpoints,omitempty"`
	RestoreOrder             []string                           `json:"restore_order,omitempty"`
	Restores                 map[string]RestoreResult           `json:"restores"`
	InstanceID               string                             `json:"instance_id"`
	Version                  int                                `json:"version"`
	Destinations             map[string]Destination             `json:"destinations"`
	Plans                    map[string]Plan                    `json:"plans"`
	Runs                     map[string]persistedRun            `json:"runs"`
}

type Service struct {
	toolVersion           toolVersionCache
	mu                    sync.Mutex
	updateRecoveryMu      sync.Mutex
	cfg                   config.Config
	jobs                  *jobs.Service
	capture               Capturer
	runner                CommandRunner
	directory             string
	state                 state
	reviews               map[string]restoreChallenge
	repositoryJobs        map[string]string
	repositoryReads       map[string]int
	recoveryError         string
	policy                policyState
	operationalNotify     func(context.Context, OperationalAlert) error
	scheduleFailureNotify func(context.Context, string, time.Time, string) error
	operationalAlerts     operationalAlertState
	helperReady           bool
	helperError           string
	helperCheckedAt       time.Time
	helperChecking        bool
	restoreDeletes        map[string]bool
	activeRepositoryReads int
	initErr               error
	now                   func() time.Time
}

func NewService(cfg config.Config, jobService *jobs.Service, capture Capturer) *Service {
	dir, err := filepath.Abs(filepath.Join(cfg.DataDir, "backup"))
	s := &Service{cfg: cfg, jobs: jobService, capture: capture, runner: nativeRunner{}, directory: dir, now: func() time.Time { return time.Now().UTC() }, initErr: err, state: state{Version: 1, Destinations: map[string]Destination{}, Plans: map[string]Plan{}, Runs: map[string]persistedRun{}}}
	if err != nil {
		return s
	}
	for _, name := range []string{"", "credentials", "staging", "cache", "restores"} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(path, 0o700); err != nil {
			s.initErr = err
			return s
		}
		if err := os.Chmod(path, 0o700); err != nil {
			s.initErr = err
			return s
		}
	}
	canonicalDirectory, canonicalErr := filepath.EvalSymlinks(s.directory)
	if canonicalErr != nil {
		s.initErr = canonicalErr
		return s
	}
	s.directory = canonicalDirectory
	raw, found, err := jobService.Store().AppSetting(context.Background(), settingKey)
	if err != nil {
		s.initErr = err
		return s
	}
	if found {
		if err = json.Unmarshal([]byte(raw), &s.state); err != nil {
			s.initErr = fmt.Errorf("invalid backup state")
			return s
		}
		if s.state.Version != 1 {
			s.initErr = fmt.Errorf("unsupported backup state version")
			return s
		}
	}
	if s.state.InstanceID == "" {
		s.state.InstanceID = newID("instance_")
		if err := s.persist(context.Background()); err != nil {
			s.initErr = err
			return s
		}
	}
	if s.state.Restores == nil {
		s.state.Restores = map[string]RestoreResult{}
	}
	if s.state.Destinations == nil {
		s.state.Destinations = map[string]Destination{}
	}
	if s.state.Plans == nil {
		s.state.Plans = map[string]Plan{}
	}
	if s.state.Runs == nil {
		s.state.Runs = map[string]persistedRun{}
	}
	for id, destination := range s.state.Destinations {
		normalizeCheckEvidence(&destination)
		if destination.LastRestoreTestAt != nil && snapshotID.MatchString(destination.LastRestoreTestSnapshotID) {
			key := snapshotEvidenceKey(id, destination.LastRestoreTestSnapshotID)
			if _, exists := s.state.RestoreTests[key]; !exists {
				rememberSnapshotEvidence(&s.state.RestoreTests, key, *destination.LastRestoreTestAt)
			}
		}
		if destination.CheckSchedule.Frequency == "" {
			destination.CheckSchedule.Frequency = "manual"
		}
		if destination.PruneSchedule.Frequency == "" {
			destination.PruneSchedule.Frequency = "manual"
		}
		if destination.CheckReadData == "" {
			destination.CheckReadData = "metadata"
		}
		s.state.Destinations[id] = destination
	}
	for id, plan := range s.state.Plans {
		for index := range plan.Destinations {
			if plan.Destinations[index].Schedule.Frequency == "" {
				plan.Destinations[index].Schedule.Frequency = "manual"
			}
		}
		s.state.Plans[id] = plan
	}
	if s.state.CopyCheckpoints == nil {
		s.state.CopyCheckpoints = map[string]copyCheckpoint{}
	}
	s.initializeCopyAttemptsLocked()
	for key, at := range s.state.VerifiedSnapshots {
		parts := strings.SplitN(key, "/", 2)
		if len(parts) == 2 {
			s.rememberSnapshotClassificationLocked(parts[0], parts[1], "complete", at)
		}
	}
	s.state.VerifiedSnapshots = nil
	for _, run := range s.state.Runs {
		s.recordCheckpointsLocked(run.Run, run.PlanSnapshot)
	}
	s.initializePolicy(context.Background())
	return s
}

func (s *Service) persist(ctx context.Context) error {
	if s.initErr != nil {
		return s.initErr
	}
	s.pruneMetadataLocked()
	data, err := json.Marshal(s.state)
	if err != nil {
		return err
	}
	return s.jobs.Store().SetAppSetting(ctx, settingKey, string(data), s.now())
}
func newID(prefix string) string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return prefix + hex.EncodeToString(b)
}
func clone[T any](value T) T {
	data, _ := json.Marshal(value)
	var result T
	_ = json.Unmarshal(data, &result)
	return result
}

func (s *Service) Overview(ctx context.Context) (Overview, error) {
	resticAvailable, resticVersion := s.toolVersion.restic(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	result := Overview{Destinations: []Destination{}, Plans: []Plan{}, Runs: []Run{}, Protection: []PlanProtection{}, StagingDirectory: filepath.Join(s.directory, "staging"), RecoveryError: s.recoveryError, HelperConfigured: s.cfg.BackupHelperPath != "", HelperReady: s.helperReady, HelperError: s.helperError}
	if s.initErr != nil {
		result.RecoveryError = "Backup module is unavailable: " + s.initErr.Error() + ". Inspect the saved backup state; other Stacklab features remain available."
		return result, nil
	}
	result.ResticAvailable, result.ResticVersion = resticAvailable, resticVersion
	_, err := exec.LookPath("rclone")
	result.RcloneAvailable = err == nil
	for _, d := range s.state.Destinations {
		normalizeCheckEvidence(&d)
		result.Destinations = append(result.Destinations, d)
	}
	for _, p := range s.state.Plans {
		if len(p.Sources) > 0 {
			p.UpdateBackupFingerprint, _ = s.updateBackupFingerprintLocked(p.Sources[0].StackID, p)
		}
		result.Plans = append(result.Plans, p)
		result.Protection = append(result.Protection, s.protectionLocked(p))
	}
	for _, r := range s.state.Runs {
		result.Runs = append(result.Runs, r.Run)
	}
	sort.Slice(result.Destinations, func(i, j int) bool { return result.Destinations[i].Name < result.Destinations[j].Name })
	sort.Slice(result.Plans, func(i, j int) bool { return result.Plans[i].Name < result.Plans[j].Name })
	sort.Slice(result.Protection, func(i, j int) bool { return result.Protection[i].PlanName < result.Protection[j].PlanName })
	sort.Slice(result.Runs, func(i, j int) bool { return result.Runs[i].CreatedAt.After(result.Runs[j].CreatedAt) })
	return clone(result), nil
}

func configurationBusyError() error {
	return fmt.Errorf("%w: a backup job, repository read or background inventory is active; wait for it to finish and retry", ErrBusy)
}

func (s *Service) configurationBusyLocked() bool {
	if len(s.repositoryJobs) > 0 || s.activeRepositoryReads > 0 || len(s.restoreDeletes) > 0 {
		return true
	}
	for _, r := range s.state.Runs {
		if r.State == "running" || r.State == "queued" {
			return true
		}
	}
	return false
}
func (s *Service) SaveDestination(ctx context.Context, id string, input DestinationInput) (Destination, error) {
	normalizeDestinationInput(&input)
	if err := validateDestination(input); err != nil {
		return Destination{}, err
	}
	if input.Kind == "local" {
		canonical, err := filepath.EvalSymlinks(input.Repository)
		if os.IsNotExist(err) {
			parent, parentErr := filepath.EvalSymlinks(filepath.Dir(input.Repository))
			if parentErr != nil {
				return Destination{}, fmt.Errorf("%w: repository parent must exist", ErrInvalid)
			}
			canonical = filepath.Join(parent, filepath.Base(input.Repository))
			err = nil
		}
		if err != nil {
			return Destination{}, fmt.Errorf("%w: local repository is inaccessible", ErrInvalid)
		}
		input.Repository = canonical
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.initErr != nil {
		return Destination{}, s.initErr
	}
	if s.configurationBusyLocked() {
		return Destination{}, configurationBusyError()
	}
	for existingID, destination := range s.state.Destinations {
		if existingID != id && repositoryKey(destination) == repositoryKey(Destination{Kind: input.Kind, Repository: input.Repository}) {
			return Destination{}, fmt.Errorf("%w: this repository already has a destination", ErrInvalid)
		}
	}
	previous, exists := s.state.Destinations[id]
	if id != "" && !exists {
		return Destination{}, ErrNotFound
	}
	if id == "" {
		id = newID("dst_")
	}
	if exists && (previous.Kind != input.Kind || previous.Repository != input.Repository) {
		return Destination{}, fmt.Errorf("%w: repository kind and location are immutable; create a new destination", ErrInvalid)
	}
	if input.Secrets == nil && !exists {
		return Destination{}, fmt.Errorf("%w: credentials and repository password are required", ErrInvalid)
	}
	d := previous
	normalizeCheckEvidence(&d)
	d.ID, d.Name, d.Kind, d.Repository = id, strings.TrimSpace(input.Name), input.Kind, input.Repository
	d.ExpectedFilesystem, d.Region, d.CredentialsConfigured = input.ExpectedFilesystem, input.Region, true
	d.CheckSchedule, d.CheckReadData, d.PruneSchedule = input.CheckSchedule, input.CheckReadData, input.PruneSchedule
	if !exists || input.Secrets != nil {
		d.Status = "untested"
		d.Error = ""
	}
	if previous.CheckSchedule != d.CheckSchedule {
		d.LastCheckScheduledAt = nil
		if due, ok := latestDue(d.CheckSchedule, s.now()); ok {
			d.LastCheckScheduledAt = &due
		}
	}
	if previous.PruneSchedule != d.PruneSchedule {
		d.LastPruneScheduledAt = nil
		if due, ok := latestDue(d.PruneSchedule, s.now()); ok {
			d.LastPruneScheduledAt = &due
		}
	}
	if input.Kind == "local" && overlaps(filepath.Clean(input.Repository), s.directory) {
		return Destination{}, fmt.Errorf("%w: repositories cannot overlap private backup state", ErrInvalid)
	}
	if input.Secrets != nil {
		secret := *input.Secrets
		if exists && secret.Password == "" {
			old, err := s.readSecrets(id)
			if err != nil {
				return Destination{}, err
			}
			secret.Password = old.Password
		}
		if d.Kind == "s3" && (secret.AccessKeyID == "" || secret.SecretAccessKey == "") {
			return Destination{}, fmt.Errorf("%w: S3 access key and secret are required", ErrInvalid)
		}
		if d.Kind == "sftp" && (secret.SSHPrivateKey == "" || secret.SSHKnownHosts == "") {
			return Destination{}, fmt.Errorf("%w: SSH private key and pinned known_hosts are required", ErrInvalid)
		}
		if d.Kind == "rclone" && secret.RcloneConfig == "" {
			return Destination{}, fmt.Errorf("%w: authorized rclone configuration is required", ErrInvalid)
		}
		if err := s.writeSecrets(id, secret); err != nil {
			return Destination{}, err
		}
	}
	s.state.Destinations[id] = d
	if err := s.persist(ctx); err != nil {
		if exists {
			s.state.Destinations[id] = previous
		} else {
			delete(s.state.Destinations, id)
		}
		return Destination{}, err
	}
	return d, nil
}
func overlaps(a, b string) bool {
	a = filepath.Clean(a)
	b = filepath.Clean(b)
	return a == b || strings.HasPrefix(a, b+string(filepath.Separator)) || strings.HasPrefix(b, a+string(filepath.Separator))
}
func (s *Service) DeleteDestination(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.configurationBusyLocked() {
		return configurationBusyError()
	}
	d, ok := s.state.Destinations[id]
	if !ok {
		return ErrNotFound
	}
	for _, p := range s.state.Plans {
		for _, a := range p.Destinations {
			if a.DestinationID == id {
				return fmt.Errorf("%w: destination is assigned to a plan", ErrInvalid)
			}
		}
	}
	delete(s.state.Destinations, id)
	removedAttempts := map[string]copyAttempt{}
	for key, attempt := range s.state.CopyAttempts {
		if strings.HasSuffix(key, "/"+id) {
			removedAttempts[key] = attempt
			delete(s.state.CopyAttempts, key)
		}
	}
	removedMaintenance := map[string]copyAttempt{}
	for key, attempt := range s.state.MaintenanceAttempts {
		if strings.HasSuffix(key, "/"+id) {
			removedMaintenance[key] = attempt
			delete(s.state.MaintenanceAttempts, key)
		}
	}
	removedCheckpoints := map[string]copyCheckpoint{}
	for key, checkpoint := range s.state.CopyCheckpoints {
		if strings.HasSuffix(key, "/"+id) {
			removedCheckpoints[key] = checkpoint
			delete(s.state.CopyCheckpoints, key)
		}
	}
	if err := s.persist(ctx); err != nil {
		s.state.Destinations[id] = d
		for key, attempt := range removedAttempts {
			s.state.CopyAttempts[key] = attempt
		}
		for key, attempt := range removedMaintenance {
			s.state.MaintenanceAttempts[key] = attempt
		}
		for key, checkpoint := range removedCheckpoints {
			s.state.CopyCheckpoints[key] = checkpoint
		}
		return err
	}
	return os.RemoveAll(s.secretDirectory(id))
}

func normalizePlan(p *Plan) error {
	p.Name = strings.TrimSpace(p.Name)
	if p.Name == "" || len(p.Name) > 200 {
		return fmt.Errorf("%w: plan name is required (max 200 characters)", ErrInvalid)
	}
	if p.Consistency != "files" && p.Consistency != "stop" {
		return fmt.Errorf("%w: consistency must be files or stop", ErrInvalid)
	}
	if len(p.Sources) == 0 || len(p.Sources) > 1000 {
		return fmt.Errorf("%w: select 1 to 1000 sources", ErrInvalid)
	}
	sourceIDs := map[string]bool{}
	for index := range p.Sources {
		source := &p.Sources[index]
		if source.ID == "" {
			source.ID = sourceID(source.Kind, source.StackID, source.Service, source.Mount+source.Path)
		}
		if !safeID.MatchString(source.ID) || sourceIDs[source.ID] {
			return fmt.Errorf("%w: source IDs must be unique safe identifiers", ErrInvalid)
		}
		sourceIDs[source.ID] = true
	}
	if len(p.Destinations) == 0 || len(p.Destinations) > 30 {
		return fmt.Errorf("%w: select 1 to 30 destinations", ErrInvalid)
	}
	if p.StagingMaxBytes == 0 {
		p.StagingMaxBytes = 10 << 30
	}
	if p.StagingMaxBytes < 1<<20 || p.StagingMaxBytes > 1<<50 {
		return fmt.Errorf("%w: staging_max_bytes outside supported range", ErrInvalid)
	}
	if p.StagingTTLHours == 0 {
		p.StagingTTLHours = 24
	}
	if p.StagingTTLHours < 1 || p.StagingTTLHours > 168 {
		return fmt.Errorf("%w: staging_ttl_hours must be 1 to 168", ErrInvalid)
	}
	if p.StopTimeoutSeconds == 0 {
		p.StopTimeoutSeconds = 300
	}
	if p.StopTimeoutSeconds < 10 || p.StopTimeoutSeconds > 3600 {
		return fmt.Errorf("%w: stop_timeout_seconds must be 10 to 3600", ErrInvalid)
	}
	seen := map[string]bool{}
	for i := range p.Destinations {
		a := &p.Destinations[i]
		if seen[a.DestinationID] {
			return fmt.Errorf("%w: duplicate destination", ErrInvalid)
		}
		seen[a.DestinationID] = true
		if a.Schedule.Frequency == "" {
			a.Schedule.Frequency = "manual"
		}
		if err := validateSchedule(a.Schedule); err != nil {
			return err
		}
		for _, v := range []int{a.Retention.Daily, a.Retention.Weekly, a.Retention.Monthly} {
			if v < 0 || v > 10000 {
				return fmt.Errorf("%w: invalid retention count", ErrInvalid)
			}
		}
	}
	return nil
}
func (s *Service) SavePlan(ctx context.Context, id string, p Plan) (Plan, error) {
	p.UpdateBackupFingerprint = ""
	if err := normalizePlan(&p); err != nil {
		return Plan{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.initErr != nil {
		return Plan{}, s.initErr
	}
	if s.configurationBusyLocked() {
		return Plan{}, configurationBusyError()
	}
	previous, exists := s.state.Plans[id]
	if id != "" && !exists {
		return Plan{}, ErrNotFound
	}
	if id == "" {
		id = newID("plan_")
	}
	p.ID = id
	for i := range p.Destinations {
		a := &p.Destinations[i]
		if _, ok := s.state.Destinations[a.DestinationID]; !ok {
			return Plan{}, fmt.Errorf("%w: unknown destination", ErrInvalid)
		}
		a.LastScheduledAt = nil
		a.ScheduleActivatedAt = s.timePointer()
		preserveOccurrence := false
		for _, old := range previous.Destinations {
			if old.DestinationID == a.DestinationID && old.Schedule == a.Schedule {
				a.LastScheduledAt = old.LastScheduledAt
				a.ScheduleActivatedAt = old.ScheduleActivatedAt
				preserveOccurrence = true
			}
		}
		if !preserveOccurrence {
			if due, ok := latestDue(a.Schedule, s.now()); ok {
				a.LastScheduledAt = &due
			}
		}
	}
	if previewer, ok := s.capture.(interface {
		Preview(context.Context, Plan) ([]ManifestSource, error)
	}); ok {
		sources, err := previewer.Preview(ctx, p)
		if err != nil {
			return Plan{}, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		if err := s.validateSourceRepositories(sources); err != nil {
			return Plan{}, err
		}
	}
	s.state.Plans[id] = clone(p)
	if err := s.persist(ctx); err != nil {
		if exists {
			s.state.Plans[id] = previous
		} else {
			delete(s.state.Plans, id)
		}
		return Plan{}, err
	}
	return p, nil
}
func (s *Service) validateSourceRepositories(sources []ManifestSource) error {
	for _, source := range sources {
		for _, d := range s.state.Destinations {
			if d.Kind == "local" && source.OriginalPath != "" && overlaps(source.OriginalPath, d.Repository) {
				return fmt.Errorf("%w: source overlaps local backup repository", ErrInvalid)
			}
		}
	}
	return nil
}
func (s *Service) DeletePlan(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.configurationBusyLocked() {
		return configurationBusyError()
	}
	p, ok := s.state.Plans[id]
	if !ok {
		return ErrNotFound
	}
	delete(s.state.Plans, id)
	removedAttempts := map[string]copyAttempt{}
	for key, attempt := range s.state.CopyAttempts {
		if strings.HasPrefix(key, id+"/") {
			removedAttempts[key] = attempt
			delete(s.state.CopyAttempts, key)
		}
	}
	removedMaintenance := map[string]copyAttempt{}
	for key, attempt := range s.state.MaintenanceAttempts {
		if strings.HasPrefix(key, id+"/") {
			removedMaintenance[key] = attempt
			delete(s.state.MaintenanceAttempts, key)
		}
	}
	removedCheckpoints := map[string]copyCheckpoint{}
	for key, checkpoint := range s.state.CopyCheckpoints {
		if strings.HasPrefix(key, id+"/") {
			removedCheckpoints[key] = checkpoint
			delete(s.state.CopyCheckpoints, key)
		}
	}
	if err := s.persist(ctx); err != nil {
		s.state.Plans[id] = p
		for key, attempt := range removedAttempts {
			s.state.CopyAttempts[key] = attempt
		}
		for key, attempt := range removedMaintenance {
			s.state.MaintenanceAttempts[key] = attempt
		}
		for key, checkpoint := range removedCheckpoints {
			s.state.CopyCheckpoints[key] = checkpoint
		}
		return err
	}
	return nil
}

func (s *Service) StartRun(ctx context.Context, planID string, request RunRequest, requestedBy string) (store.Job, Run, error) {
	return s.startRun(ctx, planID, request, requestedBy, nil)
}

func (s *Service) startRun(ctx context.Context, planID string, request RunRequest, requestedBy string, update *updateBackupRequest) (store.Job, Run, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.initErr != nil {
		return store.Job{}, Run{}, fmt.Errorf("%w: %s", ErrBusy, s.initErr)
	}

	p, ok := s.state.Plans[planID]
	if !ok {
		return store.Job{}, Run{}, ErrNotFound
	}
	selected := map[string]bool{}
	for _, id := range request.DestinationIDs {
		selected[id] = true
	}
	copies := []CopyResult{}
	for _, a := range p.Destinations {
		if a.Enabled && (len(request.DestinationIDs) == 0 || selected[a.DestinationID]) {
			copies = append(copies, CopyResult{DestinationID: a.DestinationID, State: "pending", Verification: "pending", Retention: "pending"})
			delete(selected, a.DestinationID)
		}
	}
	if len(selected) > 0 || len(copies) == 0 {
		return store.Job{}, Run{}, fmt.Errorf("%w: select enabled destinations assigned to this plan", ErrInvalid)
	}
	if err := s.schedulingPauseErrorLocked(); err != nil {
		return store.Job{}, Run{}, err
	}
	resources, err := s.repositoryResourcesLocked(copies)
	if err != nil {
		return store.Job{}, Run{}, err
	}
	var job store.Job
	if update == nil {
		resources = append(resources, jobs.GlobalResource())
		job, err = s.jobs.StartWithResources(ctx, "", "backup_run", requestedBy, resources...)
	} else {
		fingerprint, checkErr := s.validateUpdateBackupLocked(update.stackID, p, update.sourceIDs)
		if checkErr != nil {
			return store.Job{}, Run{}, checkErr
		}
		if fingerprint != update.fingerprint {
			return store.Job{}, Run{}, fmt.Errorf("%w: pre-update backup plan changed; review its capture scope and destinations", ErrInvalid)
		}
		if s.policy.Paused {
			return store.Job{}, Run{}, fmt.Errorf("%w: automatic backup is paused", ErrBusy)
		}
		for _, c := range copies {
			if blocked := retentionBlockedError(s.state.Destinations[c.DestinationID]); blocked != nil {
				return store.Job{}, Run{}, blocked
			}
		}
		job, err = s.jobs.StartBackupForUpdate(ctx, update.parentID, update.stackID, resources...)
	}
	if err != nil {
		return store.Job{}, Run{}, err
	}
	s.reserveRepositoriesLocked(job.ID, copies)
	now := s.now()
	run := Run{ID: newID("run_"), JobID: job.ID, PlanID: p.ID, PlanName: p.Name, State: "running", CaptureState: "pending", Phase: "capture", CreatedAt: now, ExpiresAt: now.Add(time.Duration(p.StagingTTLHours) * time.Hour), Copies: copies, Plan: clone(p)}
	s.state.Runs[run.ID] = persistedRun{Run: run, PlanSnapshot: clone(p)}
	if err := s.persist(ctx); err != nil {
		delete(s.state.Runs, run.ID)
		for key, holder := range s.repositoryJobs {
			if holder == job.ID {
				delete(s.repositoryJobs, key)
			}
		}
		_, _ = s.jobs.FinishFailed(context.Background(), job, "backup_state_failed", "Could not persist backup run.")
		return store.Job{}, Run{}, err
	}
	return job, clone(run), nil
}

func (s *Service) StartRetry(ctx context.Context, runID string, request RunRequest, requestedBy string) (store.Job, Run, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.initErr != nil {
		return store.Job{}, Run{}, s.initErr
	}

	stored, ok := s.state.Runs[runID]
	if !ok {
		return store.Job{}, Run{}, ErrNotFound
	}
	run := clone(stored.Run)
	if run.State == "running" {
		return store.Job{}, Run{}, ErrBusy
	}
	if run.CaptureState != "succeeded" || run.CapturedAt == nil {
		return store.Job{}, Run{}, ErrExpired
	}
	selected := map[string]bool{}
	for _, id := range request.DestinationIDs {
		selected[id] = true
	}
	pending := 0
	transfers := 0
	for i := range run.Copies {
		copy := &run.Copies[i]
		if (copy.State != "succeeded" || copy.Retention == "failed") && (len(request.DestinationIDs) == 0 || selected[copy.DestinationID]) {
			if verifiedCopy(*copy) {
				if _, _, err := s.currentRetentionLocked(run.PlanID, copy.DestinationID); err != nil {
					return store.Job{}, Run{}, err
				}
				copy.Retention = "pending"
				if copy.RetentionError == "" {
					copy.RetentionError = "Retention requires attention."
				}
				copy.RetentionStartedAt, copy.RetentionCompletedAt = nil, nil
			} else {
				copy.State = "pending"
				copy.Error = ""
				transfers++
			}
			delete(selected, copy.DestinationID)
			pending++
		}
	}
	if pending == 0 || len(selected) > 0 {
		return store.Job{}, Run{}, fmt.Errorf("%w: no failed destination selected", ErrInvalid)
	}
	// Retention works on repository snapshots. Only a transfer needs the
	// original capture, which may already have been cleaned up or expired.
	if transfers > 0 {
		if run.Manifest == nil || !s.now().Before(run.ExpiresAt) {
			return store.Job{}, Run{}, ErrExpired
		}
		if _, err := os.Stat(filepath.Join(s.directory, "staging", runID, "manifest.json")); err != nil {
			return store.Job{}, Run{}, ErrExpired
		}
	}
	resources, err := s.repositoryResourcesLocked(run.Copies)
	if err != nil {
		return store.Job{}, Run{}, err
	}
	job, err := s.jobs.StartWithResources(ctx, "", "backup_retry", requestedBy, resources...)
	if err != nil {
		return store.Job{}, Run{}, err
	}
	s.reserveRepositoriesLocked(job.ID, run.Copies)
	run.JobID = job.ID
	run.State = "running"
	run.Phase = "upload"
	if transfers == 0 {
		run.Phase = "retention"
	}
	run.CompletedAt = nil
	run.Error = ""
	s.state.Runs[runID] = persistedRun{Run: run, PlanSnapshot: stored.PlanSnapshot}
	if err := s.persist(ctx); err != nil {
		s.state.Runs[runID] = stored
		for key, holder := range s.repositoryJobs {
			if holder == job.ID {
				delete(s.repositoryJobs, key)
			}
		}
		_, _ = s.jobs.FinishFailed(context.Background(), job, "backup_state_failed", "Could not persist retry.")
		return store.Job{}, Run{}, err
	}
	return job, clone(run), nil
}

func (s *Service) saveRun(run Run, p Plan) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state.Runs[run.ID] = persistedRun{Run: clone(run), PlanSnapshot: clone(p)}
	s.recordCheckpointsLocked(run, p)
	return s.persist(context.Background())
}
func (s *Service) event(ctx context.Context, job store.Job, message string) {
	_ = s.jobs.PublishEvent(ctx, job, "job_progress", message, "", nil)
}
func (s *Service) withRepositoryWarnings(ctx context.Context, job store.Job) context.Context {
	return context.WithValue(ctx, repositoryWarningKey{}, repositoryWarning(func(message string) {
		s.event(ctx, job, message)
	}))
}
func (s *Service) finish(ctx context.Context, job store.Job, err error) {
	finishCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err == nil {
		_, _ = s.jobs.FinishSucceeded(finishCtx, job)
	} else if errors.Is(err, context.Canceled) {
		_, _ = s.jobs.FinishCancelled(finishCtx, job, "backup_cancelled", "Backup operation cancelled.")
	} else if errors.Is(err, context.DeadlineExceeded) {
		_, _ = s.jobs.FinishTimedOut(finishCtx, job, "backup_timeout", "Backup operation timed out.")
	} else {
		_, _ = s.jobs.FinishFailed(finishCtx, job, "backup_failed", err.Error())
	}
}
func (s *Service) ExecuteRun(ctx context.Context, job store.Job, runID string) {
	defer s.releaseRepositories(job.ID)
	ctx, cancel := context.WithTimeout(ctx, 24*time.Hour)
	defer cancel()
	ctx = s.withRepositoryWarnings(ctx, job)
	unregister := s.jobs.RegisterCancel(job.ID, cancel)
	defer unregister()
	s.mu.Lock()
	stored, ok := s.state.Runs[runID]
	s.mu.Unlock()
	if !ok {
		s.finish(ctx, job, ErrNotFound)
		return
	}
	run := clone(stored.Run)
	p := clone(stored.PlanSnapshot)
	stage := filepath.Join(s.directory, "staging", run.ID)
	var operationErr error
	startedAt := time.Now()
	defer func() {
		run.Phase = "finished"
		run.CompletedAt = s.timePointer()
		run.DurationSeconds += time.Since(startedAt).Seconds()
		if operationErr != nil {
			run.State = "failed"
			run.Error = operationErr.Error()
			for i := range run.Copies {
				copy := &run.Copies[i]
				if verifiedCopy(*copy) && (copy.Retention == "pending" || copy.Retention == "running") {
					copy.Retention, copy.RetentionError = "failed", operationErr.Error()
					copy.RetentionCompletedAt = s.timePointer()
				}
			}
		} else {
			run.State = "succeeded"
		}
		if err := s.saveRun(run, p); err != nil {
			operationErr = fmt.Errorf("backup state persistence failed")
		}
		if !runNeedsStaging(run) || run.CaptureState != "succeeded" {
			_ = os.RemoveAll(stage)
		}
		s.finish(ctx, job, operationErr)
	}()
	if run.CaptureState != "succeeded" {
		s.event(ctx, job, "Preparing one recovery set for all selected destinations.")
		run.CaptureState = "running"
		if err := s.saveRun(run, p); err != nil {
			operationErr = err
			return
		}
		if s.capture == nil {
			operationErr = fmt.Errorf("capture service unavailable")
			run.CaptureState = "failed"
			return
		}
		if previewer, ok := s.capture.(interface {
			Preview(context.Context, Plan) ([]ManifestSource, error)
		}); ok {
			sources, err := previewer.Preview(ctx, p)
			if err != nil {
				operationErr = err
				run.CaptureState = "failed"
				return
			}
			s.mu.Lock()
			err = s.validateSourceRepositories(sources)
			s.mu.Unlock()
			if err != nil {
				operationErr = err
				run.CaptureState = "failed"
				return
			}
		}
		captureStarted := time.Now()
		manifest, err := s.capture.Prepare(ctx, p, run.ID, stage)
		if err != nil {
			s.recordRecoveryFailure(err)
		} else if _, gated := ctx.Value(updateBackupStackKey{}).(string); gated {
			err = validateUpdateCapture(p, manifest)
		}
		run.CaptureDurationSeconds = time.Since(captureStarted).Seconds()
		if err != nil {
			run.CaptureState = "failed"
			operationErr = err
			return
		}
		// Surface single-device copies without treating them as independent
		// protection from host/disk loss.
		s.mu.Lock()
		for _, copy := range run.Copies {
			d := s.state.Destinations[copy.DestinationID]
			if d.Kind != "local" {
				continue
			}
			repoPath := d.Repository
			if _, statErr := os.Stat(repoPath); os.IsNotExist(statErr) {
				repoPath = filepath.Dir(repoPath)
			}
			repoDevice, repoErr := FilesystemIdentity(repoPath)
			if repoErr != nil {
				continue
			}
			for _, source := range manifest.Sources {
				sourceDevice, sourceErr := FilesystemIdentity(source.OriginalPath)
				if sourceErr == nil && sourceDevice == repoDevice {
					manifest.Warnings = append(manifest.Warnings, "Local destination "+d.Name+" shares a filesystem with selected data; retain an independent off-host copy.")
					break
				}
			}
		}
		s.mu.Unlock()
		manifest.Version = 1
		manifest.RunID = run.ID
		manifest.PlanID = p.ID
		if manifest.CapturedAt.IsZero() {
			manifest.CapturedAt = s.now()
		}
		data, err := json.MarshalIndent(manifest, "", "  ")
		if err == nil {
			err = atomicfile.WriteBytesMode(filepath.Join(stage, "manifest.json"), data, ".manifest-*", 0o600)
		}
		if err != nil {
			operationErr = err
			run.CaptureState = "failed"
			return
		}
		if retained, ok := ctx.Value(updateRecoveryCaptureKey{}).(*retainedUpdateRecovery); ok {
			if err = s.retainUpdateRecoveryCapture(ctx, retained, stage, manifest); err != nil {
				operationErr = err
				run.CaptureState = "failed"
				return
			}
		}
		run.Manifest = &manifest
		run.CapturedAt = &manifest.CapturedAt
		run.CaptureState = "succeeded"
		if err = s.saveRun(run, p); err != nil {
			operationErr = err
			return
		}
	}
	resources := []jobs.Resource{}
	s.mu.Lock()
	for _, copy := range run.Copies {
		if copyWorkPending(copy) {
			resources = append(resources, jobs.BackupRepositoryResource(repositoryKey(s.state.Destinations[copy.DestinationID])))
		}
	}
	s.mu.Unlock()
	if err := s.jobs.ReplaceResources(job.ID, resources...); err != nil {
		operationErr = err
		return
	}
	// A slow destination must not delay an independent copy. Bounds keep local
	// disk/network pressure predictable while each repository remains serialized.
	var transfers sync.WaitGroup
	var runMu sync.Mutex
	slots := make(chan struct{}, 2)
	immutableRun := clone(run)
	for i, copy := range immutableRun.Copies {
		if !copyWorkPending(copy) {
			continue
		}
		transfers.Add(1)
		go func(index int, initial CopyResult) {
			defer transfers.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			result := s.executeCopy(ctx, job, immutableRun, p, stage, initial, func(copy CopyResult, phase string) error {
				runMu.Lock()
				defer runMu.Unlock()
				run.Copies[index] = copy
				if phase == "progress" {
					s.mu.Lock()
					s.state.Runs[run.ID] = persistedRun{Run: clone(run), PlanSnapshot: clone(p)}
					s.mu.Unlock()
					return nil
				}
				run.Phase = phase
				return s.saveRun(run, p)
			})
			runMu.Lock()
			run.Copies[index] = result
			if releaseErr := s.releaseCompletedRepository(job.ID, initial.DestinationID); releaseErr != nil {
				message := "Could not release completed repository reservation: " + releaseErr.Error()
				if verifiedCopy(result) {
					run.Copies[index].Retention, run.Copies[index].RetentionError = "failed", message
				} else {
					run.Copies[index].State, run.Copies[index].Error = "failed", message
				}
			}
			runMu.Unlock()
		}(i, copy)
	}
	transfers.Wait()
	if ctx.Err() != nil {
		operationErr = ctx.Err()
	}
	for _, copy := range run.Copies {
		if copy.State != "succeeded" && operationErr == nil {
			operationErr = fmt.Errorf("one or more configured copies failed to upload or verify; inspect each copy result")
		}
	}
	if operationErr == nil {
		for _, copy := range run.Copies {
			if copy.Retention == "failed" {
				operationErr = fmt.Errorf("configured copies are verified; retention requires attention")
				break
			}
		}
	}
}

// Reconcile preserves successful copies and marks interrupted work for an
// explicit retry. Capture recovery must run before accepting mutations.
func (s *Service) Reconcile(ctx context.Context) error {
	// Operational monitoring probes the helper immediately after startup.
	// Writer recovery owns this entire context and must not wait for sudo probes.
	var recoveryErr error
	if s.capture != nil {
		recoveryErr = s.capture.Recover(ctx)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recoveryError = ""
	if recoveryErr != nil {
		s.recoveryError = recoveryErr.Error()
	}
	if s.initErr != nil {
		return s.initErr
	}
	for id, stored := range s.state.Runs {
		if stored.State != "running" && stored.State != "queued" {
			continue
		}
		stored.State = "failed"
		stored.Phase = "finished"
		stored.CompletedAt = s.timePointer()
		stored.Error = "Operation interrupted by service restart."
		if stored.CaptureState != "succeeded" {
			stored.CaptureState = "failed"
		}
		for i := range stored.Copies {
			copy := &stored.Copies[i]
			if verifiedCopy(*copy) && (copy.Retention == "pending" || copy.Retention == "running") {
				copy.Retention, copy.RetentionError = "failed", "Retention interrupted by service restart."
				copy.RetentionCompletedAt = s.timePointer()
			}
			if copy.State == "running" || copy.State == "pending" {
				copy.State = "failed"
				copy.Error = "Operation interrupted by service restart."
			}
		}
		s.state.Runs[id] = stored
	}
	if err := s.persist(ctx); err != nil {
		return err
	}
	return recoveryErr
}

// pruneMetadataLocked bounds operational summaries without deleting repository
// snapshots or dropping active runs or runs within their staging retry window.
// Expired maintenance-only retries share the 200-summary budget. The durable
// repository manifest remains the source of truth after a summary expires.
func (s *Service) pruneMetadataLocked() {
	expired := []persistedRun{}
	for _, run := range s.state.Runs {
		if run.State != "running" && run.State != "queued" && !s.now().Before(run.ExpiresAt) {
			expired = append(expired, run)
		}
	}
	sort.Slice(expired, func(i, j int) bool { return expired[i].CreatedAt.After(expired[j].CreatedAt) })
	for index := 200; index < len(expired); index++ {
		run := expired[index]
		if safeID.MatchString(run.ID) {
			if err := os.RemoveAll(filepath.Join(s.directory, "staging", run.ID)); err != nil {
				continue
			}
		}
		delete(s.state.Runs, run.ID)
	}

}

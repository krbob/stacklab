package jobs

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"stacklab/internal/requestid"
	"stacklab/internal/store"
)

var ErrNotFound = errors.New("job not found")
var ErrNotCancellable = errors.New("job is not cancellable")
var ErrTransitionConflict = errors.New("job state transition conflict")

const selfUpdateReconcileGracePeriod = 2 * time.Hour

type Service struct {
	store                 *store.Store
	mu                    sync.Mutex
	lockedByResource      map[Resource]string
	resourcesByJob        map[string][]Resource
	hostMaintenancePath   string
	hostMaintenanceLeases map[string]*os.File
	drainingJobID         string
	drainingResource      Resource
	cancelByJob           map[string]context.CancelFunc
	subsByJob             map[string]map[chan store.JobEvent]struct{}
	activitySubs          map[chan struct{}]struct{}
	onTerminal            func(store.Job)
	metricsObserver       MetricsObserver
	eventLocks            [64]sync.Mutex
}

// MetricsObserver receives successful lifecycle transitions only. The
// interface keeps metrics optional and avoids coupling the jobs package to a
// concrete exporter.
type MetricsObserver interface {
	JobStarted(time.Time)
	JobFinished(startedAt, finishedAt time.Time, state string)
}

func NewService(jobStore *store.Store) *Service {
	return &Service{
		store:                 jobStore,
		lockedByResource:      map[Resource]string{},
		resourcesByJob:        map[string][]Resource{},
		hostMaintenanceLeases: map[string]*os.File{},
		cancelByJob:           map[string]context.CancelFunc{},
		subsByJob:             map[string]map[chan store.JobEvent]struct{}{},
		activitySubs:          map[chan struct{}]struct{}{},
	}
}

// SubscribeActivity returns a coalesced signal that fires whenever any job
// publishes an event (state transitions included — every transition emits
// one). Subscribers re-read ListActive on signal; the channel never carries
// payloads, so slow consumers cannot lose state (Slice D).
func (s *Service) SubscribeActivity() (<-chan struct{}, func()) {
	signal := make(chan struct{}, 1)
	s.mu.Lock()
	s.activitySubs[signal] = struct{}{}
	s.mu.Unlock()

	unsubscribe := func() {
		s.mu.Lock()
		delete(s.activitySubs, signal)
		s.mu.Unlock()
	}
	return signal, unsubscribe
}

func (s *Service) notifyActivity() {
	s.mu.Lock()
	channels := make([]chan struct{}, 0, len(s.activitySubs))
	for channel := range s.activitySubs {
		channels = append(channels, channel)
	}
	s.mu.Unlock()

	for _, channel := range channels {
		select {
		case channel <- struct{}{}:
		default:
		}
	}
}

// Store exposes the backing store for sibling services wired inside the
// handler (keeps constructor signatures stable).
func (s *Service) Store() *store.Store {
	return s.store
}

func (s *Service) SetTerminalHook(hook func(store.Job)) {
	s.onTerminal = hook
}

func (s *Service) SetMetricsObserver(observer MetricsObserver) {
	s.mu.Lock()
	s.metricsObserver = observer
	s.mu.Unlock()
}

func (s *Service) RegisterCancel(jobID string, cancel context.CancelFunc) func() {
	if jobID == "" || cancel == nil {
		return func() {}
	}
	s.mu.Lock()
	s.cancelByJob[jobID] = cancel
	s.mu.Unlock()

	return func() {
		s.mu.Lock()
		delete(s.cancelByJob, jobID)
		s.mu.Unlock()
	}
}

func (s *Service) Start(ctx context.Context, stackID, action, requestedBy string) (store.Job, error) {
	return s.StartWithResources(ctx, stackID, action, requestedBy)
}

func (s *Service) StartWithResources(ctx context.Context, stackID, action, requestedBy string, requestedResources ...Resource) (store.Job, error) {
	return s.start(ctx, stackID, action, requestedBy, requestedResources, false, nil, nil)
}

func (s *Service) StartWithWorkflow(ctx context.Context, stackID, action, requestedBy string, workflow []store.JobWorkflowStep) (store.Job, error) {
	return s.start(ctx, stackID, action, requestedBy, nil, false, workflow, nil)
}

func (s *Service) StartWithResourcesAndWorkflow(ctx context.Context, stackID, action, requestedBy string, workflow []store.JobWorkflowStep, requestedResources ...Resource) (store.Job, error) {
	return s.start(ctx, stackID, action, requestedBy, requestedResources, false, workflow, nil)
}

// StartDraining atomically starts an unscoped job and installs an exclusive
// barrier across every typed resource. It fails while any mutating job owns a
// resource; once installed, all new jobs fail until the drain job reaches a
// terminal state or the process restarts.
func (s *Service) StartDraining(ctx context.Context, action, requestedBy string, barrier Resource) (store.Job, error) {
	return s.start(ctx, "", action, requestedBy, []Resource{barrier}, true, nil, nil)
}

func (s *Service) StartDrainingWithWorkflow(ctx context.Context, action, requestedBy string, barrier Resource, workflow []store.JobWorkflowStep) (store.Job, error) {
	return s.start(ctx, "", action, requestedBy, []Resource{barrier}, true, workflow, nil)
}

type updateBackupParent struct {
	id    string
	stack Resource
}

// StartBackupForUpdate admits a native capture performed synchronously by an
// update that already holds its target stack or the global host lease. Parent leases stay in place
// for the entire update, including while the backup transfers to a repository.
func (s *Service) StartBackupForUpdate(ctx context.Context, parentID, stackID string, repositories ...Resource) (store.Job, error) {
	parent, err := s.store.JobByID(ctx, parentID)
	if err != nil {
		return store.Job{}, err
	}
	if parent.Action != "update_stacks" || parent.State != "running" || stackID == "" || len(repositories) == 0 {
		return store.Job{}, fmt.Errorf("%w: pre-update backup requires a running update, a stack and a repository", ErrInvalidResource)
	}
	for _, repository := range repositories {
		if repository.Kind() != ResourceKindBackupRepository {
			return store.Job{}, fmt.Errorf("%w: expected a backup repository", ErrInvalidResource)
		}
	}
	resources := append([]Resource{GlobalResource()}, repositories...)
	return s.start(ctx, "", "backup_run", parent.RequestedBy, resources, false, nil, &updateBackupParent{parent.ID, StackResource(stackID)})
}

func (s *Service) start(ctx context.Context, stackID, action, requestedBy string, requestedResources []Resource, draining bool, workflow []store.JobWorkflowStep, parent *updateBackupParent) (store.Job, error) {
	now := time.Now().UTC()
	job := store.Job{
		ID:          "job_" + randomToken(18),
		StackID:     stackID,
		Action:      action,
		State:       "running",
		RequestedBy: requestedBy,
		RequestID:   requestid.FromContext(ctx),
		RequestedAt: now,
		StartedAt:   &now,
	}
	if len(workflow) > 0 {
		job.Workflow = &store.JobWorkflow{Steps: append([]store.JobWorkflowStep(nil), workflow...)}
	}
	initialEvent := store.JobEvent{
		JobID:     job.ID,
		Sequence:  1,
		Event:     "job_started",
		State:     job.State,
		Message:   "Job started.",
		Timestamp: now,
	}
	if parent != nil {
		// Persist correlation with the source event so a backup performed as part
		// of an update does not page separately from its parent workflow outcome.
		metadata, err := json.Marshal(map[string]string{"parent_job_id": parent.id})
		if err != nil {
			return store.Job{}, err
		}
		initialEvent.Data = string(metadata)
	}

	resources, err := normalizeResources(stackID, requestedResources)
	if err != nil {
		return store.Job{}, err
	}
	if err := s.lockMany(job.ID, resources, draining, parent); err != nil {
		return store.Job{}, err
	}
	unlockEvents := s.lockJobEvents(job.ID)
	defer unlockEvents()
	if err := s.store.CreateJobWithInitialEvent(ctx, job, initialEvent); err != nil {
		s.unlockAll(job.ID)
		return store.Job{}, err
	}
	s.publishLive(initialEvent)
	s.notifyActivity()
	s.observeJobStarted(now)
	return job, nil
}

func (s *Service) FinishSucceeded(ctx context.Context, job store.Job) (store.Job, error) {
	now := time.Now().UTC()
	job.State = "succeeded"
	job.FinishedAt = &now
	return s.commitTerminalTransition(ctx, job, []store.JobEvent{
		newJobEvent(job, "job_finished", "Job finished successfully.", "", nil, nil, now),
	})
}

func (s *Service) FinishFailed(ctx context.Context, job store.Job, errorCode, errorMessage string) (store.Job, error) {
	return s.finishTerminal(ctx, job, "failed", errorCode, errorMessage, "Job finished with errors.")
}

func (s *Service) FinishTimedOut(ctx context.Context, job store.Job, errorCode, errorMessage string) (store.Job, error) {
	return s.finishTerminal(ctx, job, "timed_out", errorCode, errorMessage, "Job timed out.")
}

func (s *Service) FinishCancelled(ctx context.Context, job store.Job, errorCode, errorMessage string) (store.Job, error) {
	return s.finishTerminal(ctx, job, "cancelled", errorCode, errorMessage, "Job was cancelled.")
}

func (s *Service) finishTerminal(ctx context.Context, job store.Job, state, errorCode, errorMessage, finishMessage string) (store.Job, error) {
	now := time.Now().UTC()
	job.State = state
	job.FinishedAt = &now
	job.ErrorCode = errorCode
	job.ErrorMessage = errorMessage
	return s.commitTerminalTransition(ctx, job, []store.JobEvent{
		newJobEvent(job, "job_error", errorMessage, "", nil, nil, now),
		newJobEvent(job, "job_finished", finishMessage, "", nil, nil, now),
	})
}

func (s *Service) commitTerminalTransition(ctx context.Context, job store.Job, events []store.JobEvent) (store.Job, error) {
	unlockEvents := s.lockJobEvents(job.ID)
	defer unlockEvents()
	updated, committedEvents, err := s.store.TransitionJobWithEvents(ctx, job, []string{"queued", "running", "cancel_requested"}, events)
	if err != nil {
		return store.Job{}, err
	}
	if !updated {
		current, getErr := s.Get(ctx, job.ID)
		if getErr != nil {
			return store.Job{}, getErr
		}
		if isTerminalJobState(current.State) {
			s.unlockAll(job.ID)
			if current.State == job.State {
				return current, nil
			}
		}
		return current, ErrTransitionConflict
	}

	s.publishCommittedEvents(committedEvents)
	s.unlockAll(job.ID)
	startedAt := job.RequestedAt
	if job.StartedAt != nil {
		startedAt = *job.StartedAt
	}
	finishedAt := time.Now().UTC()
	if job.FinishedAt != nil {
		finishedAt = *job.FinishedAt
	}
	s.observeJobFinished(startedAt, finishedAt, job.State)
	if s.onTerminal != nil {
		s.onTerminal(job)
	}
	return job, nil
}

func (s *Service) observeJobStarted(startedAt time.Time) {
	s.mu.Lock()
	observer := s.metricsObserver
	s.mu.Unlock()
	if observer != nil {
		observer.JobStarted(startedAt)
	}
}

func (s *Service) observeJobFinished(startedAt, finishedAt time.Time, state string) {
	s.mu.Lock()
	observer := s.metricsObserver
	s.mu.Unlock()
	if observer != nil {
		observer.JobFinished(startedAt, finishedAt, state)
	}
}

func (s *Service) ReconcileInterrupted(ctx context.Context) ([]store.Job, error) {
	storedJobs, err := s.store.ListActiveJobs(ctx)
	if err != nil {
		return nil, err
	}

	reconciled := make([]store.Job, 0, len(storedJobs))
	for _, job := range storedJobs {
		if shouldSkipReconcile(job) {
			continue
		}

		failedJob, err := s.reconcileInterruptedJob(ctx, job)
		if err != nil {
			return nil, err
		}
		reconciled = append(reconciled, failedJob)
	}

	return reconciled, nil
}

func (s *Service) UpdateWorkflow(ctx context.Context, job store.Job, steps []store.JobWorkflowStep) (store.Job, error) {
	job.Workflow = &store.JobWorkflow{
		Steps: append([]store.JobWorkflowStep(nil), steps...),
	}
	if err := s.store.UpdateJobWorkflow(ctx, job.ID, job.Workflow); err != nil {
		return store.Job{}, err
	}
	return job, nil
}

func (s *Service) PublishEvent(ctx context.Context, job store.Job, eventType, message, data string, step *store.JobEventStep) error {
	return s.PublishEventWithProgress(ctx, job, eventType, message, data, step, nil)
}

func (s *Service) PublishEventWithProgress(ctx context.Context, job store.Job, eventType, message, data string, step *store.JobEventStep, progress *store.JobProgress) error {
	unlockEvents := s.lockJobEvents(job.ID)
	defer unlockEvents()
	event, err := s.store.AppendJobEvent(ctx, store.JobEvent{
		JobID:     job.ID,
		Event:     eventType,
		State:     job.State,
		Message:   message,
		Data:      data,
		Step:      step,
		Progress:  progress,
		Timestamp: time.Now().UTC(),
	})
	if err != nil {
		return err
	}

	s.publishLive(event)
	s.notifyActivity()
	return nil
}

func (s *Service) ReplayEvents(ctx context.Context, jobID string) ([]store.JobEvent, error) {
	return s.store.ListJobEvents(ctx, jobID)
}

func (s *Service) Subscribe(jobID string) (<-chan store.JobEvent, func()) {
	events := make(chan store.JobEvent, 64)

	s.mu.Lock()
	if _, ok := s.subsByJob[jobID]; !ok {
		s.subsByJob[jobID] = map[chan store.JobEvent]struct{}{}
	}
	s.subsByJob[jobID][events] = struct{}{}
	s.mu.Unlock()

	unsubscribe := func() {
		s.mu.Lock()
		subs := s.subsByJob[jobID]
		if subs != nil {
			delete(subs, events)
			if len(subs) == 0 {
				delete(s.subsByJob, jobID)
			}
		}
		s.mu.Unlock()
	}

	return events, unsubscribe
}

func (s *Service) Get(ctx context.Context, id string) (store.Job, error) {
	job, err := s.store.JobByID(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return store.Job{}, ErrNotFound
		}
		return store.Job{}, err
	}
	return job, nil
}

func (s *Service) IsLatestStackJob(ctx context.Context, job store.Job, exceptID string) (bool, error) {
	return s.store.IsLatestStackJob(ctx, job, exceptID)
}

func (s *Service) Events(ctx context.Context, id string) (EventsResponse, error) {
	job, err := s.Get(ctx, id)
	if err != nil {
		return EventsResponse{}, err
	}

	storedEvents, err := s.store.ListJobEvents(ctx, id)
	if err != nil {
		return EventsResponse{}, err
	}

	response := EventsResponse{
		JobID:    job.ID,
		Retained: len(storedEvents) > 0,
		Items:    make([]JobEventRecord, 0, len(storedEvents)),
	}
	for _, event := range storedEvents {
		var step *ActiveJobStep
		if event.Step != nil {
			step = &ActiveJobStep{
				Index:              event.Step.Index,
				Total:              event.Step.Total,
				Action:             event.Step.Action,
				State:              event.Step.State,
				TargetStackID:      event.Step.TargetStackID,
				TargetServiceNames: append([]string(nil), event.Step.TargetServiceNames...),
			}
		}
		response.Items = append(response.Items, JobEventRecord{
			JobID:     event.JobID,
			Sequence:  event.Sequence,
			Event:     event.Event,
			State:     event.State,
			Message:   event.Message,
			Data:      event.Data,
			Step:      step,
			Progress:  event.Progress,
			Timestamp: event.Timestamp,
		})
	}

	if !response.Retained {
		response.Message = "Detailed output for this job is no longer retained."
	}

	return response, nil
}

func (s *Service) Cancel(ctx context.Context, id string) (store.Job, error) {
	job, err := s.Get(ctx, id)
	if err != nil {
		return store.Job{}, err
	}
	switch job.State {
	case "cancel_requested":
		return job, nil
	case "queued", "running":
	default:
		return store.Job{}, ErrNotCancellable
	}

	s.mu.Lock()
	cancel := s.cancelByJob[id]
	s.mu.Unlock()
	if cancel == nil {
		return store.Job{}, ErrNotCancellable
	}

	job.State = "cancel_requested"
	if job.Workflow != nil {
		job.Workflow = &store.JobWorkflow{Steps: markWorkflowCancelRequested(job.Workflow.Steps)}
	}
	now := time.Now().UTC()
	unlockEvents := s.lockJobEvents(job.ID)
	updated, committedEvents, err := s.store.TransitionJobWithEvents(ctx, job, []string{"queued", "running"}, []store.JobEvent{
		newJobEvent(job, "job_cancel_requested", "Cancellation requested.", "", nil, nil, now),
	})
	if err != nil {
		unlockEvents()
		return store.Job{}, err
	}
	if !updated {
		unlockEvents()
		current, getErr := s.Get(ctx, id)
		if getErr != nil {
			return store.Job{}, getErr
		}
		if current.State == "cancel_requested" {
			return current, nil
		}
		return store.Job{}, ErrNotCancellable
	}

	s.publishCommittedEvents(committedEvents)
	unlockEvents()
	cancel()
	return job, nil
}

func (s *Service) ListActive(ctx context.Context) (ActiveJobsResponse, error) {
	storedJobs, err := s.store.ListActiveJobs(ctx)
	if err != nil {
		return ActiveJobsResponse{}, err
	}

	response := ActiveJobsResponse{
		Items: make([]ActiveJobItem, 0, len(storedJobs)),
	}

	for _, job := range storedJobs {
		item := ActiveJobItem{
			ID:          job.ID,
			Action:      job.Action,
			State:       job.State,
			RequestID:   job.RequestID,
			RequestedAt: job.RequestedAt,
			StartedAt:   job.StartedAt,
		}
		if job.StackID != "" {
			stackID := job.StackID
			item.StackID = &stackID
		}
		if job.Workflow != nil {
			item.Workflow = &ActiveWorkflow{Steps: make([]ActiveWorkflowStep, 0, len(job.Workflow.Steps))}
			for _, step := range job.Workflow.Steps {
				item.Workflow.Steps = append(item.Workflow.Steps, ActiveWorkflowStep{
					Action:        step.Action,
					State:         step.State,
					TargetStackID: step.TargetStackID,
				})
			}
		}

		latestEvent, ok, err := s.store.LatestJobEvent(ctx, job.ID)
		if err != nil {
			return ActiveJobsResponse{}, err
		}
		if ok {
			item.LatestEvent = &ActiveJobEvent{
				Event:     latestEvent.Event,
				Message:   latestEvent.Message,
				Data:      latestEvent.Data,
				Timestamp: latestEvent.Timestamp,
			}
			if latestEvent.Step != nil {
				step := ActiveJobStep{
					Index:              latestEvent.Step.Index,
					Total:              latestEvent.Step.Total,
					Action:             latestEvent.Step.Action,
					State:              latestEvent.Step.State,
					TargetStackID:      latestEvent.Step.TargetStackID,
					TargetServiceNames: append([]string(nil), latestEvent.Step.TargetServiceNames...),
				}
				item.CurrentStep = &step
				item.LatestEvent.Step = &step
			}
		}

		switch job.State {
		case "running":
			response.Summary.RunningCount++
		case "queued":
			response.Summary.QueuedCount++
		case "cancel_requested":
			response.Summary.CancelRequestedCount++
		}
		response.Items = append(response.Items, item)
	}

	response.Summary.ActiveCount = len(response.Items)
	return response, nil
}

func randomToken(length int) string {
	bytes := make([]byte, length)
	if _, err := rand.Read(bytes); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return base64.RawURLEncoding.EncodeToString(bytes)
}

func (s *Service) reconcileInterruptedJob(ctx context.Context, job store.Job) (store.Job, error) {
	const errorCode = "job_interrupted"
	const errorMessage = "Job did not finish before Stacklab restarted."
	const finishMessage = "Job marked failed after Stacklab restarted."
	const stepMessage = "Step did not finish before Stacklab restarted."

	var stepRef *store.JobEventStep
	if job.Workflow != nil {
		workflow, failedStep := interruptedWorkflow(job.Workflow.Steps)
		job.Workflow = &store.JobWorkflow{Steps: workflow}
		stepRef = failedStep
	}

	now := time.Now().UTC()
	job.State = "failed"
	job.FinishedAt = &now
	job.ErrorCode = errorCode
	job.ErrorMessage = errorMessage
	events := make([]store.JobEvent, 0, 3)
	if stepRef != nil {
		events = append(events, newJobEvent(job, "job_step_finished", stepMessage, "", stepRef, nil, now))
	}
	events = append(events,
		newJobEvent(job, "job_error", errorMessage, "", stepRef, nil, now),
		newJobEvent(job, "job_finished", finishMessage, "", nil, nil, now),
	)
	return s.commitTerminalTransition(ctx, job, events)
}

func newJobEvent(job store.Job, eventType, message, data string, step *store.JobEventStep, progress *store.JobProgress, timestamp time.Time) store.JobEvent {
	return store.JobEvent{
		JobID:     job.ID,
		Event:     eventType,
		State:     job.State,
		Message:   message,
		Data:      data,
		Step:      step,
		Progress:  progress,
		Timestamp: timestamp,
	}
}

func (s *Service) publishCommittedEvents(events []store.JobEvent) {
	for _, event := range events {
		s.publishLive(event)
		s.notifyActivity()
	}
}

func isTerminalJobState(state string) bool {
	switch state {
	case "succeeded", "failed", "cancelled", "timed_out":
		return true
	default:
		return false
	}
}

func (s *Service) lockJobEvents(jobID string) func() {
	const (
		fnvOffset32 = uint32(2166136261)
		fnvPrime32  = uint32(16777619)
	)
	hash := fnvOffset32
	for index := 0; index < len(jobID); index++ {
		hash ^= uint32(jobID[index])
		hash *= fnvPrime32
	}
	lock := &s.eventLocks[hash%uint32(len(s.eventLocks))]
	lock.Lock()
	return lock.Unlock
}

func (s *Service) publishLive(event store.JobEvent) {
	s.mu.Lock()
	subs := s.subsByJob[event.JobID]
	channels := make([]chan store.JobEvent, 0, len(subs))
	for channel := range subs {
		channels = append(channels, channel)
	}
	s.mu.Unlock()

	for _, channel := range channels {
		select {
		case channel <- event:
		default:
		}
	}
}

func shouldSkipReconcile(job store.Job) bool {
	if job.Action != "self_update_stacklab" {
		return false
	}
	startedAt := job.RequestedAt
	if job.StartedAt != nil {
		startedAt = *job.StartedAt
	}
	return time.Since(startedAt) < selfUpdateReconcileGracePeriod
}

func interruptedWorkflow(steps []store.JobWorkflowStep) ([]store.JobWorkflowStep, *store.JobEventStep) {
	if len(steps) == 0 {
		return nil, nil
	}

	cloned := append([]store.JobWorkflowStep(nil), steps...)
	index := -1
	for i, step := range cloned {
		if step.State == "running" {
			index = i
			break
		}
	}
	if index == -1 {
		for i, step := range cloned {
			if step.State == "queued" || step.State == "cancel_requested" {
				index = i
				break
			}
		}
	}
	if index == -1 {
		return cloned, nil
	}

	cloned[index].State = "failed"
	return cloned, &store.JobEventStep{
		Index:         index + 1,
		Total:         len(cloned),
		Action:        cloned[index].Action,
		State:         cloned[index].State,
		TargetStackID: cloned[index].TargetStackID,
	}
}

func markWorkflowCancelRequested(steps []store.JobWorkflowStep) []store.JobWorkflowStep {
	cloned := append([]store.JobWorkflowStep(nil), steps...)
	for i, step := range cloned {
		if step.State == "running" || step.State == "queued" {
			cloned[i].State = "cancel_requested"
			break
		}
	}
	return cloned
}

func (s *Service) lockMany(jobID string, resources []Resource, draining bool, parent *updateBackupParent) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.drainingJobID != "" && s.drainingJobID != jobID {
		return &ResourceConflictError{
			Reason:           ConflictReasonDrainActive,
			Requested:        resources[0],
			Conflicting:      s.drainingResource,
			ConflictingJobID: s.drainingJobID,
		}
	}
	if draining {
		if conflicting, conflictingJobID, ok := s.firstLockedResourceLocked(); ok {
			return &ResourceConflictError{
				Reason:           ConflictReasonDrainBlocked,
				Requested:        resources[0],
				Conflicting:      conflicting,
				ConflictingJobID: conflictingJobID,
			}
		}
	}

	parentOwnsGlobal := parent != nil && s.lockedByResource[GlobalResource()] == parent.id
	if parent != nil && s.lockedByResource[parent.stack] != parent.id && !parentOwnsGlobal {
		return fmt.Errorf("%w: update does not own the requested stack", ErrInvalidResource)
	}
	for _, requested := range resources {
		for conflicting, currentJobID := range s.lockedByResource {
			if parent != nil && currentJobID == parent.id && requested == GlobalResource() && (conflicting.Kind() == ResourceKindStack || conflicting == GlobalResource()) {
				continue
			}
			if currentJobID != "" && currentJobID != jobID && ResourcesConflict(requested, conflicting) {
				return &ResourceConflictError{
					Reason:           ConflictReasonResourceHeld,
					Requested:        requested,
					Conflicting:      conflicting,
					ConflictingJobID: currentJobID,
				}
			}
		}
	}
	lease, err := acquireHostMaintenanceLease(s.hostMaintenancePath)
	if err != nil {
		if errors.Is(err, errHostMaintenanceActive) {
			return &ResourceConflictError{Reason: ConflictReasonHostMaintenance, Requested: resources[0]}
		}
		return fmt.Errorf("host maintenance admission unavailable: %w", err)
	}
	if lease != nil {
		s.hostMaintenanceLeases[jobID] = lease
	}

	owned := make([]Resource, 0, len(resources))
	for _, resource := range resources {
		if parentOwnsGlobal && resource == GlobalResource() {
			// The child borrows host exclusion without taking ownership. Upload
			// phase changes and finishing the child must never unlock the parent.
			continue
		}
		s.lockedByResource[resource] = jobID
		owned = append(owned, resource)
	}
	s.resourcesByJob[jobID] = owned
	if draining {
		s.drainingJobID = jobID
		s.drainingResource = resources[0]
	}
	return nil
}

// ReplaceResources changes a running job's phase atomically. A rejected change
// leaves all existing locks in place, including a capture's host exclusion.
func (s *Service) ReplaceResources(jobID string, requested ...Resource) error {
	resources, err := normalizeResources("", requested)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	old, exists := s.resourcesByJob[jobID]
	if !exists {
		return fmt.Errorf("job resource lease is no longer active")
	}
	if s.drainingJobID != "" && s.drainingJobID != jobID {
		return &ResourceConflictError{Reason: ConflictReasonDrainActive, Requested: resources[0], Conflicting: s.drainingResource, ConflictingJobID: s.drainingJobID}
	}
	for _, requested := range resources {
		for resource, holder := range s.lockedByResource {
			if holder != jobID && ResourcesConflict(requested, resource) {
				return &ResourceConflictError{Reason: ConflictReasonResourceHeld, Requested: requested, Conflicting: resource, ConflictingJobID: holder}
			}
		}
	}
	for _, resource := range old {
		if s.lockedByResource[resource] == jobID {
			delete(s.lockedByResource, resource)
		}
	}
	for _, resource := range resources {
		s.lockedByResource[resource] = jobID
	}
	s.resourcesByJob[jobID] = resources
	if s.drainingJobID == jobID {
		s.drainingJobID = ""
		s.drainingResource = Resource{}
	}
	return nil
}

func (s *Service) firstLockedResourceLocked() (Resource, string, bool) {
	var selected Resource
	selectedJobID := ""
	found := false
	for resource, jobID := range s.lockedByResource {
		if !found || resource.String() < selected.String() {
			selected = resource
			selectedJobID = jobID
			found = true
		}
	}
	return selected, selectedJobID, found
}

func (s *Service) unlockAll(jobID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer func() {
		if lease := s.hostMaintenanceLeases[jobID]; lease != nil {
			// Close only after releasing this job's in-process resources. Never
			// unlink the path: the host updater must keep using the same inode.
			_ = lease.Close()
			delete(s.hostMaintenanceLeases, jobID)
		}
	}()
	if s.drainingJobID == jobID {
		s.drainingJobID = ""
		s.drainingResource = Resource{}
	}

	resources, ok := s.resourcesByJob[jobID]
	if !ok {
		return
	}
	for _, resource := range resources {
		currentJobID, ok := s.lockedByResource[resource]
		if !ok || currentJobID != jobID {
			continue
		}
		delete(s.lockedByResource, resource)
	}
	delete(s.resourcesByJob, jobID)
}

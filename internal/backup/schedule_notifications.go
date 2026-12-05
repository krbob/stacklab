package backup

import (
	"context"
	"errors"
	"time"

	"stacklab/internal/jobs"
)

type maintenanceStartFailure struct {
	DueAt     time.Time `json:"due_at"`
	FirstSeen time.Time `json:"first_seen"`
	Reason    string    `json:"reason"`
	Notified  bool      `json:"notified"`
}

func (s *Service) SetScheduleFailureNotifier(notify func(context.Context, string, time.Time, string) error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.scheduleFailureNotify = notify
}

// Repository reservations normally cause harmless delayed admission. Persist
// the first outstanding slot so repeated conflicts cannot renew grace forever.
func (s *Service) observeMaintenanceAdmissionFailure(ctx context.Context, destinationID, action string, due time.Time, cause error) {
	key := action + ":" + destinationID
	s.mu.Lock()
	if s.state.MaintenanceStartFailures == nil {
		s.state.MaintenanceStartFailures = map[string]maintenanceStartFailure{}
	}
	now := s.now()
	failure, found := s.state.MaintenanceStartFailures[key]
	if !found || failure.FirstSeen.After(now) {
		failure = maintenanceStartFailure{DueAt: due, FirstSeen: now}
	}
	failure.Reason = "repository_admission_failed"
	grace := 5 * time.Minute
	if errors.Is(cause, jobs.ErrResourceConflict) {
		failure.Reason = "repository_busy"
		grace = time.Hour
	}
	s.state.MaintenanceStartFailures[key] = failure
	err := s.persist(ctx)
	notify := s.scheduleFailureNotify
	s.mu.Unlock()
	if err != nil || notify == nil || failure.Notified || now.Sub(failure.FirstSeen) < grace {
		return
	}
	callCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	err = notify(callCtx, key, failure.DueAt, failure.Reason)
	cancel()
	if err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	current, exists := s.state.MaintenanceStartFailures[key]
	if exists && current.DueAt.Equal(failure.DueAt) && current.FirstSeen.Equal(failure.FirstSeen) {
		current.Notified = true
		s.state.MaintenanceStartFailures[key] = current
		_ = s.persist(ctx)
	}
}

package backup

import (
	"context"
	"sort"
	"time"
)

func (s *Service) timePointer() *time.Time { value := s.now(); return &value }

// Maintenance is independent of backup capture. A conflict remains due; a
// started (including failed) occurrence is recorded once and is never replayed
// in a tight loop. Each action owns only its repository reservation.
func (s *Service) runMaintenance(ctx context.Context) { s.scheduleMaintenance(ctx, nil) }
func (s *Service) scheduleMaintenance(ctx context.Context, workers *backgroundWorkers) {
	if s.SchedulingPaused() {
		return
	}
	s.mu.Lock()
	destinations := make([]Destination, 0, len(s.state.Destinations))
	for _, destination := range s.state.Destinations {
		destinations = append(destinations, destination)
	}
	s.mu.Unlock()
	sort.Slice(destinations, func(i, j int) bool { return destinations[i].ID < destinations[j].ID })
	for _, destination := range destinations {
		for _, action := range []string{"backup_check", "backup_prune"} {
			if ctx.Err() != nil || s.SchedulingPaused() {
				return
			}
			schedule, last := destination.CheckSchedule, destination.LastCheckScheduledAt
			if action == "backup_prune" {
				schedule, last = destination.PruneSchedule, destination.LastPruneScheduledAt
			}
			due, ok := latestDue(schedule, s.now())
			if !ok || !occurrencePending(last, due, s.now()) {
				continue
			}
			if workers != nil && !workers.reserve(ctx) {
				return
			}
			job, err := s.StartRepositoryJob(ctx, destination.ID, action, "scheduler")
			if err != nil {
				if workers != nil {
					workers.release()
				}
				s.observeMaintenanceAdmissionFailure(ctx, destination.ID, action, due, err)
				continue
			}
			s.mu.Lock()
			delete(s.state.MaintenanceStartFailures, action+":"+destination.ID)
			current := s.state.Destinations[destination.ID]
			if action == "backup_check" {
				current.LastCheckScheduledAt = &due
			} else {
				current.LastPruneScheduledAt = &due
			}
			s.state.Destinations[destination.ID] = current
			persistErr := s.persist(context.Background())
			if persistErr != nil {
				delete(s.repositoryJobs, repositoryKey(destination))
			}
			s.mu.Unlock()
			if persistErr != nil {
				s.finish(ctx, job, persistErr)
				if workers != nil {
					workers.release()
				}
				continue
			}
			execute := func() {
				_, _ = s.ExecuteRepositoryJob(ctx, job, destination.ID, action, CheckRequest{ReadData: destination.CheckReadData}, RestoreRequest{})
			}
			if workers == nil {
				execute()
			} else {
				go func() { defer workers.release(); execute() }()
			}
		}
	}
}

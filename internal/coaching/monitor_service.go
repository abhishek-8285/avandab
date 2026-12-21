package coaching

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// EnsureMonitorWindow creates the single monitoring window for a completed
// assignment. Idempotent: the assignment_id unique key returns the existing
// window with created=false.
func (s *Service) EnsureMonitorWindow(ctx context.Context, tenantID, assignmentID string) (*MonitorWindow, bool, error) {
	if tenantID == "" || assignmentID == "" {
		return nil, false, ErrInvalidInput
	}
	assignment, err := s.repo.GetAssignment(ctx, tenantID, assignmentID)
	if err != nil {
		return nil, false, err
	}
	if assignment.Status != StatusCompleted && assignment.Status != StatusAcknowledged {
		return nil, false, fmt.Errorf("%w: assignment is %s, monitoring needs COMPLETED or ACKNOWLEDGED", ErrInvalidInput, assignment.Status)
	}

	window := s.monitorWindowFor(&assignment.Assignment, s.now().UTC())
	created, err := s.repo.InsertMonitorWindow(ctx, window)
	if err != nil {
		return nil, false, err
	}
	if !created {
		existing, err := s.repo.GetMonitorWindowByAssignment(ctx, tenantID, assignmentID)
		return existing, false, err
	}
	windowRow, err := s.repo.GetMonitorWindow(ctx, tenantID, window.ID)
	return windowRow, true, err
}

// GetMonitorWindow returns one window scoped to the tenant (cross-tenant =
// ErrNotFound).
func (s *Service) GetMonitorWindow(ctx context.Context, tenantID, windowID string) (*MonitorWindow, error) {
	if tenantID == "" || windowID == "" {
		return nil, ErrInvalidInput
	}
	return s.repo.GetMonitorWindow(ctx, tenantID, windowID)
}

// ListMonitorWindows returns the monitoring console list.
func (s *Service) ListMonitorWindows(ctx context.Context, tenantID string, f MonitorFilter) ([]MonitorWindow, int, error) {
	if tenantID == "" {
		return nil, 0, ErrInvalidInput
	}
	return s.repo.ListMonitorWindows(ctx, tenantID, f)
}

// EvaluateMonitorWindow measures the pre/post event delta and stores the
// outcome. Only a finished window can be evaluated; before that the outcome
// would be a guess.
func (s *Service) EvaluateMonitorWindow(ctx context.Context, tenantID, windowID string) (*MonitorWindow, error) {
	if tenantID == "" || windowID == "" {
		return nil, ErrInvalidInput
	}
	window, err := s.repo.GetMonitorWindow(ctx, tenantID, windowID)
	if err != nil {
		return nil, err
	}
	return s.evaluateWindow(ctx, window)
}

func (s *Service) evaluateWindow(ctx context.Context, window *MonitorWindow) (*MonitorWindow, error) {
	now := s.now().UTC()
	if now.Before(window.WindowEnd) {
		return nil, fmt.Errorf("%w: monitoring window ends %s", ErrInvalidInput, window.WindowEnd.Format("2006-01-02"))
	}

	mapped, err := s.repo.ListRiskEvents(ctx, window.TenantID, window.ModuleID)
	if err != nil {
		return nil, err
	}
	videoTypes, behaviourTypes := splitMappedRiskEvents(mapped)

	completion := window.MonitorCompletion()
	pre, err := s.repo.CountMappedRiskEvents(ctx, window.TenantID, window.DriverID,
		window.WindowStart, completion, videoTypes, behaviourTypes)
	if err != nil {
		return nil, err
	}
	post, err := s.repo.CountMappedRiskEvents(ctx, window.TenantID, window.DriverID,
		completion, window.WindowEnd, videoTypes, behaviourTypes)
	if err != nil {
		return nil, err
	}

	outcome := EvaluateMonitorOutcome(len(mapped) > 0, pre, post)
	evaluatedAt := now
	if err := s.repo.UpdateMonitorWindowResult(ctx, window.TenantID, window.ID,
		pre, post, outcome, &evaluatedAt, now); err != nil {
		return nil, err
	}
	return s.repo.GetMonitorWindow(ctx, window.TenantID, window.ID)
}

// EvaluateDueMonitorWindows evaluates every finished PENDING window of a
// tenant and returns how many it processed.
func (s *Service) EvaluateDueMonitorWindows(ctx context.Context, tenantID string) (int, error) {
	due, err := s.repo.ListDueMonitorWindows(ctx, tenantID, s.now().UTC())
	if err != nil {
		return 0, err
	}
	processed := 0
	var errs []error
	for i := range due {
		if ctx.Err() != nil {
			return processed, ctx.Err()
		}
		if _, err := s.evaluateWindow(ctx, &due[i]); err != nil {
			errs = append(errs, err)
			continue
		}
		processed++
	}
	return processed, errors.Join(errs...)
}

// BackfillMonitorWindows creates missing windows for already-completed
// assignments (heals a completion path that failed to create one).
func (s *Service) BackfillMonitorWindows(ctx context.Context, tenantID string) (int, error) {
	assignments, err := s.repo.ListCompletedAssignmentsWithoutWindow(ctx, tenantID)
	if err != nil {
		return 0, err
	}
	created := 0
	var errs []error
	for i := range assignments {
		window := s.monitorWindowFor(&assignments[i], s.now().UTC())
		ok, err := s.repo.InsertMonitorWindow(ctx, window)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if ok {
			created++
		}
	}
	return created, errors.Join(errs...)
}

// RunMonitorNightly backfills windows and evaluates due ones for every active
// tenant. The worker and manual triggers share this code path.
func (s *Service) RunMonitorNightly(ctx context.Context) (created, evaluated int, err error) {
	tenants, err := s.repo.ListActiveTenantIDs(ctx)
	if err != nil {
		return 0, 0, err
	}
	var errs []error
	for _, tenantID := range tenants {
		if ctx.Err() != nil {
			return created, evaluated, ctx.Err()
		}
		c, err := s.BackfillMonitorWindows(ctx, tenantID)
		if err != nil {
			errs = append(errs, err)
		}
		created += c
		e, err := s.EvaluateDueMonitorWindows(ctx, tenantID)
		if err != nil {
			errs = append(errs, err)
		}
		evaluated += e
	}
	return created, evaluated, errors.Join(errs...)
}

// monitorWindowFor builds the symmetric window around an assignment completion.
func (s *Service) monitorWindowFor(a *Assignment, now time.Time) *MonitorWindow {
	completion := now
	if a.CompletedAt != nil {
		completion = a.CompletedAt.UTC()
	}
	days := s.monitorWindowDays
	if days <= 0 {
		days = DefaultMonitorWindowDays
	}
	return &MonitorWindow{
		ID:           newID(),
		TenantID:     a.TenantID,
		AssignmentID: a.ID,
		DriverID:     a.DriverID,
		ModuleID:     a.ModuleID,
		WindowStart:  completion.AddDate(0, 0, -days),
		WindowEnd:    completion.AddDate(0, 0, days),
		Outcome:      MonitorPending,
	}
}

func splitMappedRiskEvents(mapped []ModuleRiskEvent) (videoTypes, behaviourTypes []string) {
	for _, event := range mapped {
		switch event.EventSource {
		case RiskSourceVideo:
			videoTypes = append(videoTypes, event.EventType)
		case RiskSourceBehaviour:
			behaviourTypes = append(behaviourTypes, event.EventType)
		}
	}
	return
}

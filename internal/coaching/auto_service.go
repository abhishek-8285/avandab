package coaching

import (
	"context"
	"errors"
	"strings"
	"time"
)

// RunAutoCoaching scans every active tenant for new risk events and applies the
// auto-coaching trigger. The worker and manual triggers share this code path.
func (s *Service) RunAutoCoaching(ctx context.Context) (AutoCoachingResult, error) {
	var total AutoCoachingResult
	tenants, err := s.repo.ListActiveTenantIDs(ctx)
	if err != nil {
		return total, err
	}
	var errs []error
	for _, tenantID := range tenants {
		if ctx.Err() != nil {
			return total, ctx.Err()
		}
		res, err := s.ProcessRiskEvents(ctx, tenantID)
		total.Assignments += res.Assignments
		total.Invitations += res.Invitations
		if err != nil {
			errs = append(errs, err)
		}
	}
	return total, errors.Join(errs...)
}

// ProcessRiskEvents turns one tenant's recent, unprocessed risk events into
// coaching assignments. Throttles, in order: one open assignment per
// driver+module (atomic insert), per-event-type cooldown, weekly cap per driver.
// The invitation is only sent when the driver consented and has a phone.
func (s *Service) ProcessRiskEvents(ctx context.Context, tenantID string) (AutoCoachingResult, error) {
	var res AutoCoachingResult
	if tenantID == "" {
		return res, ErrInvalidInput
	}
	now := s.now().UTC()
	events, err := s.repo.ListUnprocessedRiskEvents(ctx, tenantID, now.Add(-s.autoLookback), now, 500)
	if err != nil {
		return res, err
	}
	var errs []error
	for _, event := range events {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		assignments, invitations, err := s.processRiskEvent(ctx, tenantID, event, now)
		res.Assignments += assignments
		res.Invitations += invitations
		if err != nil {
			errs = append(errs, err)
		}
	}
	return res, errors.Join(errs...)
}

func (s *Service) processRiskEvent(ctx context.Context, tenantID string, event RiskEvent, now time.Time) (assignments, invitations int, err error) {
	eventType := event.NormalizedEventType()
	modules, err := s.repo.ListModulesForRiskEvent(ctx, tenantID, event.Source, eventType)
	if err != nil {
		return 0, 0, err
	}
	for _, mapped := range modules {
		weekly, err := s.repo.CountRecentAutoAssignments(ctx, tenantID, event.DriverID, now.AddDate(0, 0, -7))
		if err != nil {
			return assignments, invitations, err
		}
		if weekly >= s.autoWeeklyMax {
			break
		}
		cooled, err := s.repo.CountEventTypeAssignmentsSince(ctx, tenantID, event.DriverID, event.Source, eventType, now.Add(-s.autoCooldown))
		if err != nil {
			return assignments, invitations, err
		}
		if cooled > 0 {
			continue
		}

		a, err := s.Assign(ctx, tenantID, AssignInput{
			DriverID: event.DriverID, ModuleID: mapped.ModuleID,
			Source: SourceRiskEvent, TriggerEventID: event.ID,
			CreatedBy: "auto-coaching",
		})
		switch {
		case err == nil:
		case errors.Is(err, ErrAlreadyOpen):
			continue // one open assignment per driver+module
		case errors.Is(err, ErrNotFound), errors.Is(err, ErrInvalidInput):
			continue // driver gone or module no longer published
		default:
			return assignments, invitations, err
		}
		assignments++

		driver, err := s.repo.GetDriver(ctx, tenantID, event.DriverID)
		if err != nil {
			return assignments, invitations, err
		}
		if !driver.CoachingOptIn || strings.TrimSpace(driver.Phone) == "" {
			continue // assignment stays visible in the console, nothing is sent
		}
		inv, _, err := s.CreateInvitation(ctx, tenantID, a.ID, ChannelWhatsApp)
		if err != nil {
			if errors.Is(err, ErrConsentRequired) {
				continue
			}
			return assignments, invitations, err
		}
		if inv.DeliveryStatus == DeliverySent {
			invitations++
		}
	}
	return assignments, invitations, nil
}

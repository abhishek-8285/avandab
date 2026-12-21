package epod

import (
	"context"
	"fmt"

	"transport-app/internal/alerts/domain"
	"transport-app/internal/alerts/pipeline"
	"transport-app/internal/alerts/repository"
)

// PipelineAlerter raises ePOD exceptions on the canonical alerts pipeline.
// The pipeline owns dedup, channel fan-out and the escalation schedule seeded
// by migration 00238; this adapter only translates an exception into an
// IngestEvent.
type PipelineAlerter struct {
	Repo repository.AlertRepository
}

func (p *PipelineAlerter) RaiseException(ctx context.Context, e *Exception) error {
	return p.raise(ctx, e, "epod_exception",
		fmt.Sprintf("ePOD exception: %s", e.Type),
		fmt.Sprintf("%s exception on stop %s (trip %s), accountable: %s",
			e.Severity, e.StopID, e.TripID, e.AssignedTo))
}

func (p *PipelineAlerter) RaiseSLABreach(ctx context.Context, e *Exception) error {
	return p.raise(ctx, e, "epod_sla_breach",
		fmt.Sprintf("ePOD SLA breached: %s", e.Type),
		fmt.Sprintf("%s exception on stop %s is past its %dh follow-up SLA; accountable: %s",
			e.Severity, e.StopID, e.SLAHours, e.AssignedTo))
}

func (p *PipelineAlerter) raise(ctx context.Context, e *Exception, alertType, title, message string) error {
	if p == nil || p.Repo == nil {
		return nil
	}
	engine := pipeline.NewEngine(p.Repo, nil, nil)
	return engine.Ingest(ctx, pipeline.IngestEvent{
		Source:     "epod",
		AlertType:  alertType,
		Severity:   domain.SeverityCritical,
		Title:      title,
		Message:    message,
		EntityType: "epod_exception",
		EntityID:   e.ID,
		TenantID:   e.TenantID,
		Metadata: map[string]interface{}{
			"exception_type": e.Type,
			"trip_id":        e.TripID,
			"stop_id":        e.StopID,
			"assigned_to":    e.AssignedTo,
			"due_at":         e.DueAt,
		},
	})
}

package application

import (
	"context"
	"errors"
	"fmt"

	alertdomain "transport-app/internal/alerts/domain"
	alertpipeline "transport-app/internal/alerts/pipeline"
)

// PipelineAlertEmitter bridges workflow SLA breaches into the existing
// alerts pipeline, so they dedup, escalate and route like every other alert.
type PipelineAlertEmitter struct {
	Engine *alertpipeline.Engine
}

// NewPipelineAlertEmitter wires the alert engine.
func NewPipelineAlertEmitter(engine *alertpipeline.Engine) *PipelineAlertEmitter {
	return &PipelineAlertEmitter{Engine: engine}
}

// EmitWorkflowSLA publishes one SLA breach event. Entity ID is the instance so
// the pipeline's dedup key keeps a single open alert per instance.
func (e *PipelineAlertEmitter) EmitWorkflowSLA(ctx context.Context, breach SLAAlert) error {
	if e == nil || e.Engine == nil {
		return errors.New("workflow: alert engine not configured")
	}
	rank := alertdomain.RankUrgent
	return e.Engine.Ingest(ctx, alertpipeline.IngestEvent{
		Source:       "workflow",
		AlertType:    "workflow_sla_breach",
		Severity:     alertdomain.SeverityWarning,
		Title:        fmt.Sprintf("Approval overdue: %s", breach.StepName),
		Message:      fmt.Sprintf("%s %s has been waiting %dh past its %dh SLA on step %q", breach.DocumentType, breach.DocumentID, breach.HoursOverdue, breach.SLAHours, breach.StepName),
		EntityType:   "workflow_instance",
		EntityID:     breach.InstanceID,
		TenantID:     breach.TenantID,
		SeverityRank: &rank,
		Metadata: map[string]interface{}{
			"document_type": string(breach.DocumentType),
			"document_id":   breach.DocumentID,
			"step_id":       breach.StepID,
			"step_name":     breach.StepName,
			"sla_hours":     breach.SLAHours,
			"hours_overdue": breach.HoursOverdue,
		},
	})
}

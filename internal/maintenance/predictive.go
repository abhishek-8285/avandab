package maintenance

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"time"

	alertpipeline "transport-app/internal/alerts/pipeline"
	"transport-app/internal/maintenance/domain"
	maintsql "transport-app/internal/maintenance/infrastructure/sql"
)

// RiskAlerter is the slice of the alert pipeline the recomputer needs. The
// engine owns dedupe/cooldown (dedup key source:type:entity + rule cooldown),
// so a repeated high-risk sweep increments one alert instead of storming.
type RiskAlerter interface {
	Ingest(ctx context.Context, ev alertpipeline.IngestEvent) error
}

// Recomputer evaluates the heuristic risk model per vehicle, persists the
// explainable score and escalates high/critical bands. It is safe to run both
// leader-elected (global sweep) and on demand (manual refresh).
type Recomputer struct {
	db       *sql.DB
	repo     *maintsql.MaintenanceRepository
	alerter  RiskAlerter
	logger   *slog.Logger
	interval time.Duration
	now      func() time.Time
}

// NewRecomputer builds the risk recomputer. intervalMin <= 0 falls back to 60.
func NewRecomputer(db *sql.DB, alerter RiskAlerter, logger *slog.Logger, intervalMin int) *Recomputer {
	if intervalMin <= 0 {
		intervalMin = 60
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Recomputer{
		db:       db,
		repo:     maintsql.NewMaintenanceRepository(db),
		alerter:  alerter,
		logger:   logger,
		interval: time.Duration(intervalMin) * time.Minute,
		now:      func() time.Time { return time.Now().UTC() },
	}
}

// Run evaluates once at startup, then on the configured interval.
func (rc *Recomputer) Run(ctx context.Context) {
	rc.logger.Info("predictive maintenance recomputer started", "interval", rc.interval)
	rc.RecomputeAll(ctx)

	ticker := time.NewTicker(rc.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			rc.logger.Info("predictive maintenance recomputer stopped")
			return
		case <-ticker.C:
			rc.RecomputeAll(ctx)
		}
	}
}

// RecomputeAll sweeps every vehicle. Cross-tenant by design: each row carries
// its owning tenant from the DB (never from a request context).
func (rc *Recomputer) RecomputeAll(ctx context.Context) {
	refs, err := rc.repo.ListRiskVehicles(ctx)
	if err != nil {
		rc.logger.Error("predictive: list vehicles failed", "error", err)
		return
	}
	for _, ref := range refs {
		if ctx.Err() != nil {
			return
		}
		if _, err := rc.RecomputeVehicle(ctx, ref.TenantID, ref.ID); err != nil {
			rc.logger.Warn("predictive: vehicle recompute failed", "vehicle_id", ref.ID, "tenant_id", ref.TenantID, "error", err)
		}
	}
}

// RecomputeVehicle scores one vehicle and persists the result. It returns
// (nil, nil) when the vehicle is not owned by the tenant (handlers map that
// to 404) so a foreign id can never be scored or leaked.
func (rc *Recomputer) RecomputeVehicle(ctx context.Context, tenantID, vehicleID string) (*domain.RiskScore, error) {
	now := rc.now()
	sig, err := rc.repo.GatherRiskSignals(ctx, tenantID, vehicleID, now)
	if err != nil {
		return nil, err
	}
	if sig == nil {
		return nil, nil
	}

	score := ComputeRisk(*sig, now)
	score.TenantID = tenantID
	score.VehicleID = vehicleID
	if err := rc.repo.UpsertRiskScore(ctx, score); err != nil {
		return nil, err
	}

	if score.Band == domain.RiskBandHigh || score.Band == domain.RiskBandCritical {
		rc.escalate(ctx, score)
	}
	return &score, nil
}

// escalate raises the alert and pre-creates one draft job card. Neither path
// can fail the recompute: the score is already persisted.
func (rc *Recomputer) escalate(ctx context.Context, score domain.RiskScore) {
	if rc.alerter != nil {
		severity := "warning"
		if score.Band == domain.RiskBandCritical {
			severity = "critical"
		}
		ev := alertpipeline.IngestEvent{
			Source:     "maintenance",
			AlertType:  "predictive_maintenance_risk",
			Severity:   severity,
			Title:      fmt.Sprintf("Predictive maintenance risk %s: vehicle %s", score.Band, score.VehicleID),
			Message:    fmt.Sprintf("Heuristic risk score %d/100. %s", score.Score, score.RecommendedAction),
			EntityType: "vehicle",
			EntityID:   score.VehicleID,
			TenantID:   score.TenantID,
			Metadata: map[string]interface{}{
				"risk_score": score.Score,
				"band":       score.Band,
				"factors":    score.Factors,
			},
		}
		if err := rc.alerter.Ingest(ctx, ev); err != nil {
			rc.logger.Warn("predictive: alert ingest failed", "vehicle_id", score.VehicleID, "error", err)
		}
	}

	dueAt := rc.now().Add(7 * 24 * time.Hour)
	if score.Band == domain.RiskBandCritical {
		dueAt = rc.now().Add(24 * time.Hour)
	}
	title := fmt.Sprintf("Predictive risk (draft): %s", score.Band)
	desc := fmt.Sprintf("Heuristic risk score %d/100. %s\nFactors: ", score.Score, score.RecommendedAction)
	for _, f := range score.Factors {
		desc += fmt.Sprintf("%s %.0f/%.0f (w=%.2f) ", f.Label, f.Contribution, f.Weight*100, f.Weight)
	}
	created, err := rc.repo.EnsurePredictiveDraftWorkOrder(ctx, score.TenantID, score.VehicleID, title, desc, dueAt)
	if err != nil {
		rc.logger.Warn("predictive: draft work order failed", "vehicle_id", score.VehicleID, "error", err)
		return
	}
	if created {
		rc.logger.Info("predictive: draft work order opened", "vehicle_id", score.VehicleID, "band", score.Band)
	}
}

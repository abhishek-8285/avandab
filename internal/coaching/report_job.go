package coaching

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"time"
)

// WeeklyReportJob is the scheduled entry point for weekly coaching reports.
// RunOnce is also callable manually (tests, admin CLI) so the same code path
// serves the worker and an on-demand trigger.
type WeeklyReportJob struct {
	repo     *ReportRepository
	svc      *ReportService
	logger   *slog.Logger
	interval time.Duration
}

func NewWeeklyReportJob(db *sql.DB, logger *slog.Logger) *WeeklyReportJob {
	if logger == nil {
		logger = slog.Default()
	}
	repo := NewReportRepository(db)
	return &WeeklyReportJob{
		repo:     repo,
		svc:      NewReportService(repo),
		logger:   logger,
		interval: time.Hour,
	}
}

// WithInterval overrides the tick cadence (tests).
func (j *WeeklyReportJob) WithInterval(d time.Duration) *WeeklyReportJob {
	if d > 0 {
		j.interval = d
	}
	return j
}

// RunOnce reconciles deliveries and generates the previous week for every
// active tenant. The (tenant, week) unique key makes repeated ticks no-ops.
func (j *WeeklyReportJob) RunOnce(ctx context.Context) (int, error) {
	tenants, err := j.repo.ListTenantIDs(ctx)
	if err != nil {
		return 0, err
	}
	processed := 0
	var errs []error
	for _, tenantID := range tenants {
		if ctx.Err() != nil {
			return processed, ctx.Err()
		}
		if _, err := j.svc.ReconcileDelivery(ctx, tenantID); err != nil {
			errs = append(errs, err)
		}
		run, created, err := j.svc.GenerateWeekly(ctx, tenantID, time.Time{}, "SCHEDULE")
		if err != nil {
			errs = append(errs, err)
			j.logger.Error("weekly coaching report failed", "tenant_id", tenantID, "error", err)
			continue
		}
		if created {
			j.logger.Info("weekly coaching report generated",
				"tenant_id", tenantID, "run_id", run.ID,
				"week_start", run.WeekStart, "reports", run.ReportsGenerated,
				"failed", run.ReportsFailed)
		}
		processed++
	}
	return processed, errors.Join(errs...)
}

// Run blocks until ctx is cancelled, ticking on the configured interval.
func (j *WeeklyReportJob) Run(ctx context.Context) {
	ticker := time.NewTicker(j.interval)
	defer ticker.Stop()
	if _, err := j.RunOnce(ctx); err != nil {
		j.logger.Error("weekly coaching report tick failed", "error", err)
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := j.RunOnce(ctx); err != nil {
				j.logger.Error("weekly coaching report tick failed", "error", err)
			}
		}
	}
}

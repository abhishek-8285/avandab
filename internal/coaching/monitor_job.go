package coaching

import (
	"context"
	"database/sql"
	"log/slog"
	"time"
)

// MonitorJob is the nightly post-coaching monitoring worker: it backfills
// missing windows for completed assignments and evaluates every finished one.
type MonitorJob struct {
	svc      *Service
	logger   *slog.Logger
	interval time.Duration
}

func NewMonitorJob(db *sql.DB, logger *slog.Logger) *MonitorJob {
	if logger == nil {
		logger = slog.Default()
	}
	return &MonitorJob{
		svc:      NewService(NewSQLRepository(db)),
		logger:   logger,
		interval: 24 * time.Hour,
	}
}

// WithInterval overrides the tick cadence (tests).
func (j *MonitorJob) WithInterval(d time.Duration) *MonitorJob {
	if d > 0 {
		j.interval = d
	}
	return j
}

// WithClock pins the service clock (tests).
func (j *MonitorJob) WithClock(now func() time.Time) *MonitorJob {
	j.svc.WithClock(now)
	return j
}

// WithWindowDays overrides the symmetric pre/post window length.
func (j *MonitorJob) WithWindowDays(days int) *MonitorJob {
	j.svc.WithMonitorWindowDays(days)
	return j
}

// RunOnce executes one nightly pass. Idempotent: already-evaluated windows are
// skipped and window creation is unique per assignment.
func (j *MonitorJob) RunOnce(ctx context.Context) (int, error) {
	created, evaluated, err := j.svc.RunMonitorNightly(ctx)
	if created > 0 || evaluated > 0 {
		j.logger.Info("coaching monitoring pass", "windows_created", created, "windows_evaluated", evaluated)
	}
	return evaluated, err
}

// Run blocks until ctx is cancelled, ticking once a day.
func (j *MonitorJob) Run(ctx context.Context) {
	if _, err := j.RunOnce(ctx); err != nil {
		j.logger.Error("coaching monitoring tick failed", "error", err)
	}
	ticker := time.NewTicker(j.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := j.RunOnce(ctx); err != nil {
				j.logger.Error("coaching monitoring tick failed", "error", err)
			}
		}
	}
}

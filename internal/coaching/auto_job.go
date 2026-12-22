package coaching

import (
	"context"
	"database/sql"
	"log/slog"
	"time"
)

// AutoCoachingJob is the risk-event trigger worker: it scans recent video
// safety / driver behaviour events and opens the mapped coaching module.
type AutoCoachingJob struct {
	svc      *Service
	logger   *slog.Logger
	interval time.Duration
}

func NewAutoCoachingJob(db *sql.DB, logger *slog.Logger) *AutoCoachingJob {
	if logger == nil {
		logger = slog.Default()
	}
	return &AutoCoachingJob{
		svc:      NewService(NewSQLRepository(db)).WithOutbox(NewCommOutbox(db)),
		logger:   logger,
		interval: 10 * time.Minute,
	}
}

// WithInterval overrides the tick cadence (tests).
func (j *AutoCoachingJob) WithInterval(d time.Duration) *AutoCoachingJob {
	if d > 0 {
		j.interval = d
	}
	return j
}

// WithClock pins the service clock (tests).
func (j *AutoCoachingJob) WithClock(now func() time.Time) *AutoCoachingJob {
	j.svc.WithClock(now)
	return j
}

// WithOutbox substitutes delivery (tests).
func (j *AutoCoachingJob) WithOutbox(o Outbox) *AutoCoachingJob {
	j.svc.WithOutbox(o)
	return j
}

// WithPublicBaseURL sets the origin used in delivered coaching links.
func (j *AutoCoachingJob) WithPublicBaseURL(base string) *AutoCoachingJob {
	j.svc.WithPublicBaseURL(base)
	return j
}

// RunOnce executes one scan pass. Idempotent: trigger_event_id is unique per
// assignment and the insert throttles an open driver+module pair.
func (j *AutoCoachingJob) RunOnce(ctx context.Context) (AutoCoachingResult, error) {
	res, err := j.svc.RunAutoCoaching(ctx)
	if res.Assignments > 0 || res.Invitations > 0 {
		j.logger.Info("coaching auto trigger pass",
			"assignments", res.Assignments, "invitations", res.Invitations)
	}
	return res, err
}

// Run blocks until ctx is cancelled, scanning on every tick.
func (j *AutoCoachingJob) Run(ctx context.Context) {
	if _, err := j.RunOnce(ctx); err != nil {
		j.logger.Error("coaching auto trigger tick failed", "error", err)
	}
	ticker := time.NewTicker(j.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := j.RunOnce(ctx); err != nil {
				j.logger.Error("coaching auto trigger tick failed", "error", err)
			}
		}
	}
}

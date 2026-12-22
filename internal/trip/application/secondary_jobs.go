package application

import (
	"context"
	"errors"
	"fmt"
	"time"

	"transport-app/internal/shared"
	"transport-app/internal/shared/ports"
	"transport-app/internal/trip/domain"
	"transport-app/internal/trip/domain/aggregate"
)

// legCycleDepthLimit bounds a corrupt parent chain instead of walking forever.
const legCycleDepthLimit = 32

// validateNoLegCycle walks parent_trip_id upwards from parentID and rejects a
// chain that reaches newTripID or loops back on itself.
func validateNoLegCycle(ctx context.Context, repo domain.TripRepository, parentID, newTripID string, tenantID shared.TenantID) error {
	seen := map[string]bool{newTripID: true}
	current := parentID
	for depth := 0; current != ""; depth++ {
		if depth >= legCycleDepthLimit {
			return errors.New("trip parent chain is too deep")
		}
		if seen[current] {
			return errors.New("cycle detected in trip parent chain")
		}
		seen[current] = true
		parent, err := repo.Find(ctx, aggregate.TripID(current), tenantID)
		if err != nil {
			return err
		}
		if parent.ParentTripID == nil {
			return nil
		}
		current = *parent.ParentTripID
	}
	return nil
}

// ListLegsQuery selects the legs of one parent trip.
type ListLegsQuery struct {
	ParentTripID string
	TenantID     shared.TenantID
}

// ListLegsUseCase lists a parent's secondary legs (tenant scoped).
type ListLegsUseCase struct {
	uow ports.UnitOfWork
}

func NewListLegsUseCase(uow ports.UnitOfWork) *ListLegsUseCase {
	return &ListLegsUseCase{uow: uow}
}

func (uc *ListLegsUseCase) Execute(ctx context.Context, query ListLegsQuery) ([]domain.LegReadModel, error) {
	if query.ParentTripID == "" {
		return nil, errors.New("parent trip id is required")
	}
	var legs []domain.LegReadModel
	err := uc.uow.Execute(ctx, func(txCtx ports.TxContext) error {
		repo, ok := txCtx.Repositories().Trips().(domain.SecondaryJobRepository)
		if !ok {
			return errors.New("trip repository does not support secondary jobs")
		}
		var err error
		legs, err = repo.ListLegsByParent(txCtx, query.ParentTripID, query.TenantID)
		return err
	})
	return legs, err
}

// maxRollupDays caps one refresh request; a wider backfill belongs in a
// scheduled worker, not a request.
const maxRollupDays = 90

// RefreshRollupQuery recomputes daily rollups for an inclusive date range.
type RefreshRollupQuery struct {
	TenantID shared.TenantID
	From     string
	To       string
}

// RefreshRollupUseCase is the rollup worker function. Call it from a request
// or a scheduled job; it is idempotent (delete + recompute per day).
type RefreshRollupUseCase struct {
	uow ports.UnitOfWork
}

func NewRefreshRollupUseCase(uow ports.UnitOfWork) *RefreshRollupUseCase {
	return &RefreshRollupUseCase{uow: uow}
}

func (uc *RefreshRollupUseCase) Execute(ctx context.Context, query RefreshRollupQuery) error {
	days, err := rollupDays(query.From, query.To)
	if err != nil {
		return err
	}
	return uc.uow.Execute(ctx, func(txCtx ports.TxContext) error {
		repo, ok := txCtx.Repositories().Trips().(domain.SecondaryJobRepository)
		if !ok {
			return errors.New("trip repository does not support secondary jobs")
		}
		for _, day := range days {
			if err := repo.RefreshDailyRollup(txCtx, query.TenantID, day); err != nil {
				return fmt.Errorf("refresh rollup %s: %w", day, err)
			}
		}
		return nil
	})
}

// rollupDays expands an inclusive range, rejecting bad dates and huge spans.
func rollupDays(from, to string) ([]string, error) {
	if from == "" || to == "" {
		return nil, errors.New("rollup from and to dates are required")
	}
	start, err := time.Parse("2006-01-02", from)
	if err != nil {
		return nil, errors.New("rollup from must be YYYY-MM-DD")
	}
	end, err := time.Parse("2006-01-02", to)
	if err != nil {
		return nil, errors.New("rollup to must be YYYY-MM-DD")
	}
	if end.Before(start) {
		return nil, errors.New("rollup to cannot be before from")
	}
	var days []string
	for d := start; !d.After(end); d = d.AddDate(0, 0, 1) {
		if len(days) >= maxRollupDays {
			return nil, fmt.Errorf("rollup range cannot exceed %d days", maxRollupDays)
		}
		days = append(days, d.Format("2006-01-02"))
	}
	return days, nil
}

// ListRollupsQuery selects rollup rows for the analytics page.
type ListRollupsQuery struct {
	TenantID shared.TenantID
	From     string
	To       string
}

// RollupTotals sums the displayed rollup rows.
type RollupTotals struct {
	JobCount        int64   `json:"job_count"`
	CompletedCount  int64   `json:"completed_count"`
	DistanceKM      float64 `json:"distance_km"`
	ExpenseMinor    int64   `json:"expense_minor"`
	TollMinor       int64   `json:"toll_minor"`
	SettlementMinor int64   `json:"settlement_minor"`
	MarginMinor     int64   `json:"margin_minor"`
}

// ListRollupsResponse is the analytics page/JSON payload.
type ListRollupsResponse struct {
	Rollups []domain.DailyRollup `json:"rollups"`
	Totals  RollupTotals         `json:"totals"`
}

// ListRollupsUseCase reads tenant rollups for an inclusive range.
type ListRollupsUseCase struct {
	uow ports.UnitOfWork
}

func NewListRollupsUseCase(uow ports.UnitOfWork) *ListRollupsUseCase {
	return &ListRollupsUseCase{uow: uow}
}

func (uc *ListRollupsUseCase) Execute(ctx context.Context, query ListRollupsQuery) (ListRollupsResponse, error) {
	var out ListRollupsResponse
	days, err := rollupDays(query.From, query.To)
	if err != nil {
		return out, err
	}
	err = uc.uow.Execute(ctx, func(txCtx ports.TxContext) error {
		repo, ok := txCtx.Repositories().Trips().(domain.SecondaryJobRepository)
		if !ok {
			return errors.New("trip repository does not support secondary jobs")
		}
		rollups, err := repo.ListDailyRollups(txCtx, query.TenantID, days[0], days[len(days)-1])
		if err != nil {
			return err
		}
		if rollups == nil {
			rollups = []domain.DailyRollup{}
		}
		out.Rollups = rollups
		for _, row := range rollups {
			out.Totals.JobCount += row.JobCount
			out.Totals.CompletedCount += row.CompletedCount
			out.Totals.DistanceKM += row.DistanceKM
			out.Totals.ExpenseMinor += row.ExpenseMinor
			out.Totals.TollMinor += row.TollMinor
			out.Totals.SettlementMinor += row.SettlementMinor
			out.Totals.MarginMinor += row.MarginMinor
		}
		return nil
	})
	return out, err
}

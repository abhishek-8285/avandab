package payroll

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	settlementApp "transport-app/internal/settlement/application"
	settlementDomain "transport-app/internal/settlement/domain"
)

// Service is the payroll use-case layer. Payouts go through the existing
// settlement/payout rail: the service only credits the driver ledger and asks
// SettlementAppService to initiate the payout (wallet debit, idempotency,
// provider dispatch and compensation all stay in that one implementation).
type Service struct {
	repo   *Repository
	payout *settlementApp.SettlementAppService
	ledger settlementDomain.SettlementRepository
}

// NewService wires the payroll repository plus the shared payout rail. payout
// and ledger may be nil (rail not configured); approval then keeps the run
// approved and reports ErrPayoutRailDisabled so it can be retried.
func NewService(repo *Repository, payout *settlementApp.SettlementAppService, ledger settlementDomain.SettlementRepository) *Service {
	return &Service{repo: repo, payout: payout, ledger: ledger}
}

func requireTenant(tenantID string) error {
	if strings.TrimSpace(tenantID) == "" {
		return fmt.Errorf("%w: tenant is required", ErrInvalidInput)
	}
	return nil
}

// MarkAttendance records (or replaces) one day's attendance.
func (s *Service) MarkAttendance(ctx context.Context, tenantID string, in Attendance) (*Attendance, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.DriverID) == "" {
		return nil, fmt.Errorf("%w: driver_id is required", ErrInvalidInput)
	}
	if err := ValidateDate(in.Date); err != nil {
		return nil, err
	}
	if !in.Status.Valid() {
		return nil, fmt.Errorf("%w: invalid attendance status", ErrInvalidInput)
	}
	if in.Source == "" {
		in.Source = AttendanceSourceManual
	}
	if !in.Source.Valid() {
		return nil, fmt.Errorf("%w: invalid attendance source", ErrInvalidInput)
	}
	if _, err := s.repo.GetDriver(ctx, tenantID, in.DriverID); err != nil {
		return nil, err
	}
	in.TenantID = tenantID
	in.ID = "att_" + uuid.NewString()
	if err := s.repo.UpsertAttendance(ctx, &in); err != nil {
		return nil, err
	}
	return s.repo.GetAttendance(ctx, tenantID, in.DriverID, in.Date)
}

// Attendance returns the month grid plus its summary.
func (s *Service) Attendance(ctx context.Context, tenantID, driverID, period string) ([]Attendance, *AttendanceSummary, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, nil, err
	}
	if err := ValidatePeriod(period); err != nil {
		return nil, nil, err
	}
	if strings.TrimSpace(driverID) == "" {
		return nil, nil, fmt.Errorf("%w: driver_id is required", ErrInvalidInput)
	}
	if _, err := s.repo.GetDriver(ctx, tenantID, driverID); err != nil {
		return nil, nil, err
	}
	rows, err := s.repo.ListAttendance(ctx, tenantID, driverID, period)
	if err != nil {
		return nil, nil, err
	}
	summary, err := SummarizeAttendance(rows, driverID, period)
	if err != nil {
		return nil, nil, err
	}
	return rows, summary, nil
}

// Tripsheet derives the month's tripsheet from trips and its adjustments.
func (s *Service) Tripsheet(ctx context.Context, tenantID, driverID, period string) (*Tripsheet, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, err
	}
	if err := ValidatePeriod(period); err != nil {
		return nil, err
	}
	if strings.TrimSpace(driverID) == "" {
		return nil, fmt.Errorf("%w: driver_id is required", ErrInvalidInput)
	}
	if _, err := s.repo.GetDriver(ctx, tenantID, driverID); err != nil {
		return nil, err
	}
	trips, err := s.repo.ListTripProjections(ctx, tenantID, driverID, period)
	if err != nil {
		return nil, err
	}
	adjustments, err := s.repo.ListAdjustments(ctx, tenantID, driverID, period)
	if err != nil {
		return nil, err
	}
	return BuildTripsheet(driverID, period, trips, adjustments), nil
}

// AddTripsheetAdjustment appends a bonus/deduction line with its reason.
func (s *Service) AddTripsheetAdjustment(ctx context.Context, tenantID, driverID, period, kind, reason string, amount float64, createdBy string) (*TripsheetAdjustment, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, err
	}
	if err := ValidatePeriod(period); err != nil {
		return nil, err
	}
	if kind != "bonus" && kind != "deduction" {
		return nil, fmt.Errorf("%w: kind must be bonus or deduction", ErrInvalidInput)
	}
	if amount <= 0 {
		return nil, fmt.Errorf("%w: amount must be positive", ErrInvalidInput)
	}
	if strings.TrimSpace(reason) == "" {
		return nil, fmt.Errorf("%w: reason is required", ErrInvalidInput)
	}
	if _, err := s.repo.GetDriver(ctx, tenantID, driverID); err != nil {
		return nil, err
	}
	adj := &TripsheetAdjustment{
		ID: "tadj_" + uuid.NewString(), TenantID: tenantID, DriverID: driverID,
		Period: period, Kind: kind, Amount: Round2(amount), Reason: reason, CreatedBy: createdBy,
	}
	if err := s.repo.CreateAdjustment(ctx, adj); err != nil {
		return nil, err
	}
	return adj, nil
}

// UpsertBudget writes one budget line for the tenant/period/category.
func (s *Service) UpsertBudget(ctx context.Context, tenantID, period, category string, amount float64, notes, createdBy string) (*Budget, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, err
	}
	if err := ValidatePeriod(period); err != nil {
		return nil, err
	}
	if !ValidBudgetCategory(category) {
		return nil, fmt.Errorf("%w: unknown budget category", ErrInvalidInput)
	}
	if amount < 0 {
		return nil, fmt.Errorf("%w: budget amount must be non-negative", ErrInvalidInput)
	}
	b := &Budget{
		ID: "bud_" + uuid.NewString(), TenantID: tenantID, Period: period,
		Category: category, Amount: Round2(amount), Notes: notes, CreatedBy: createdBy,
	}
	if err := s.repo.UpsertBudget(ctx, b); err != nil {
		return nil, err
	}
	return s.repo.GetBudget(ctx, tenantID, period, category)
}

// Budgets lists the period's budget lines.
func (s *Service) Budgets(ctx context.Context, tenantID, period string) ([]Budget, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, err
	}
	if err := ValidatePeriod(period); err != nil {
		return nil, err
	}
	return s.repo.ListBudgets(ctx, tenantID, period)
}

// budgetCategoryOrder keeps the view stable regardless of which lines exist.
var budgetCategoryOrder = []string{BudgetDriverSalary, BudgetFuel, BudgetMaintenance, BudgetKharcha, BudgetOther}

// BudgetView joins budgets with their actuals for the period.
func (s *Service) BudgetView(ctx context.Context, tenantID, period string) (*BudgetView, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, err
	}
	if err := ValidatePeriod(period); err != nil {
		return nil, err
	}
	budgets, err := s.repo.ListBudgets(ctx, tenantID, period)
	if err != nil {
		return nil, err
	}
	actuals, err := s.repo.BudgetActuals(ctx, tenantID, period)
	if err != nil {
		return nil, err
	}
	byCategory := make(map[string]float64, len(budgets))
	for _, b := range budgets {
		byCategory[b.Category] = b.Amount
	}
	view := &BudgetView{TenantID: tenantID, Period: period}
	for _, cat := range budgetCategoryOrder {
		budget, actual := byCategory[cat], actuals[cat]
		if budget == 0 && actual == 0 {
			continue
		}
		line := BudgetLine{Category: cat, Budget: Round2(budget), Actual: Round2(actual)}
		line.Variance = Round2(line.Budget - line.Actual)
		line.Over = line.Actual > line.Budget
		view.Lines = append(view.Lines, line)
		view.TotalBudget += line.Budget
		view.TotalActual += line.Actual
	}
	view.TotalBudget = Round2(view.TotalBudget)
	view.TotalActual = Round2(view.TotalActual)
	return view, nil
}

// UpsertStructure stores the driver's (or tenant default, driverID "")
// salary structure.
func (s *Service) UpsertStructure(ctx context.Context, tenantID, driverID string, in SalaryStructureInput, createdBy string) (*SalaryStructure, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, err
	}
	if err := in.Validate(); err != nil {
		return nil, err
	}
	if driverID != "" {
		if _, err := s.repo.GetDriver(ctx, tenantID, driverID); err != nil {
			return nil, err
		}
	}
	st := &SalaryStructure{
		ID: "sst_" + uuid.NewString(), TenantID: tenantID, DriverID: driverID,
		BaseMonthly: Round2(in.BaseMonthly), PerDay: Round2(in.PerDay), PerKm: Round2(in.PerKm),
		Currency: "INR", EffectiveFrom: in.EffectiveFrom, IsActive: true, CreatedBy: createdBy,
	}
	if err := s.repo.UpsertStructure(ctx, st); err != nil {
		return nil, err
	}
	return s.repo.GetStructure(ctx, tenantID, driverID)
}

// EffectiveStructure returns the driver's structure or the tenant default.
func (s *Service) EffectiveStructure(ctx context.Context, tenantID, driverID string) (*SalaryStructure, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, err
	}
	return s.repo.GetEffectiveStructure(ctx, tenantID, driverID)
}

// CreateSalaryRun computes and persists the driver's monthly salary snapshot.
// It is idempotent on (tenant, driver, period): an existing run is returned.
func (s *Service) CreateSalaryRun(ctx context.Context, tenantID, driverID, period, createdBy string) (*SalaryRun, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, err
	}
	if err := ValidatePeriod(period); err != nil {
		return nil, err
	}
	driverName, err := s.repo.GetDriver(ctx, tenantID, driverID)
	if err != nil {
		return nil, err
	}
	if existing, err := s.repo.GetRunByDriverPeriod(ctx, tenantID, driverID, period); err == nil {
		return existing, nil
	} else if !errors.Is(err, ErrNotFound) {
		return nil, err
	}

	structure, err := s.repo.GetEffectiveStructure(ctx, tenantID, driverID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, fmt.Errorf("%w: no salary structure configured for driver or tenant default", ErrInvalidInput)
		}
		return nil, err
	}
	attendanceRows, err := s.repo.ListAttendance(ctx, tenantID, driverID, period)
	if err != nil {
		return nil, err
	}
	summary, err := SummarizeAttendance(attendanceRows, driverID, period)
	if err != nil {
		return nil, err
	}
	projections, err := s.repo.ListTripProjections(ctx, tenantID, driverID, period)
	if err != nil {
		return nil, err
	}
	adjustments, err := s.repo.ListAdjustments(ctx, tenantID, driverID, period)
	if err != nil {
		return nil, err
	}
	tripsheet := BuildTripsheet(driverID, period, projections, adjustments)
	advances, err := s.repo.SumOutstandingAdvances(ctx, tenantID, driverID, period)
	if err != nil {
		return nil, err
	}

	_, _, daysInMonth, err := ParsePeriod(period)
	if err != nil {
		return nil, err
	}
	calcInput := SalaryCalcInput{
		DriverID: driverID, DriverName: driverName, Period: period,
		Structure: *structure, Attendance: summary, Tripsheet: tripsheet,
		Advances: advances, DaysInMonth: daysInMonth,
	}
	calc := ComputeSalary(calcInput)
	payslipJSON, err := json.Marshal(calc.Payslip(calcInput))
	if err != nil {
		return nil, err
	}

	runID := "sal_" + uuid.NewString()
	run := &SalaryRun{
		ID: runID, TenantID: tenantID, DriverID: driverID, Period: period,
		StructureID: structure.ID, BaseAmount: calc.BaseAmount, PerDayAmount: calc.PerDayAmount,
		PerKmAmount: calc.PerKmAmount, DaysInMonth: calc.DaysInMonth, PayableDays: calc.PayableDays,
		TotalKm: calc.TotalKm, BonusAmount: calc.BonusAmount, PenaltiesDeducted: calc.PenaltiesDeducted,
		AdvancesDeducted: calc.AdvancesDeducted, GrossAmount: calc.GrossAmount,
		TotalDeductions: calc.TotalDeductions, NetAmount: calc.NetAmount,
		Status: SalaryDraft, CreatedBy: createdBy, PayslipJSON: string(payslipJSON),
	}
	lines := make([]SalaryLine, 0, len(calc.Lines))
	for _, line := range calc.Lines {
		line.ID = "salln_" + uuid.NewString()
		line.TenantID = tenantID
		line.RunID = runID
		lines = append(lines, line)
	}
	if err := s.repo.CreateRun(ctx, run, lines); err != nil {
		// Lost a concurrent create race: the winner's run is authoritative.
		if existing, gerr := s.repo.GetRunByDriverPeriod(ctx, tenantID, driverID, period); gerr == nil {
			return existing, nil
		}
		return nil, err
	}
	return s.repo.GetRun(ctx, tenantID, runID)
}

// ListSalaryRuns lists runs, optionally filtered by period/status.
func (s *Service) ListSalaryRuns(ctx context.Context, tenantID, period, status string) ([]SalaryRun, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, err
	}
	if period != "" {
		if err := ValidatePeriod(period); err != nil {
			return nil, err
		}
	}
	return s.repo.ListRuns(ctx, tenantID, period, status)
}

// GetSalaryRun returns one run (tenant-scoped, ErrNotFound across tenants).
func (s *Service) GetSalaryRun(ctx context.Context, tenantID, runID string) (*SalaryRun, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, err
	}
	return s.repo.GetRun(ctx, tenantID, runID)
}

// SubmitSalaryRun moves draft -> pending_approval.
func (s *Service) SubmitSalaryRun(ctx context.Context, tenantID, runID string) (*SalaryRun, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, err
	}
	run, err := s.repo.GetRun(ctx, tenantID, runID)
	if err != nil {
		return nil, err
	}
	switch run.Status {
	case SalaryPendingApproval, SalaryApproved, SalaryPaid:
		return run, nil
	case SalaryDraft:
	default:
		return nil, fmt.Errorf("%w: cannot submit a %s run", ErrIllegalTransition, run.Status)
	}
	if _, err := s.repo.SubmitRun(ctx, tenantID, runID); err != nil {
		return nil, err
	}
	return s.repo.GetRun(ctx, tenantID, runID)
}

// ApproveSalaryRun is the checker step: the approver must differ from the
// creator, then the net salary is credited to the driver ledger once and paid
// through the shared payout rail under the deterministic key "salary:<runID>".
// A retry after a rail failure converges on the same ledger credit and payout.
func (s *Service) ApproveSalaryRun(ctx context.Context, tenantID, runID, approverID string) (*SalaryRun, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, err
	}
	run, err := s.repo.GetRun(ctx, tenantID, runID)
	if err != nil {
		return nil, err
	}
	switch run.Status {
	case SalaryApproved, SalaryPaid:
		// Retry path: the approval committed but the payout may not have.
		if run.PayoutInstructionID == "" && run.Status == SalaryApproved {
			if err := s.postSalaryPayout(ctx, run); err != nil {
				return run, err
			}
			return s.repo.GetRun(ctx, tenantID, runID)
		}
		return run, nil
	case SalaryPendingApproval:
	default:
		return nil, fmt.Errorf("%w: cannot approve a %s run", ErrIllegalTransition, run.Status)
	}
	if run.CreatedBy == approverID {
		return nil, ErrMakerChecker
	}
	changed, err := s.repo.ApproveRun(ctx, tenantID, runID, approverID)
	if err != nil {
		return nil, err
	}
	if !changed {
		// A concurrent decision won; report its outcome.
		return s.repo.GetRun(ctx, tenantID, runID)
	}
	run.Status = SalaryApproved
	if err := s.postSalaryPayout(ctx, run); err != nil {
		// Keep the approval: the payout is retryable under the same key.
		return run, err
	}
	return s.repo.GetRun(ctx, tenantID, runID)
}

// postSalaryPayout performs the one-time ledger credit and the idempotent rail
// payout. It never creates a second payout path: the wallet debit, provider
// dispatch and compensation live in SettlementAppService.InitiatePayout.
func (s *Service) postSalaryPayout(ctx context.Context, run *SalaryRun) error {
	if run.NetAmount <= 0 {
		return nil
	}
	if s.payout == nil || s.ledger == nil {
		return settlementApp.ErrPayoutRailDisabled
	}
	types, err := s.ledger.ListLedgerEntryTypes(ctx, run.TenantID, "salary", run.ID)
	if err != nil {
		return fmt.Errorf("check salary ledger credit: %w", err)
	}
	if len(types) == 0 {
		if err := s.ledger.AppendLedgerEntry(ctx, run.TenantID, &settlementDomain.LedgerEntry{
			ID:            "led_" + uuid.NewString(),
			TenantID:      run.TenantID,
			DriverID:      run.DriverID,
			EntryType:     settlementDomain.EntryBonus,
			Amount:        run.NetAmount,
			Currency:      "INR",
			ReferenceType: "salary",
			ReferenceID:   run.ID,
			Description:   fmt.Sprintf("Salary %s for driver %s", run.Period, run.DriverID),
		}); err != nil {
			return fmt.Errorf("credit salary ledger: %w", err)
		}
	}
	resp, err := s.payout.InitiatePayout(ctx, run.TenantID, run.DriverID, settlementApp.InitiatePayoutRequest{
		IdempotencyKey: "salary:" + run.ID,
		Amount:         run.NetAmount,
	})
	if err != nil {
		return err
	}
	if resp == nil || resp.PayoutID == "" {
		return errors.New("payout rail returned no payout id")
	}
	if err := s.repo.SetRunPayout(ctx, run.TenantID, run.ID, resp.PayoutID); err != nil {
		return err
	}
	run.PayoutInstructionID = resp.PayoutID
	return nil
}

// RejectSalaryRun is the checker's veto (also maker-checker guarded).
func (s *Service) RejectSalaryRun(ctx context.Context, tenantID, runID, approverID, reason string) (*SalaryRun, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, err
	}
	run, err := s.repo.GetRun(ctx, tenantID, runID)
	if err != nil {
		return nil, err
	}
	if run.Status == SalaryRejected {
		return run, nil
	}
	if run.Status != SalaryPendingApproval {
		return nil, fmt.Errorf("%w: cannot reject a %s run", ErrIllegalTransition, run.Status)
	}
	if run.CreatedBy == approverID {
		return nil, ErrMakerChecker
	}
	if _, err := s.repo.RejectRun(ctx, tenantID, runID, approverID, reason); err != nil {
		return nil, err
	}
	return s.repo.GetRun(ctx, tenantID, runID)
}

// MarkSalaryRunPaid closes an approved run once the rail settled it.
func (s *Service) MarkSalaryRunPaid(ctx context.Context, tenantID, runID string) (*SalaryRun, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, err
	}
	run, err := s.repo.GetRun(ctx, tenantID, runID)
	if err != nil {
		return nil, err
	}
	if run.Status == SalaryPaid {
		return run, nil
	}
	if run.Status != SalaryApproved {
		return nil, fmt.Errorf("%w: cannot mark a %s run paid", ErrIllegalTransition, run.Status)
	}
	if _, err := s.repo.MarkRunPaid(ctx, tenantID, runID); err != nil {
		return nil, err
	}
	return s.repo.GetRun(ctx, tenantID, runID)
}

// Drivers lists driver options for the payroll UI.
func (s *Service) Drivers(ctx context.Context, tenantID string) ([]DriverRef, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, err
	}
	return s.repo.ListDrivers(ctx, tenantID)
}

// nowUTC is the default period helper for handlers that omit a period.
func nowUTC() time.Time { return time.Now().UTC() }

// DefaultPeriod returns the current month key.
func DefaultPeriod() string { return nowUTC().Format(PeriodLayout) }

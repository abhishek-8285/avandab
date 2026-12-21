package payroll

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"

	"transport-app/internal/secure"
	settlementApp "transport-app/internal/settlement/application"
	settlementSQL "transport-app/internal/settlement/infrastructure/persistence/sql"
	"transport-app/internal/settlement/payout"
)

// newPayrollTestDB applies the whole migration chain on a fresh in-memory
// SQLite database, so payroll tables, the settlement rail and its ledger all
// exist together.
func newPayrollTestDB(t *testing.T) *sql.DB {
	t.Helper()
	name := fmt.Sprintf("payroll_%s_%d", strings.ReplaceAll(t.Name(), "/", "_"), time.Now().UnixNano())
	db, err := sql.Open("sqlite", "file:"+name+"?mode=memory&cache=shared&_pragma=journal_mode(WAL)")
	require.NoError(t, err)
	require.NoError(t, goose.SetDialect("sqlite"))
	require.NoError(t, goose.Up(db, "../../db/migrations"))
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func seedPayrollDriver(t *testing.T, db *sql.DB, tenantID, driverID, first, last string) {
	t.Helper()
	_, err := db.Exec(`INSERT OR IGNORE INTO tenants (id, name) VALUES (?, ?)`, tenantID, "Tenant "+tenantID)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO drivers (id, driver_id, first_name, last_name, phone, tenant_id, status)
		VALUES (?, ?, ?, ?, '9000000000', ?, 'available')`,
		driverID, "DRV-"+tenantID+"-"+driverID, first, last, tenantID)
	require.NoError(t, err)
}

func seedPayrollRoute(t *testing.T, db *sql.DB, routeID string, distance float64) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO routes (id, source, destination, distance, estimated_hours, standard_fare, tenant_id)
		VALUES (?, 'A', 'B', ?, 2, 1000, '1')`, routeID, distance)
	require.NoError(t, err)
}

func seedPayrollTrip(t *testing.T, db *sql.DB, tenantID, driverID, tripID, number, departure string, startOdo, closeOdo interface{}) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO trips (id, trip_number, route_id, driver_id, tenant_id, departure_time, status, start_odometer, close_odometer)
		VALUES (?, ?, 'rt-1', ?, ?, ?, 'completed', ?, ?)`,
		tripID, number, driverID, tenantID, departure, startOdo, closeOdo)
	require.NoError(t, err)
}

// payrollFakeProvider is the payout seam fake: it never moves money and always
// reports processing.
type payrollFakeProvider struct {
	calls int
}

func (f *payrollFakeProvider) CreatePayout(_ context.Context, req payout.CreateRequest) (*payout.CreateResult, error) {
	f.calls++
	return &payout.CreateResult{ProviderPayoutID: "prov_" + req.PayoutID, Status: payout.StatusProcessing}, nil
}

func (f *payrollFakeProvider) VerifyBankAccount(_ context.Context, _ payout.VerifyRequest) (*payout.VerifyResult, error) {
	return &payout.VerifyResult{FundAccountID: "fa_test", Status: "created"}, nil
}

// newPayrollServiceWithRail wires the real settlement payout rail (fake
// provider) so salary approval exercises the shared payout path.
func newPayrollServiceWithRail(t *testing.T, db *sql.DB) (*Service, *settlementApp.SettlementAppService, *payrollFakeProvider) {
	t.Helper()
	t.Setenv("PAYOUT_ENCRYPTION_KEY", "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	ledger := settlementSQL.NewSQLSettlementRepository(db)
	payoutSvc := settlementApp.NewSettlementAppService(ledger, "secret", 100)
	provider := &payrollFakeProvider{}
	payoutSvc.SetPayoutProvider(provider)
	payoutSvc.SetPayoutRailEnabled(true)
	return NewService(NewRepository(db), payoutSvc, ledger), payoutSvc, provider
}

func seedPayrollPayoutAccount(t *testing.T, db *sql.DB, tenantID, driverID string) {
	t.Helper()
	t.Setenv("PAYOUT_ENCRYPTION_KEY", "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	enc, err := secure.EncryptAccountNumber("001122334455")
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO driver_payout_accounts
		(id, tenant_id, driver_id, account_holder_name, account_number_encrypted, account_number_masked, ifsc_code, bank_name, is_primary, verification_status)
		VALUES ('pa-1', ?, ?, 'Driver One', ?, 'XXXX4455', 'HDFC0000001', 'HDFC', 1, 'verified')`, tenantID, driverID, enc)
	require.NoError(t, err)
}

func TestPayrollAttendanceUniqueness(t *testing.T) {
	db := newPayrollTestDB(t)
	seedPayrollDriver(t, db, "1", "drv-1", "Asha", "Rao")
	svc := NewService(NewRepository(db), nil, nil)
	ctx := context.Background()

	first, err := svc.MarkAttendance(ctx, "1", Attendance{DriverID: "drv-1", Date: "2026-01-05", Status: AttendancePresent, RecordedBy: "u-1"})
	require.NoError(t, err)
	second, err := svc.MarkAttendance(ctx, "1", Attendance{DriverID: "drv-1", Date: "2026-01-05", Status: AttendanceHalfDay, Source: AttendanceSourceApp, RecordedBy: "u-1"})
	require.NoError(t, err)

	assert.Equal(t, first.ID, second.ID, "the unique key upserts the same row instead of duplicating")
	assert.Equal(t, AttendanceHalfDay, second.Status)
	var count int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM driver_attendance WHERE tenant_id = '1' AND driver_id = 'drv-1'`).Scan(&count))
	assert.Equal(t, 1, count)

	rows, summary, err := svc.Attendance(ctx, "1", "drv-1", "2026-01")
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.True(t, summary.Recorded)
	assert.Equal(t, 1, summary.HalfDay)
	assert.Equal(t, 30.5, summary.PayableDays, "half-day costs half a day; unmarked days stay payable")
	assert.Equal(t, 31, summary.DaysInMonth)
}

func TestPayrollTripsheetMath(t *testing.T) {
	db := newPayrollTestDB(t)
	seedPayrollDriver(t, db, "1", "drv-1", "Asha", "Rao")
	seedPayrollRoute(t, db, "rt-1", 80)
	svc := NewService(NewRepository(db), nil, nil)
	ctx := context.Background()

	// Two trips on the same day + one later day; the middle one has no
	// odometer readings so it falls back to the route distance.
	seedPayrollTrip(t, db, "1", "drv-1", "trip-1", "TR-1", "2026-01-03 08:00:00", 1000.0, 1120.0)
	seedPayrollTrip(t, db, "1", "drv-1", "trip-2", "TR-2", "2026-01-03 15:00:00", nil, nil)
	seedPayrollTrip(t, db, "1", "drv-1", "trip-3", "TR-3", "2026-01-10 09:00:00", 500.0, 540.0)
	// Another driver's trip must never leak into the tripsheet.
	seedPayrollDriver(t, db, "1", "drv-2", "Other", "Driver")
	seedPayrollTrip(t, db, "1", "drv-2", "trip-x", "TR-X", "2026-01-04 08:00:00", 0.0, 999.0)

	_, err := svc.AddTripsheetAdjustment(ctx, "1", "drv-1", "2026-01", "bonus", "Festival bonus", 500, "u-1")
	require.NoError(t, err)
	_, err = svc.AddTripsheetAdjustment(ctx, "1", "drv-1", "2026-01", "deduction", "Late POD", 200, "u-1")
	require.NoError(t, err)

	ts, err := svc.Tripsheet(ctx, "1", "drv-1", "2026-01")
	require.NoError(t, err)
	assert.Len(t, ts.Trips, 3)
	assert.Equal(t, 2, ts.DaysWorked, "two distinct trip dates")
	assert.Equal(t, 240.0, ts.TotalKm, "120 + 80 (route fallback) + 40")
	assert.Equal(t, 500.0, ts.BonusTotal)
	assert.Equal(t, 200.0, ts.DeductionTotal)
	assert.Len(t, ts.Adjustments, 2)
}

func TestPayrollSalaryComputation(t *testing.T) {
	structure := SalaryStructure{BaseMonthly: 30000, PerDay: 500, PerKm: 10}
	tripsheet := &Tripsheet{
		TotalKm: 100, BonusTotal: 500, DeductionTotal: 200,
		Adjustments: []TripsheetAdjustment{
			{ID: "a1", Kind: "bonus", Amount: 500, Reason: "Festival bonus"},
			{ID: "a2", Kind: "deduction", Amount: 200, Reason: "Late POD"},
		},
	}

	t.Run("prorated by attendance", func(t *testing.T) {
		attendance := &AttendanceSummary{Recorded: true, PayableDays: 20.5, DaysInMonth: 30}
		res := ComputeSalary(SalaryCalcInput{
			DriverID: "drv-1", Period: "2026-06", Structure: structure,
			Attendance: attendance, Tripsheet: tripsheet, Advances: 1000, DaysInMonth: 30,
		})
		assert.Equal(t, 20500.0, res.BaseAmount, "30000 * 20.5/30")
		assert.Equal(t, 10250.0, res.PerDayAmount, "500 * 20.5")
		assert.Equal(t, 1000.0, res.PerKmAmount, "10 * 100")
		assert.Equal(t, 500.0, res.BonusAmount)
		assert.Equal(t, 200.0, res.PenaltiesDeducted)
		assert.Equal(t, 1000.0, res.AdvancesDeducted)
		assert.Equal(t, 32250.0, res.GrossAmount)
		assert.Equal(t, 1200.0, res.TotalDeductions)
		assert.Equal(t, 31050.0, res.NetAmount)
	})

	t.Run("no attendance assumes a full month", func(t *testing.T) {
		summary, err := SummarizeAttendance(nil, "drv-1", "2026-06")
		require.NoError(t, err)
		assert.False(t, summary.Recorded)
		res := ComputeSalary(SalaryCalcInput{
			Structure: SalaryStructure{BaseMonthly: 30000}, DaysInMonth: 30,
			Attendance: summary,
		})
		assert.Equal(t, 30.0, res.PayableDays)
		assert.Equal(t, 30000.0, res.BaseAmount)
	})

	t.Run("absence prorates the base", func(t *testing.T) {
		summary, err := SummarizeAttendance([]Attendance{
			{DriverID: "drv-1", Date: "2026-06-02", Status: AttendanceAbsent},
			{DriverID: "drv-1", Date: "2026-06-03", Status: AttendanceAbsent},
			{DriverID: "drv-1", Date: "2026-06-04", Status: AttendancePresent},
		}, "drv-1", "2026-06")
		require.NoError(t, err)
		assert.Equal(t, 28.0, summary.PayableDays)
		res := ComputeSalary(SalaryCalcInput{
			Structure: SalaryStructure{BaseMonthly: 30000}, DaysInMonth: 30,
			Attendance: summary,
		})
		assert.Equal(t, 28000.0, res.BaseAmount)
	})

	t.Run("net is floored at zero", func(t *testing.T) {
		res := ComputeSalary(SalaryCalcInput{
			Structure: SalaryStructure{PerDay: 100}, DaysInMonth: 30,
			Attendance: &AttendanceSummary{Recorded: true, PayableDays: 10},
			Advances:   5000,
		})
		assert.Equal(t, 0.0, res.NetAmount)
		assert.Equal(t, 1000.0, res.GrossAmount)
		assert.Equal(t, 5000.0, res.TotalDeductions)
	})

	t.Run("payslip lines balance", func(t *testing.T) {
		res := ComputeSalary(SalaryCalcInput{
			DriverID: "drv-1", Structure: structure, Tripsheet: tripsheet,
			Attendance: &AttendanceSummary{Recorded: true, PayableDays: 15}, DaysInMonth: 30,
		})
		var earnings, deductions float64
		for _, line := range res.Lines {
			if line.LineType == "earning" {
				earnings += line.Amount
			} else {
				deductions += line.Amount
			}
		}
		assert.Equal(t, res.GrossAmount, earnings)
		assert.Equal(t, -res.TotalDeductions, deductions)
	})
}

func TestPayrollSalaryRunMakerCheckerAndIdempotentPayout(t *testing.T) {
	db := newPayrollTestDB(t)
	seedPayrollDriver(t, db, "1", "drv-1", "Asha", "Rao")
	seedPayrollPayoutAccount(t, db, "1", "drv-1")
	svc, _, provider := newPayrollServiceWithRail(t, db)
	ctx := context.Background()

	_, err := svc.UpsertStructure(ctx, "1", "drv-1", SalaryStructureInput{BaseMonthly: 20000}, "u-admin")
	require.NoError(t, err)
	// Approved, unsettled advance for the period is deducted from the run.
	_, err = db.Exec(`INSERT INTO driver_advance_requests (id, tenant_id, driver_id, amount, status, requested_at)
		VALUES ('adv-1', '1', 'drv-1', 500, 'approved', '2026-06-10 10:00:00')`)
	require.NoError(t, err)

	run, err := svc.CreateSalaryRun(ctx, "1", "drv-1", "2026-06", "maker")
	require.NoError(t, err)
	assert.Equal(t, SalaryDraft, run.Status)
	assert.Equal(t, 500.0, run.AdvancesDeducted)
	assert.Equal(t, 19500.0, run.NetAmount)

	// A second compute returns the same run (unique driver+period).
	again, err := svc.CreateSalaryRun(ctx, "1", "drv-1", "2026-06", "maker")
	require.NoError(t, err)
	assert.Equal(t, run.ID, again.ID)

	_, err = svc.SubmitSalaryRun(ctx, "1", run.ID)
	require.NoError(t, err)

	// Maker cannot approve their own run.
	_, err = svc.ApproveSalaryRun(ctx, "1", run.ID, "maker")
	assert.ErrorIs(t, err, ErrMakerChecker)

	approved, err := svc.ApproveSalaryRun(ctx, "1", run.ID, "checker")
	require.NoError(t, err)
	assert.Equal(t, SalaryApproved, approved.Status)
	require.NotEmpty(t, approved.PayoutInstructionID)

	// Idempotent: a second approve creates no second payout or ledger credit.
	_, err = svc.ApproveSalaryRun(ctx, "1", run.ID, "checker")
	require.NoError(t, err)
	assert.Equal(t, 1, provider.calls, "provider dispatched exactly once")

	var payouts, credits int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM payout_instructions WHERE tenant_id = '1' AND driver_id = 'drv-1'`).Scan(&payouts))
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM driver_ledger_entries WHERE tenant_id = '1' AND reference_type = 'salary' AND reference_id = ?`, run.ID).Scan(&credits))
	assert.Equal(t, 1, payouts)
	assert.Equal(t, 1, credits)

	// Reject path is maker-checker guarded too.
	run2, err := svc.CreateSalaryRun(ctx, "1", "drv-1", "2026-07", "maker")
	require.NoError(t, err)
	_, err = svc.SubmitSalaryRun(ctx, "1", run2.ID)
	require.NoError(t, err)
	_, err = svc.RejectSalaryRun(ctx, "1", run2.ID, "maker", "self")
	assert.ErrorIs(t, err, ErrMakerChecker)
	rejected, err := svc.RejectSalaryRun(ctx, "1", run2.ID, "checker", "wrong km")
	require.NoError(t, err)
	assert.Equal(t, SalaryRejected, rejected.Status)
	assert.Equal(t, "wrong km", rejected.RejectReason)
}

func TestPayrollBudgetActuals(t *testing.T) {
	db := newPayrollTestDB(t)
	seedPayrollDriver(t, db, "1", "drv-1", "Asha", "Rao")
	svc := NewService(NewRepository(db), nil, nil)
	ctx := context.Background()

	_, err := svc.UpsertBudget(ctx, "1", "2026-01", BudgetDriverSalary, 50000, "", "u-1")
	require.NoError(t, err)
	_, err = svc.UpsertBudget(ctx, "1", "2026-01", BudgetFuel, 10000, "", "u-1")
	require.NoError(t, err)
	// Same category upserts, never duplicates.
	_, err = svc.UpsertBudget(ctx, "1", "2026-01", BudgetFuel, 12000, "revised", "u-1")
	require.NoError(t, err)

	_, err = db.Exec(`INSERT INTO payroll_salary_runs (id, tenant_id, driver_id, period, net_amount, status)
		VALUES ('sal-x', '1', 'drv-1', '2026-01', 20000, 'approved')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO fuel_issues (id, tenant_id, fuel_station_id, vehicle_id, litres_issued, total_cost, issued_at)
		VALUES ('fi-1', '1', 'veh-1', 'veh-1', 50, 4000, '2026-01-12 10:00:00')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO work_orders (id, tenant_id, vehicle_id, title, cost_actual, status, closed_at)
		VALUES ('wo-1', '1', 'veh-1', 'Service', 3000, 'done', '2026-01-20 10:00:00')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO driver_expenses (id, driver_id, expense_type, amount, status, category, tenant_id, created_at)
		VALUES ('de-1', 'drv-1', 'toll', 100, 'approved', 'toll', '1', '2026-01-08 10:00:00')`)
	require.NoError(t, err)

	view, err := svc.BudgetView(ctx, "1", "2026-01")
	require.NoError(t, err)
	byCategory := map[string]BudgetLine{}
	for _, line := range view.Lines {
		byCategory[line.Category] = line
	}
	assert.Equal(t, 20000.0, byCategory[BudgetDriverSalary].Actual)
	assert.Equal(t, 30000.0, byCategory[BudgetDriverSalary].Variance)
	assert.Equal(t, 4000.0, byCategory[BudgetFuel].Actual)
	assert.Equal(t, 12000.0, byCategory[BudgetFuel].Budget)
	assert.Equal(t, 3000.0, byCategory[BudgetMaintenance].Actual)
	assert.True(t, byCategory[BudgetMaintenance].Over, "no budget but real spend is over")
	assert.Equal(t, 100.0, byCategory[BudgetKharcha].Actual)
	assert.Equal(t, 27100.0, view.TotalActual)
	assert.Equal(t, 62000.0, view.TotalBudget)
}

func TestPayrollTenantIsolation(t *testing.T) {
	db := newPayrollTestDB(t)
	seedPayrollDriver(t, db, "1", "drv-1", "Asha", "Rao")
	seedPayrollDriver(t, db, "2", "drv-2", "Bhim", "Das")
	svc := NewService(NewRepository(db), nil, nil)
	ctx := context.Background()

	_, err := svc.MarkAttendance(ctx, "1", Attendance{DriverID: "drv-1", Date: "2026-01-05", Status: AttendancePresent})
	require.NoError(t, err)
	_, err = svc.UpsertStructure(ctx, "1", "drv-1", SalaryStructureInput{BaseMonthly: 10000}, "u-1")
	require.NoError(t, err)
	run, err := svc.CreateSalaryRun(ctx, "1", "drv-1", "2026-01", "maker")
	require.NoError(t, err)

	// Tenant 2 can neither read tenant 1's rows nor address its driver.
	rows, _, err := svc.Attendance(ctx, "2", "drv-2", "2026-01")
	require.NoError(t, err)
	assert.Empty(t, rows)
	_, err = svc.GetSalaryRun(ctx, "2", run.ID)
	assert.ErrorIs(t, err, ErrNotFound)
	_, err = svc.ApproveSalaryRun(ctx, "2", run.ID, "checker")
	assert.ErrorIs(t, err, ErrNotFound)
	_, err = svc.CreateSalaryRun(ctx, "2", "drv-1", "2026-01", "maker")
	assert.ErrorIs(t, err, ErrNotFound)
	_, err = svc.MarkAttendance(ctx, "2", Attendance{DriverID: "drv-1", Date: "2026-01-06", Status: AttendancePresent})
	assert.ErrorIs(t, err, ErrNotFound)
	st, err := svc.EffectiveStructure(ctx, "2", "drv-1")
	assert.ErrorIs(t, err, ErrNotFound)
	assert.Nil(t, st)

	// Sanity: tenant 2's own driver works.
	_, err = svc.MarkAttendance(ctx, "2", Attendance{DriverID: "drv-2", Date: "2026-01-05", Status: AttendancePresent})
	require.NoError(t, err)

	// A ledger helper is not part of tenant 2's read: the run stays invisible.
	var leaked int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM payroll_salary_runs WHERE tenant_id = '2'`).Scan(&leaked))
	assert.Zero(t, leaked)
}

func TestPayrollEffectiveStructureFallback(t *testing.T) {
	db := newPayrollTestDB(t)
	seedPayrollDriver(t, db, "1", "drv-1", "Asha", "Rao")
	svc := NewService(NewRepository(db), nil, nil)
	ctx := context.Background()

	_, err := svc.UpsertStructure(ctx, "1", "", SalaryStructureInput{BaseMonthly: 12000}, "u-1")
	require.NoError(t, err)
	st, err := svc.EffectiveStructure(ctx, "1", "drv-1")
	require.NoError(t, err)
	assert.Equal(t, 12000.0, st.BaseMonthly, "tenant default applies when the driver has none")
	assert.Empty(t, st.DriverID)

	_, err = svc.UpsertStructure(ctx, "1", "drv-1", SalaryStructureInput{BaseMonthly: 20000}, "u-1")
	require.NoError(t, err)
	st, err = svc.EffectiveStructure(ctx, "1", "drv-1")
	require.NoError(t, err)
	assert.Equal(t, 20000.0, st.BaseMonthly, "driver structure overrides the default")
	assert.Equal(t, "drv-1", st.DriverID)
}

package db_test

import (
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

// TestMigration00243_DriverPayroll proves the payroll tables apply, enforce
// tenant + uniqueness guards, and roll back cleanly.
func TestMigration00243_DriverPayroll(t *testing.T) {
	name := fmt.Sprintf("test_mig_00243_%d", time.Now().UnixNano())
	db, err := sql.Open("sqlite", "file:"+name+"?mode=memory&cache=shared&_pragma=journal_mode(WAL)")
	require.NoError(t, err)
	defer db.Close()

	_ = goose.SetDialect("sqlite")
	require.NoError(t, goose.UpTo(db, "migrations", 243))

	// Tenant trigger rejects an unknown tenant (00103 convention).
	_, err = db.Exec(`INSERT INTO driver_attendance (id, tenant_id, driver_id, attendance_date, status)
		VALUES ('att-bad', 'no-such-tenant-241', 'drv-x', '2026-01-01', 'present')`)
	require.Error(t, err, "expected foreign key rejection from tenant trigger")

	_, err = db.Exec(`INSERT INTO tenants (id, name, slug) VALUES ('t-payroll', 'Payroll Co', 'payroll-co')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO drivers (id, driver_id, first_name, last_name, phone, tenant_id)
		VALUES ('drv-p241', 'DRV-P241', 'Asha', 'Rao', '9000000000', 't-payroll')`)
	require.NoError(t, err)

	_, err = db.Exec(`INSERT INTO driver_attendance (id, tenant_id, driver_id, attendance_date, status)
		VALUES ('att-1', 't-payroll', 'drv-p241', '2026-01-01', 'present')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO driver_attendance (id, tenant_id, driver_id, attendance_date, status)
		VALUES ('att-2', 't-payroll', 'drv-p241', '2026-01-01', 'absent')`)
	require.Error(t, err, "one attendance row per tenant+driver+date")

	_, err = db.Exec(`INSERT INTO payroll_salary_runs (id, tenant_id, driver_id, period)
		VALUES ('sal-1', 't-payroll', 'drv-p241', '2026-01')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO payroll_salary_runs (id, tenant_id, driver_id, period)
		VALUES ('sal-2', 't-payroll', 'drv-p241', '2026-01')`)
	require.Error(t, err, "one salary run per tenant+driver+period")

	_, err = db.Exec(`INSERT INTO payroll_budgets (id, tenant_id, period, category, amount)
		VALUES ('bud-1', 't-payroll', '2026-01', 'fuel', 1000)`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO payroll_budgets (id, tenant_id, period, category, amount)
		VALUES ('bud-2', 't-payroll', '2026-01', 'fuel', 2000)`)
	require.Error(t, err, "one budget per tenant+period+category")

	require.NoError(t, goose.DownTo(db, "migrations", 242))

	_, err = db.Exec(`SELECT COUNT(*) FROM driver_attendance`)
	require.Error(t, err, "expected driver_attendance gone after rollback")
	_, err = db.Exec(`SELECT COUNT(*) FROM payroll_salary_runs`)
	require.Error(t, err, "expected payroll_salary_runs gone after rollback")
}

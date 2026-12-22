package fota_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"

	"transport-app/internal/fota"
)

func openTestDB(t *testing.T) *sql.DB {
	t.Helper()
	name := fmt.Sprintf("test_fota_%s_%d", strings.ReplaceAll(t.Name(), "/", "_"), time.Now().UnixNano())
	db, err := sql.Open("sqlite", "file:"+name+"?mode=memory&cache=shared&_pragma=journal_mode(WAL)")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	migrationsDir := "../../db/migrations"
	if _, err := os.Stat(migrationsDir); os.IsNotExist(err) {
		for _, cand := range []string{"db/migrations", "../db/migrations", "../../db/migrations"} {
			if _, err := os.Stat(cand); err == nil {
				migrationsDir = cand
				break
			}
		}
	}
	goose.SetLogger(goose.NopLogger())
	require.NoError(t, goose.SetDialect("sqlite"))
	require.NoError(t, goose.Up(db, migrationsDir))
	_, err = db.Exec(`INSERT OR IGNORE INTO tenants (id, name, slug) VALUES
		('tenant-a', 'Tenant A', 'tenant-a'), ('tenant-b', 'Tenant B', 'tenant-b')`)
	require.NoError(t, err)
	return db
}

func mustExec(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	_, err := db.Exec(q, args...)
	require.NoError(t, err)
}

func seedVehicle(t *testing.T, db *sql.DB, id, tenant string) {
	t.Helper()
	mustExec(t, db, `INSERT INTO vehicles (id, registration_number, vehicle_number, vehicle_type, capacity,
		insurance_expiry, fitness_expiry, permit_expiry, tenant_id)
		VALUES ($1,$2,$2,'truck',1000,'2030-01-01','2030-01-01','2030-01-01',$3)`, id, "REG-"+id, tenant)
}

func seedDevice(t *testing.T, db *sql.DB, id, tenant, vehicle, model, status, fw string) {
	t.Helper()
	var v any
	if vehicle != "" {
		v = vehicle
	}
	mustExec(t, db, `INSERT INTO telemetry_devices (id, tenant_id, imei, device_model, status, vehicle_id, firmware_version)
		VALUES ($1,$2,$3,$4,$5,$6,$7)`, id, tenant, "IMEI-"+id, model, status, v, fw)
}

func count(t *testing.T, db *sql.DB, q string, args ...any) int {
	t.Helper()
	var n int
	require.NoError(t, db.QueryRow(q, args...).Scan(&n))
	return n
}

func setupCampaign(t *testing.T, db *sql.DB, svc *fota.Service, tenant, model, targetJSON string, rollout int) (fota.Release, fota.Campaign, fota.Job) {
	t.Helper()
	seedVehicle(t, db, "veh-1", tenant)
	seedDevice(t, db, "dev-ok", tenant, "veh-1", model, "active", "1.0.0")

	rel, err := svc.CreateRelease(context.Background(), fota.ReleaseInput{
		TenantID: tenant, DeviceModel: model, Version: "2.0.0",
		PackageURL: "https://fw.example/2.0.0.bin", ChecksumSHA256: strings.Repeat("a", 64),
	})
	require.NoError(t, err)
	rel, err = svc.PublishRelease(context.Background(), tenant, rel.ID)
	require.NoError(t, err)

	camp, err := svc.CreateCampaign(context.Background(), fota.CampaignInput{
		TenantID: tenant, Name: "rollout", ReleaseID: rel.ID, RolloutPercent: &rollout, TargetJSON: targetJSON,
	})
	require.NoError(t, err)
	_, created, err := svc.StartCampaign(context.Background(), tenant, camp.ID)
	require.NoError(t, err)
	require.Equal(t, 1, created)
	jobs, err := svc.ListCampaignJobs(context.Background(), tenant, camp.ID)
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	return rel, camp, jobs[0]
}

func TestJobStateMachine_HappyPathAndIllegalTransition(t *testing.T) {
	db := openTestDB(t)
	svc := fota.NewService(db)
	_, _, job := setupCampaign(t, db, svc, "tenant-a", "MODEL-X", "{}", 100)
	ctx := context.Background()

	// PENDING cannot jump straight to INSTALLING.
	_, err := svc.ReportProgress(ctx, fota.ProgressInput{
		TenantID: "tenant-a", DeviceID: "dev-ok", JobID: job.ID, Status: fota.JobInstalling,
	})
	require.ErrorIs(t, err, fota.ErrIllegalTransition)

	for _, step := range []struct {
		status string
		pct    int
	}{
		{fota.JobDownloading, 10}, {fota.JobReady, 50}, {fota.JobInstalling, 70},
		{fota.JobRebooting, 90}, {fota.JobSuccess, 100},
	} {
		got, err := svc.ReportProgress(ctx, fota.ProgressInput{
			TenantID: "tenant-a", DeviceID: "dev-ok", JobID: job.ID, Status: step.status, ProgressPct: step.pct,
		})
		require.NoError(t, err, step.status)
		assert.Equal(t, step.status, got.Status)
		assert.Equal(t, step.pct, got.ProgressPct)
	}

	_, err = svc.ReportProgress(ctx, fota.ProgressInput{
		TenantID: "tenant-a", DeviceID: "dev-ok", JobID: job.ID, Status: fota.JobReady,
	})
	require.ErrorIs(t, err, fota.ErrIllegalTransition)

	events, err := svc.ListJobEvents(ctx, "tenant-a", job.ID)
	require.NoError(t, err)
	assert.Len(t, events, 5) // one ledger row per status change
}

func TestOneJobPerCampaignDevice(t *testing.T) {
	db := openTestDB(t)
	svc := fota.NewService(db)
	_, camp, _ := setupCampaign(t, db, svc, "tenant-a", "MODEL-X", "{}", 100)
	created, err := svc.GenerateJobs(context.Background(), "tenant-a", camp.ID)
	require.NoError(t, err)
	assert.Equal(t, 0, created)
	assert.Equal(t, 1, count(t, db, `SELECT COUNT(*) FROM fota_update_jobs WHERE campaign_id = $1`, camp.ID))
}

func TestCampaignRolloutFilter(t *testing.T) {
	db := openTestDB(t)
	svc := fota.NewService(db)
	ctx := context.Background()
	seedVehicle(t, db, "veh-1", "tenant-a")
	seedVehicle(t, db, "veh-2", "tenant-a")
	seedVehicle(t, db, "veh-3", "tenant-a")
	seedDevice(t, db, "dev-active", "tenant-a", "veh-1", "MODEL-X", "active", "1.0.0")
	seedDevice(t, db, "dev-stock", "tenant-a", "veh-2", "MODEL-X", "inventory", "1.0.0")
	seedDevice(t, db, "dev-other-model", "tenant-a", "veh-3", "MODEL-Y", "active", "1.0.0")

	rel, err := svc.CreateRelease(ctx, fota.ReleaseInput{TenantID: "tenant-a", DeviceModel: "MODEL-X", Version: "2.0.0", ChecksumSHA256: "sum"})
	require.NoError(t, err)
	_, err = svc.PublishRelease(ctx, "tenant-a", rel.ID)
	require.NoError(t, err)

	pct := 100
	camp, err := svc.CreateCampaign(ctx, fota.CampaignInput{
		TenantID: "tenant-a", Name: "active-only", ReleaseID: rel.ID,
		RolloutPercent: &pct, TargetJSON: `{"status":"active"}`,
	})
	require.NoError(t, err)
	created, err := svc.GenerateJobs(ctx, "tenant-a", camp.ID)
	require.NoError(t, err)
	assert.Equal(t, 1, created, "status filter + model must exclude inventory and other model")

	// Rollout 0% targets nobody, deterministically.
	zero := 0
	campZero, err := svc.CreateCampaign(ctx, fota.CampaignInput{
		TenantID: "tenant-a", Name: "none", ReleaseID: rel.ID, RolloutPercent: &zero,
	})
	require.NoError(t, err)
	created, err = svc.GenerateJobs(ctx, "tenant-a", campZero.ID)
	require.NoError(t, err)
	assert.Equal(t, 0, created)

	// Partial rollout uses the deterministic bucket: 42 is inside 50%, 99 is not.
	fifty := 50
	bucketCamp, err := svc.CreateCampaign(ctx, fota.CampaignInput{
		TenantID: "tenant-a", Name: "half", ReleaseID: rel.ID, RolloutPercent: &fifty,
	})
	require.NoError(t, err)
	inside := fota.NewService(db, fota.Options{RolloutBucket: func(string, string) int { return 42 }})
	created, err = inside.GenerateJobs(ctx, "tenant-a", bucketCamp.ID)
	require.NoError(t, err)
	assert.Equal(t, 2, created)
	outside := fota.NewService(db, fota.Options{RolloutBucket: func(string, string) int { return 99 }})
	campHalf, err := svc.CreateCampaign(ctx, fota.CampaignInput{
		TenantID: "tenant-a", Name: "half-2", ReleaseID: rel.ID, RolloutPercent: &fifty,
	})
	require.NoError(t, err)
	created, err = outside.GenerateJobs(ctx, "tenant-a", campHalf.ID)
	require.NoError(t, err)
	assert.Equal(t, 0, created)
}

func TestTenantIsolation(t *testing.T) {
	db := openTestDB(t)
	svc := fota.NewService(db)
	ctx := context.Background()
	_, _, job := setupCampaign(t, db, svc, "tenant-a", "MODEL-X", "{}", 100)

	_, err := svc.GetJob(ctx, "tenant-b", job.ID)
	require.ErrorIs(t, err, fota.ErrNotFound)
	_, err = svc.ReportProgress(ctx, fota.ProgressInput{TenantID: "tenant-b", DeviceID: "dev-ok", JobID: job.ID, Status: fota.JobDownloading})
	require.ErrorIs(t, err, fota.ErrNotFound)
	_, err = svc.ListJobEvents(ctx, "tenant-b", job.ID)
	require.ErrorIs(t, err, fota.ErrNotFound)
	_, err = svc.GetRelease(ctx, "tenant-b", job.CampaignID)
	require.ErrorIs(t, err, fota.ErrNotFound)

	// A tenant-b campaign never enrolls tenant-a devices.
	rel, err := svc.CreateRelease(ctx, fota.ReleaseInput{TenantID: "tenant-b", DeviceModel: "MODEL-X", Version: "9.0.0", ChecksumSHA256: "sum"})
	require.NoError(t, err)
	pct := 100
	camp, err := svc.CreateCampaign(ctx, fota.CampaignInput{TenantID: "tenant-b", Name: "b", ReleaseID: rel.ID, RolloutPercent: &pct})
	require.NoError(t, err)
	created, err := svc.GenerateJobs(ctx, "tenant-b", camp.ID)
	require.NoError(t, err)
	assert.Equal(t, 0, created)
}

func TestRollbackTargetValidation(t *testing.T) {
	db := openTestDB(t)
	svc := fota.NewService(db)
	ctx := context.Background()
	_, _, job := setupCampaign(t, db, svc, "tenant-a", "MODEL-X", "{}", 100)

	// A published release for the same model is a valid target.
	_, err := svc.ReportProgress(ctx, fota.ProgressInput{TenantID: "tenant-a", DeviceID: "dev-ok", JobID: job.ID, Status: fota.JobDownloading})
	require.NoError(t, err)
	_, err = svc.ReportProgress(ctx, fota.ProgressInput{TenantID: "tenant-a", DeviceID: "dev-ok", JobID: job.ID, Status: fota.JobReady})
	require.NoError(t, err)
	_, err = svc.ReportProgress(ctx, fota.ProgressInput{TenantID: "tenant-a", DeviceID: "dev-ok", JobID: job.ID, Status: fota.JobInstalling})
	require.NoError(t, err)
	_, err = svc.ReportProgress(ctx, fota.ProgressInput{TenantID: "tenant-a", DeviceID: "dev-ok", JobID: job.ID, Status: fota.JobRebooting})
	require.NoError(t, err)

	_, err = svc.Rollback(ctx, "tenant-a", job.ID, "does-not-exist")
	require.ErrorIs(t, err, fota.ErrRollbackTarget)

	otherModel, err := svc.CreateRelease(ctx, fota.ReleaseInput{TenantID: "tenant-a", DeviceModel: "MODEL-Y", Version: "0.9.0", ChecksumSHA256: "sum"})
	require.NoError(t, err)
	_, err = svc.PublishRelease(ctx, "tenant-a", otherModel.ID)
	require.NoError(t, err)
	_, err = svc.Rollback(ctx, "tenant-a", job.ID, "0.9.0")
	require.ErrorIs(t, err, fota.ErrRollbackTarget)

	prev, err := svc.CreateRelease(ctx, fota.ReleaseInput{TenantID: "tenant-a", DeviceModel: "MODEL-X", Version: "1.0.0", ChecksumSHA256: "sum"})
	require.NoError(t, err)
	_, err = svc.PublishRelease(ctx, "tenant-a", prev.ID)
	require.NoError(t, err)
	rolled, err := svc.Rollback(ctx, "tenant-a", job.ID, "1.0.0")
	require.NoError(t, err)
	assert.Equal(t, fota.JobRolledBack, rolled.Status)
}

func TestReleaseChecksumRequired(t *testing.T) {
	db := openTestDB(t)
	svc := fota.NewService(db)
	_, err := svc.CreateRelease(context.Background(), fota.ReleaseInput{TenantID: "tenant-a", DeviceModel: "M", Version: "1"})
	require.True(t, errors.Is(err, fota.ErrChecksumRequired))
}

// A paused campaign or revoked release stops device fetches, and dispatch is a
// CAS: a stale concurrent fetch cannot increment attempts twice.
func TestDeviceFetchHonorsCampaignStateAndDispatchCAS(t *testing.T) {
	db := openTestDB(t)
	svc := fota.NewService(db)
	ctx := context.Background()
	_, camp, job := setupCampaign(t, db, svc, "tenant-a", "MODEL-X", "{}", 100)

	// Two fetches holding the same stale job: only one dispatch wins.
	repo := fota.NewRepository(db)
	ok, err := repo.RecordDispatch(ctx, job)
	require.NoError(t, err)
	assert.True(t, ok)
	ok, err = repo.RecordDispatch(ctx, job)
	require.NoError(t, err)
	assert.False(t, ok, "second dispatch of the same attempt must lose the CAS")
	assert.Equal(t, 1, count(t, db, `SELECT COUNT(*) FROM fota_job_events WHERE job_id = $1 AND event_type = 'DISPATCHED'`, job.ID))

	// Paused campaign: the device must not receive more jobs.
	_, err = svc.PauseCampaign(ctx, "tenant-a", camp.ID)
	require.NoError(t, err)
	jobs, err := svc.FetchJobsForDevice(ctx, "tenant-a", "dev-ok")
	require.NoError(t, err)
	assert.Empty(t, jobs)

	// Active campaign but revoked release: still nothing.
	mustExec(t, db, `UPDATE fota_campaigns SET status = 'ACTIVE' WHERE id = $1`, camp.ID)
	mustExec(t, db, `UPDATE firmware_releases SET status = 'REVOKED' WHERE id = (SELECT release_id FROM fota_campaigns WHERE id = $1)`, camp.ID)
	jobs, err = svc.FetchJobsForDevice(ctx, "tenant-a", "dev-ok")
	require.NoError(t, err)
	assert.Empty(t, jobs)
}

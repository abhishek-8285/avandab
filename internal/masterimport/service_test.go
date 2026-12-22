package masterimport

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const vehicleCSV = "Registration Number,Insurance Expiry,Fitness Expiry,Permit Expiry\nMH01AA1111,2030-01-01,2030-01-01,2030-01-01\nMH02BB2222,2030-01-01,2030-01-01,2030-01-01\n"

func vehicleTemplate(t *testing.T, svc *Service) *Template {
	t.Helper()
	tpl, err := svc.CreateTemplate(context.Background(), "1", "user-1", TemplateInput{
		Name:       "Fleet sheet",
		EntityType: EntityVehicle,
		ColumnMap: map[string]string{
			"Registration Number": "registration_number",
			"Insurance Expiry":    "insurance_expiry",
			"Fitness Expiry":      "fitness_expiry",
			"Permit Expiry":       "permit_expiry",
		},
	})
	require.NoError(t, err)
	return tpl
}

func TestService_UploadValidateCommitIdempotent(t *testing.T) {
	db := newTestDB(t)
	writer := &fakeMasterWriter{}
	svc := NewService(NewRepository(db), writer, testIDs())
	ctx := context.Background()
	tpl := vehicleTemplate(t, svc)

	job, err := svc.Upload(ctx, UploadInput{TenantID: "1", UserID: "u1", TemplateID: tpl.ID, FileName: "fleet.csv", Data: strings.NewReader(vehicleCSV)})
	require.NoError(t, err)
	assert.Equal(t, StatusValidating, job.Status)
	assert.Equal(t, 2, job.TotalRows)
	assert.Equal(t, 2, job.ValidRows)
	assert.Equal(t, 0, job.ErrorRows)

	done, err := svc.Commit(ctx, "1", job.ID)
	require.NoError(t, err)
	assert.Equal(t, StatusCompleted, done.Status)
	assert.Equal(t, 2, done.ImportedRows)
	assert.Equal(t, 2, writer.creates)
	assert.NotNil(t, done.FinishedAt)

	// Replaying commit is a no-op.
	again, err := svc.Commit(ctx, "1", job.ID)
	require.NoError(t, err)
	assert.Equal(t, StatusCompleted, again.Status)
	assert.Equal(t, 2, writer.creates)
}

func TestService_UploadRowErrors(t *testing.T) {
	db := newTestDB(t)
	svc := NewService(NewRepository(db), &fakeMasterWriter{}, testIDs())
	ctx := context.Background()
	tpl := vehicleTemplate(t, svc)

	bad := "Registration Number,Insurance Expiry,Fitness Expiry,Permit Expiry\nMH01AA1111,not-a-date,2030-01-01,2030-01-01\n"
	job, err := svc.Upload(ctx, UploadInput{TenantID: "1", TemplateID: tpl.ID, Data: strings.NewReader(bad)})
	require.NoError(t, err)
	assert.Equal(t, 1, job.ErrorRows)
	assert.Equal(t, 0, job.ValidRows)

	detail, err := svc.GetJobDetail(ctx, "1", job.ID)
	require.NoError(t, err)
	require.Len(t, detail.ErrorRows, 1)
	assert.Equal(t, "insurance_expiry", detail.ErrorRows[0].Errors[0].Field)
}

func TestService_IdempotencyKeyAndTenantIsolation(t *testing.T) {
	db := newTestDB(t)
	svc := NewService(NewRepository(db), &fakeMasterWriter{}, testIDs())
	ctx := context.Background()
	tpl := vehicleTemplate(t, svc)

	in := UploadInput{TenantID: "1", TemplateID: tpl.ID, IdempotencyKey: "upload-42", Data: strings.NewReader(vehicleCSV)}
	j1, err := svc.Upload(ctx, in)
	require.NoError(t, err)
	j2, err := svc.Upload(ctx, in)
	require.NoError(t, err)
	assert.Equal(t, j1.ID, j2.ID)

	jobs, err := svc.ListJobs(ctx, "1", 10, 0)
	require.NoError(t, err)
	assert.Len(t, jobs, 1)

	// Another tenant can never see the template or job.
	_, err = svc.GetTemplate(ctx, "2", tpl.ID)
	assert.True(t, errors.Is(err, ErrNotFound))
	_, err = svc.GetJobDetail(ctx, "2", j1.ID)
	assert.True(t, errors.Is(err, ErrNotFound))

	// Natural-key lookup is tenant-scoped too.
	_, err = db.Exec(`INSERT INTO vehicles (id, registration_number, vehicle_number, vehicle_type, capacity, fuel_type, insurance_expiry, fitness_expiry, permit_expiry, tenant_id)
		VALUES ('v-1','MH09XX9999','MH09XX9999','truck',1000,'diesel','2030-01-01','2030-01-01','2030-01-01','1')`)
	require.NoError(t, err)
	id, found, err := NewRepository(db).FindMasterID(ctx, "1", EntityVehicle, map[string]string{"registration_number": "mh09xx9999"})
	require.NoError(t, err)
	assert.True(t, found)
	assert.Equal(t, "v-1", id)
	_, found, err = NewRepository(db).FindMasterID(ctx, "2", EntityVehicle, map[string]string{"registration_number": "mh09xx9999"})
	require.NoError(t, err)
	assert.False(t, found)
}

func TestService_DedupeSkipAndUpdateMode(t *testing.T) {
	db := newTestDB(t)
	writer := &fakeMasterWriter{}
	svc := NewService(NewRepository(db), writer, testIDs())
	ctx := context.Background()
	tpl := vehicleTemplate(t, svc)

	_, err := db.Exec(`INSERT INTO vehicles (id, registration_number, vehicle_number, vehicle_type, capacity, fuel_type, insurance_expiry, fitness_expiry, permit_expiry, tenant_id)
		VALUES ('v-existing','MH01AA1111','MH01AA1111','truck',1000,'diesel','2030-01-01','2030-01-01','2030-01-01','1')`)
	require.NoError(t, err)

	job, err := svc.Upload(ctx, UploadInput{TenantID: "1", TemplateID: tpl.ID, Data: strings.NewReader(vehicleCSV)})
	require.NoError(t, err)
	done, err := svc.Commit(ctx, "1", job.ID)
	require.NoError(t, err)
	assert.Equal(t, 1, done.ImportedRows) // MH02 created
	assert.Equal(t, 1, writer.creates)

	detail, err := svc.GetJobDetail(ctx, "1", job.ID)
	require.NoError(t, err)
	skipped := 0
	for _, row := range detail.Rows {
		if row.Status == RowSkipped {
			skipped++
			assert.Equal(t, "v-existing", row.EntityID)
		}
	}
	assert.Equal(t, 1, skipped)

	// Update mode: the existing registration is updated instead of skipped.
	job2, err := svc.Upload(ctx, UploadInput{TenantID: "1", TemplateID: tpl.ID, IdempotencyKey: "second", Data: strings.NewReader(vehicleCSV)})
	require.NoError(t, err)
	_, err = svc.Revalidate(ctx, "1", job2.ID, tpl.ColumnMap, Options{UpdateMode: "update"})
	require.NoError(t, err)
	_, err = svc.Commit(ctx, "1", job2.ID)
	require.NoError(t, err)
	assert.Equal(t, 1, writer.updates)
}

func TestService_TemplateValidation(t *testing.T) {
	db := newTestDB(t)
	svc := NewService(NewRepository(db), nil, testIDs())
	ctx := context.Background()

	_, err := svc.CreateTemplate(ctx, "1", "u", TemplateInput{Name: "x", EntityType: "nope"})
	require.Error(t, err)
	_, err = svc.CreateTemplate(ctx, "1", "u", TemplateInput{Name: "x", EntityType: EntityVehicle, FileFormat: "xlsx"})
	assert.True(t, errors.Is(err, ErrUnsupported))
	_, err = svc.CreateTemplate(ctx, "1", "u", TemplateInput{Name: "x", EntityType: EntityVehicle, Options: Options{DateFormat: "nope"}})
	require.Error(t, err)
	_, err = svc.CreateTemplate(ctx, "1", "u", TemplateInput{Name: "x", EntityType: EntityVehicle, ColumnMap: map[string]string{"A": "bogus"}})
	require.Error(t, err)
}

func TestService_Cancel(t *testing.T) {
	db := newTestDB(t)
	svc := NewService(NewRepository(db), &fakeMasterWriter{}, testIDs())
	ctx := context.Background()
	tpl := vehicleTemplate(t, svc)
	job, err := svc.Upload(ctx, UploadInput{TenantID: "1", TemplateID: tpl.ID, Data: strings.NewReader(vehicleCSV)})
	require.NoError(t, err)

	cancelled, err := svc.Cancel(ctx, "1", job.ID)
	require.NoError(t, err)
	assert.Equal(t, StatusCancelled, cancelled.Status)
	_, err = svc.Commit(ctx, "1", job.ID)
	assert.True(t, errors.Is(err, ErrCancelled))
}

// Upload stages the job and its validated rows in one transaction: a separate
// row update after the job insert could leave a half-created job stuck.
func TestUpload_StagesJobAndRowsAtomically(t *testing.T) {
	db := newTestDB(t)
	repo := NewRepository(db)
	svc := NewService(repo, &fakeMasterWriter{}, testIDs())
	ctx := context.Background()
	tpl := vehicleTemplate(t, svc)

	// Any post-insert row update would abort here.
	_, err := db.Exec(`CREATE TRIGGER block_import_row_update BEFORE UPDATE ON import_rows
		BEGIN SELECT RAISE(ABORT, 'import_rows updates are not part of upload'); END`)
	require.NoError(t, err)

	job, err := svc.Upload(ctx, UploadInput{TenantID: "1", TemplateID: tpl.ID, Data: strings.NewReader(vehicleCSV)})
	require.NoError(t, err, "upload must not need a second write transaction")

	stored, err := repo.GetJob(ctx, "1", job.ID)
	require.NoError(t, err)
	assert.Equal(t, StatusValidating, stored.Status)

	rows, err := repo.ListRows(ctx, "1", job.ID, "", 0)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	for _, row := range rows {
		assert.Equal(t, RowValid, row.Status)
		assert.Contains(t, row.Normalized, "registration_number", "row state is staged with the job")
	}
}

// Cancel moves the job with the CAS, so a status change that won a race is
// reported instead of overwritten.
func TestCancel_TransitionIsCompareAndSet(t *testing.T) {
	db := newTestDB(t)
	repo := NewRepository(db)
	svc := NewService(repo, &fakeMasterWriter{}, testIDs())
	ctx := context.Background()
	tpl := vehicleTemplate(t, svc)
	job, err := svc.Upload(ctx, UploadInput{TenantID: "1", TemplateID: tpl.ID, Data: strings.NewReader(vehicleCSV)})
	require.NoError(t, err)

	started := nowUTC()
	ok, err := repo.TransitionJob(ctx, "1", job.ID, StatusValidating, StatusImporting, &started, nil)
	require.NoError(t, err)
	require.True(t, ok)

	// A cancel holding the stale 'validating' read must lose, not overwrite.
	ok, err = repo.TransitionJob(ctx, "1", job.ID, StatusValidating, StatusCancelled, nil, &started)
	require.NoError(t, err)
	assert.False(t, ok)

	latest, err := repo.GetJob(ctx, "1", job.ID)
	require.NoError(t, err)
	assert.Equal(t, StatusImporting, latest.Status)
}

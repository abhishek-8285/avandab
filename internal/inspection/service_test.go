package inspection

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

// newInspectionTestDB runs the real migrations so the 00194 partial unique
// index and the 00219 tenant triggers are part of every test.
func newInspectionTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", fmt.Sprintf("file:inspection_%d?mode=memory&cache=shared&_pragma=journal_mode(WAL)", time.Now().UnixNano()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	dir := "../../db/migrations"
	if _, err := os.Stat(dir); err != nil {
		dir = "db/migrations"
	}
	require.NoError(t, goose.SetDialect("sqlite"))
	require.NoError(t, goose.Up(db, dir))
	return db
}

func seedOrg(t *testing.T, db *sql.DB, tenantID string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO tenants (id, name, slug) VALUES (?, ?, ?)`, tenantID, tenantID, tenantID)
	require.NoError(t, err)
}

func seedVehicle(t *testing.T, db *sql.DB, tenantID, id, reg string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO vehicles
		(id, tenant_id, registration_number, vehicle_number, vehicle_type, capacity,
		 insurance_expiry, fitness_expiry, permit_expiry)
		VALUES (?, ?, ?, ?, 'truck', 15, date('now','+1 year'), date('now','+1 year'), date('now','+1 year'))`,
		id, tenantID, reg, reg)
	require.NoError(t, err)
}

func seedDriver(t *testing.T, db *sql.DB, tenantID, id string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO drivers
		(id, tenant_id, driver_id, first_name, last_name, phone, license_number, license_expiry)
		VALUES (?, ?, ?, 'Test', 'Driver', '9999999999', 'DL-TEST', date('now','+1 year'))`,
		id, tenantID, id)
	require.NoError(t, err)
}

func newTestService(t *testing.T) (*Service, *sql.DB) {
	t.Helper()
	db := newInspectionTestDB(t)
	return NewService(NewSQLRepository(db)), db
}

func seedTemplate(t *testing.T, svc *Service, tenantID string, items ...TemplateItemInput) *Template {
	t.Helper()
	tpl, err := svc.CreateTemplate(context.Background(), tenantID, "user-1", TemplateInput{
		Name:           "Pre-trip checklist",
		AssetClass:     "prime_mover",
		InspectionType: "pre_trip",
		Items:          items,
	})
	require.NoError(t, err)
	return tpl
}

func startRun(t *testing.T, svc *Service, tenantID, templateID, vehicleID, driverID string) *Inspection {
	t.Helper()
	insp, err := svc.StartInspection(context.Background(), tenantID, StartInput{
		TemplateID: templateID,
		VehicleID:  vehicleID,
		DriverID:   driverID,
	})
	require.NoError(t, err)
	return insp
}

func fullAnswers(insp *Inspection, passed bool) []ItemInput {
	out := make([]ItemInput, 0, len(insp.Items))
	for _, it := range insp.Items {
		a := ItemInput{ItemID: it.ID, Notes: "checked"}
		switch it.ItemType {
		case "pass_fail":
			a.Passed = boolPtr(passed)
		case "yes_no":
			a.Passed = boolPtr(passed)
		default:
			a.Answer = "ok"
		}
		out = append(out, a)
	}
	return out
}

// Driver/trip ids on a run must belong to the caller's tenant, mirroring the
// vehicle check; a bare FK would accept another tenant's id.
func TestStartInspection_RejectsForeignDriverAndTrip(t *testing.T) {
	svc, db := newTestService(t)
	ctx := context.Background()
	seedOrg(t, db, "tenant-A")
	seedOrg(t, db, "tenant-B")
	seedVehicle(t, db, "tenant-A", "veh-a", "REG-A")
	seedDriver(t, db, "tenant-A", "drv-a")
	seedDriver(t, db, "tenant-B", "drv-b")
	_, err := db.Exec(`INSERT INTO trips (id, trip_number, route_id, departure_time, status, tenant_id)
		VALUES ('trip-a','TR-A','r-1','2026-01-01 08:00:00','draft','tenant-A'),
		       ('trip-b','TR-B','r-1','2026-01-01 08:00:00','draft','tenant-B')`)
	require.NoError(t, err)
	tpl := seedTemplate(t, svc, "tenant-A", TemplateItemInput{Label: "Brakes", Mandatory: true})

	_, err = svc.StartInspection(ctx, "tenant-A", StartInput{TemplateID: tpl.ID, VehicleID: "veh-a", DriverID: "drv-b"})
	require.ErrorIs(t, err, ErrNotFound, "foreign driver")

	_, err = svc.StartInspection(ctx, "tenant-A", StartInput{TemplateID: tpl.ID, VehicleID: "veh-a", TripID: "trip-b"})
	require.ErrorIs(t, err, ErrNotFound, "foreign trip")

	insp, err := svc.StartInspection(ctx, "tenant-A", StartInput{TemplateID: tpl.ID, VehicleID: "veh-a", DriverID: "drv-a", TripID: "trip-a"})
	require.NoError(t, err)
	require.NotNil(t, insp.DriverID)
	require.NotNil(t, insp.TripID)
}

func TestTemplateVersioning_ImmutableOnceUsed(t *testing.T) {
	svc, db := newTestService(t)
	ctx := context.Background()
	seedOrg(t, db, "tenant-A")
	seedVehicle(t, db, "tenant-A", "veh-a", "REG-A")

	tpl := seedTemplate(t, svc, "tenant-A",
		TemplateItemInput{Label: "Brakes", Mandatory: true},
		TemplateItemInput{Label: "Lights", Mandatory: true},
	)
	assert.Equal(t, 1, tpl.Version)
	assert.True(t, tpl.Active)
	require.Len(t, tpl.Items, 2)

	startRun(t, svc, "tenant-A", tpl.ID, "veh-a", "")

	// Used template is immutable.
	_, err := svc.UpdateTemplate(ctx, "tenant-A", tpl.ID, TemplateInput{
		Name:  "Pre-trip checklist",
		Items: []TemplateItemInput{{Label: "Changed", Mandatory: true}},
	})
	require.ErrorIs(t, err, ErrTemplateInUse)

	// A new template with the same name becomes version 2 and the only active
	// template for the asset-class/type combination.
	v2, err := svc.CreateTemplate(ctx, "tenant-A", "user-1", TemplateInput{
		Name:           "Pre-trip checklist",
		AssetClass:     "prime_mover",
		InspectionType: "pre_trip",
		Items:          []TemplateItemInput{{Label: "Brakes", Mandatory: true}},
	})
	require.NoError(t, err)
	assert.Equal(t, 2, v2.Version)

	old, err := svc.GetTemplate(ctx, "tenant-A", tpl.ID)
	require.NoError(t, err)
	assert.False(t, old.Active, "previous version deactivated")

	active, err := svc.ListTemplates(ctx, "tenant-A", "prime_mover", "pre_trip", true)
	require.NoError(t, err)
	require.Len(t, active, 1)
	assert.Equal(t, v2.ID, active[0].ID)
}

func TestSubmit_MandatoryAndPhotoEnforcement(t *testing.T) {
	svc, db := newTestService(t)
	ctx := context.Background()
	seedOrg(t, db, "tenant-A")
	seedVehicle(t, db, "tenant-A", "veh-a", "REG-A")

	tpl := seedTemplate(t, svc, "tenant-A",
		TemplateItemInput{Label: "Brakes", Mandatory: true},
		TemplateItemInput{Label: "Tyre tread", ItemType: "photo", Mandatory: true, PhotoRequired: true},
		TemplateItemInput{Label: "Cleanliness", Mandatory: false},
	)
	insp := startRun(t, svc, "tenant-A", tpl.ID, "veh-a", "")

	// Unanswered mandatory items block submit (no signatures either).
	_, err := svc.Submit(ctx, "tenant-A", insp.ID, AnswersInput{
		InspectorSignatureURL: "/uploads/inspections/sig.png",
	})
	require.ErrorIs(t, err, ErrValidation)

	// Answer the mandatory pass/fail, but the photo-required item has no photo.
	brakeID := insp.Items[0].ID
	photoID := insp.Items[1].ID
	_, err = svc.SaveDraft(ctx, "tenant-A", insp.ID, AnswersInput{
		Answers: []ItemInput{{ItemID: brakeID, Passed: boolPtr(true)}},
	})
	require.NoError(t, err)
	_, err = svc.Submit(ctx, "tenant-A", insp.ID, AnswersInput{
		Answers: []ItemInput{
			{ItemID: brakeID, Passed: boolPtr(true)},
			{ItemID: photoID, Answer: "tread ok"},
		},
		InspectorSignatureURL: "/uploads/inspections/sig.png",
	})
	require.ErrorIs(t, err, ErrValidation)
	assert.Contains(t, err.Error(), "requires a photo")

	// Photo evidence satisfies the photo requirement.
	_, err = svc.AddMedia(ctx, "tenant-A", insp.ID, MediaInput{
		ItemID: photoID, FileURL: "/uploads/inspections/tread.jpg", MediaType: "photo",
	})
	require.NoError(t, err)

	// Signature is required at submit.
	_, err = svc.Submit(ctx, "tenant-A", insp.ID, AnswersInput{
		Answers: []ItemInput{
			{ItemID: brakeID, Passed: boolPtr(true)},
			{ItemID: photoID, Answer: "tread ok"},
		},
	})
	require.ErrorIs(t, err, ErrValidation)
	assert.Contains(t, err.Error(), "signature")

	done, err := svc.Submit(ctx, "tenant-A", insp.ID, AnswersInput{
		Answers: []ItemInput{
			{ItemID: brakeID, Passed: boolPtr(true)},
			{ItemID: photoID, Answer: "tread ok"},
		},
		InspectorSignatureURL: "/uploads/inspections/sig.png",
	})
	require.NoError(t, err)
	assert.Equal(t, "submitted", done.Status)
	require.NotNil(t, done.Result)
	assert.Equal(t, "pass", *done.Result)
}

func TestSubmit_DriverSignatureRequiredWhenDriverAssigned(t *testing.T) {
	svc, db := newTestService(t)
	ctx := context.Background()
	seedOrg(t, db, "tenant-A")
	seedVehicle(t, db, "tenant-A", "veh-a", "REG-A")
	seedDriver(t, db, "tenant-A", "drv-a")

	tpl := seedTemplate(t, svc, "tenant-A", TemplateItemInput{Label: "Brakes", Mandatory: true})
	insp := startRun(t, svc, "tenant-A", tpl.ID, "veh-a", "drv-a")
	answers := fullAnswers(insp, true)

	_, err := svc.Submit(ctx, "tenant-A", insp.ID, AnswersInput{
		Answers: answers, InspectorSignatureURL: "/sig/insp.png",
	})
	require.ErrorIs(t, err, ErrValidation)
	assert.Contains(t, err.Error(), "driver signature")

	_, err = svc.Submit(ctx, "tenant-A", insp.ID, AnswersInput{
		Answers: answers, InspectorSignatureURL: "/sig/insp.png", DriverSignatureURL: "/sig/driver.png",
	})
	require.NoError(t, err)
}

func TestSubmit_ResultComputation(t *testing.T) {
	svc, db := newTestService(t)
	ctx := context.Background()
	seedOrg(t, db, "tenant-A")
	seedVehicle(t, db, "tenant-A", "veh-a", "REG-A")

	tpl := seedTemplate(t, svc, "tenant-A",
		TemplateItemInput{Label: "Brakes", Mandatory: true, FailSeverity: "low"},
		TemplateItemInput{Label: "Horn", Mandatory: false, FailSeverity: "low"},
	)

	// Optional failure only → conditional.
	insp := startRun(t, svc, "tenant-A", tpl.ID, "veh-a", "")
	_, err := svc.Submit(ctx, "tenant-A", insp.ID, AnswersInput{
		Answers: []ItemInput{
			{ItemID: insp.Items[0].ID, Passed: boolPtr(true)},
			{ItemID: insp.Items[1].ID, Passed: boolPtr(false)},
		},
		InspectorSignatureURL: "/sig/insp.png",
	})
	require.NoError(t, err)

	second := startRun(t, svc, "tenant-A", tpl.ID, "veh-a", "")
	got, err := svc.Submit(ctx, "tenant-A", second.ID, AnswersInput{
		Answers: []ItemInput{
			{ItemID: second.Items[0].ID, Passed: boolPtr(false)},
			{ItemID: second.Items[1].ID, Passed: boolPtr(true)},
		},
		InspectorSignatureURL: "/sig/insp.png",
	})
	require.NoError(t, err)
	require.NotNil(t, got.Result)
	assert.Equal(t, "fail", *got.Result, "mandatory failure fails the run")
}

func TestSubmit_FailureWorkOrderAutoOpenAndDedupe(t *testing.T) {
	svc, db := newTestService(t)
	ctx := context.Background()
	seedOrg(t, db, "tenant-A")
	seedVehicle(t, db, "tenant-A", "veh-a", "REG-A")

	tpl := seedTemplate(t, svc, "tenant-A",
		TemplateItemInput{Label: "Brake pads", Mandatory: true, FailSeverity: "high"},
		TemplateItemInput{Label: "Mirror", Mandatory: false, FailSeverity: "critical"},
	)

	submitFail := func() *Inspection {
		insp := startRun(t, svc, "tenant-A", tpl.ID, "veh-a", "")
		done, err := svc.Submit(ctx, "tenant-A", insp.ID, AnswersInput{
			Answers: []ItemInput{
				{ItemID: insp.Items[0].ID, Passed: boolPtr(false)},
				{ItemID: insp.Items[1].ID, Passed: boolPtr(false)},
			},
			InspectorSignatureURL: "/sig/insp.png",
		})
		require.NoError(t, err)
		return done
	}

	first := submitFail()
	require.NotNil(t, first.Items[0].WorkOrderID)
	require.NotNil(t, first.Items[1].WorkOrderID)
	assert.Equal(t, *first.Items[0].WorkOrderID, *first.Items[1].WorkOrderID,
		"both failed high/critical items attach to one card")

	var woCount int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM work_orders WHERE tenant_id = 'tenant-A'`).Scan(&woCount))
	assert.Equal(t, 1, woCount)

	// Second failing inspection attaches to the same open card.
	second := submitFail()
	require.NotNil(t, second.Items[0].WorkOrderID)
	assert.Equal(t, *first.Items[0].WorkOrderID, *second.Items[0].WorkOrderID)
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM work_orders WHERE tenant_id = 'tenant-A'`).Scan(&woCount))
	assert.Equal(t, 1, woCount, "open card is reused, not duplicated")

	// Closing the card lets the next failure open a fresh one.
	_, err := db.Exec(`UPDATE work_orders SET status = 'done' WHERE id = ?`, *first.Items[0].WorkOrderID)
	require.NoError(t, err)
	third := submitFail()
	require.NotNil(t, third.Items[0].WorkOrderID)
	assert.NotEqual(t, *first.Items[0].WorkOrderID, *third.Items[0].WorkOrderID)
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM work_orders WHERE tenant_id = 'tenant-A'`).Scan(&woCount))
	assert.Equal(t, 2, woCount)
}

func TestTenantIsolation(t *testing.T) {
	svc, db := newTestService(t)
	ctx := context.Background()
	seedOrg(t, db, "tenant-A")
	seedOrg(t, db, "tenant-B")
	seedVehicle(t, db, "tenant-A", "veh-a", "REG-A")
	seedVehicle(t, db, "tenant-B", "veh-b", "REG-B")

	tpl := seedTemplate(t, svc, "tenant-A", TemplateItemInput{Label: "Brakes", Mandatory: true})
	insp := startRun(t, svc, "tenant-A", tpl.ID, "veh-a", "")

	_, err := svc.GetTemplate(ctx, "tenant-B", tpl.ID)
	require.ErrorIs(t, err, ErrNotFound)
	_, err = svc.GetInspection(ctx, "tenant-B", insp.ID)
	require.ErrorIs(t, err, ErrNotFound)
	list, total, err := svc.ListInspections(ctx, InspectionFilter{TenantID: "tenant-B"})
	require.NoError(t, err)
	assert.Empty(t, list)
	assert.Zero(t, total)

	// A tenant cannot open a run against another tenant's vehicle.
	_, err = svc.StartInspection(ctx, "tenant-A", StartInput{TemplateID: tpl.ID, VehicleID: "veh-b"})
	require.ErrorIs(t, err, ErrNotFound)

	// Media writes are guarded by the parent run's tenant.
	_, err = svc.AddMedia(ctx, "tenant-B", insp.ID, MediaInput{FileURL: "/x.jpg"})
	require.ErrorIs(t, err, ErrNotFound)
}

func TestReview_Lifecycle(t *testing.T) {
	svc, db := newTestService(t)
	ctx := context.Background()
	seedOrg(t, db, "tenant-A")
	seedVehicle(t, db, "tenant-A", "veh-a", "REG-A")
	tpl := seedTemplate(t, svc, "tenant-A", TemplateItemInput{Label: "Brakes", Mandatory: true})
	insp := startRun(t, svc, "tenant-A", tpl.ID, "veh-a", "")
	submitted, err := svc.Submit(ctx, "tenant-A", insp.ID, AnswersInput{
		Answers: fullAnswers(insp, true), InspectorSignatureURL: "/sig/insp.png",
	})
	require.NoError(t, err)

	reviewed, err := svc.Review(ctx, "tenant-A", submitted.ID, "user-9", true, "looks good")
	require.NoError(t, err)
	assert.Equal(t, "approved", reviewed.Status)
	require.NotNil(t, reviewed.ReviewedBy)
	assert.Equal(t, "user-9", *reviewed.ReviewedBy)

	_, err = svc.Review(ctx, "tenant-A", submitted.ID, "user-9", false, "again")
	require.ErrorIs(t, err, ErrInvalidState)
}

func TestTemplateValidation(t *testing.T) {
	svc, db := newTestService(t)
	seedOrg(t, db, "tenant-A")
	_, err := svc.CreateTemplate(context.Background(), "tenant-A", "u", TemplateInput{Name: "x"})
	require.ErrorIs(t, err, ErrValidation, "at least one item required")
	_, err = svc.CreateTemplate(context.Background(), "tenant-A", "u", TemplateInput{
		Name:       "x",
		AssetClass: "spaceship",
		Items:      []TemplateItemInput{{Label: "a"}},
	})
	require.ErrorIs(t, err, ErrValidation)
}

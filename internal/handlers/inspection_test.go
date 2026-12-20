package handlers

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/auth"
	"transport-app/internal/inspection"
	"transport-app/internal/shared"
)

func newInspectionHandlerApp(t *testing.T, db *sql.DB, authSrv auth.AuthorizationService) *App {
	t.Helper()
	app := newMaintHandlerApp(t, db, authSrv)
	app.Inspections = &InspectionHandlers{App: app}
	return app
}

func withInspectionSession(r *http.Request, userID, role, tenant string) *http.Request {
	ctx := context.WithValue(r.Context(), auth.ContextUser, &auth.SessionData{UserID: userID, Role: role})
	ctx = shared.ContextWithTenantID(ctx, shared.TenantID(tenant))
	return r.WithContext(ctx)
}

func seedInspectionOrg(t *testing.T, db *sql.DB, svc *inspection.Service, tenantID string) (*inspection.Template, *inspection.Inspection) {
	t.Helper()
	ctx := context.Background()
	_, err := db.Exec(`INSERT INTO tenants (id, name, slug) VALUES (?, ?, ?)`, tenantID, tenantID, tenantID)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO vehicles
		(id, tenant_id, registration_number, vehicle_number, vehicle_type, capacity,
		 insurance_expiry, fitness_expiry, permit_expiry)
		VALUES (?, ?, ?, ?, 'truck', 15, date('now','+1 year'), date('now','+1 year'), date('now','+1 year'))`,
		"veh-"+tenantID, tenantID, "REG-"+tenantID, "NUM-"+tenantID)
	require.NoError(t, err)
	tpl, err := svc.CreateTemplate(ctx, tenantID, "user-1", inspection.TemplateInput{
		Name:           "Pre-trip " + tenantID,
		AssetClass:     "prime_mover",
		InspectionType: "pre_trip",
		Items: []inspection.TemplateItemInput{
			{Label: "Brakes", Mandatory: true, FailSeverity: "high"},
			{Label: "Lights", Mandatory: false},
		},
	})
	require.NoError(t, err)
	insp, err := svc.StartInspection(ctx, tenantID, inspection.StartInput{
		TemplateID: tpl.ID, VehicleID: "veh-" + tenantID,
	})
	require.NoError(t, err)
	return tpl, insp
}

func TestInspectionWeb_RBAC(t *testing.T) {
	db := newMaintHandlerTestDB(t)

	allow := newInspectionHandlerApp(t, db, maintAllowAuthSvc{})
	r := chi.NewRouter()
	r.Route("/inspections", allow.Inspections.Routes)
	req := withInspectionSession(httptest.NewRequest(http.MethodGet, "/inspections", nil), "u1", "admin", "1")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code)

	deny := newInspectionHandlerApp(t, db, maintDenyAuthSvc{})
	r = chi.NewRouter()
	r.Route("/inspections", deny.Inspections.Routes)
	req = withInspectionSession(httptest.NewRequest(http.MethodGet, "/inspections", nil), "u1", "viewer", "1")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusForbidden, w.Code)
}

func TestInspectionAPI_CrossTenant404(t *testing.T) {
	db := newMaintHandlerTestDB(t)
	svc := inspection.NewService(inspection.NewSQLRepository(db))
	tpl, insp := seedInspectionOrg(t, db, svc, "tenant-A")
	_, err := db.Exec(`INSERT INTO tenants (id, name, slug) VALUES ('tenant-B','tenant-B','tenant-B')`)
	require.NoError(t, err)

	app := newInspectionHandlerApp(t, db, maintAllowAuthSvc{})
	r := chi.NewRouter()
	app.Inspections.RegisterAPIRoutes(r)

	// Own tenant sees the run and template.
	w := woAPIRequest(t, r, "GET", "/api/v1/inspections/"+insp.ID, "tenant-A", "")
	assert.Equal(t, http.StatusOK, w.Code)
	w = woAPIRequest(t, r, "GET", "/api/v1/inspection-templates/"+tpl.ID, "tenant-A", "")
	assert.Equal(t, http.StatusOK, w.Code)

	// Another tenant gets 404, never the row.
	w = woAPIRequest(t, r, "GET", "/api/v1/inspections/"+insp.ID, "tenant-B", "")
	assert.Equal(t, http.StatusNotFound, w.Code)
	w = woAPIRequest(t, r, "GET", "/api/v1/inspection-templates/"+tpl.ID, "tenant-B", "")
	assert.Equal(t, http.StatusNotFound, w.Code)
	w = woAPIRequest(t, r, "POST", "/api/v1/inspections", "tenant-B",
		`{"template_id":"`+tpl.ID+`","vehicle_id":"veh-tenant-A"}`)
	assert.Equal(t, http.StatusNotFound, w.Code)
	w = woAPIRequest(t, r, "POST", "/api/v1/inspections/"+insp.ID+"/submit", "tenant-B",
		`{"answers":[],"inspector_signature_url":"/sig.png"}`)
	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestInspectionAPI_Lifecycle(t *testing.T) {
	db := newMaintHandlerTestDB(t)
	seedInspectionOrg(t, db, inspection.NewService(inspection.NewSQLRepository(db)), "tenant-A")

	app := newInspectionHandlerApp(t, db, maintAllowAuthSvc{})
	r := chi.NewRouter()
	app.Inspections.RegisterAPIRoutes(r)

	// Create a template through the API.
	w := woAPIRequest(t, r, "POST", "/api/v1/inspection-templates", "tenant-A",
		`{"name":"API pre-trip","asset_class":"prime_mover","inspection_type":"pre_trip",
		  "items":[{"label":"Brakes","mandatory":true,"fail_severity":"high"},
		           {"label":"Horn","mandatory":false}]}`)
	require.Equal(t, http.StatusCreated, w.Code)
	var tpl inspection.Template
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &tpl))
	require.NotEmpty(t, tpl.ID)
	require.Len(t, tpl.Items, 2)

	// Start a run.
	w = woAPIRequest(t, r, "POST", "/api/v1/inspections", "tenant-A",
		`{"template_id":"`+tpl.ID+`","vehicle_id":"veh-tenant-A"}`)
	require.Equal(t, http.StatusCreated, w.Code)
	var insp inspection.Inspection
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &insp))
	require.Len(t, insp.Items, 2)

	// Missing mandatory answer → 400.
	w = woAPIRequest(t, r, "POST", "/api/v1/inspections/"+insp.ID+"/submit", "tenant-A",
		`{"answers":[],"inspector_signature_url":"/sig.png"}`)
	assert.Equal(t, http.StatusBadRequest, w.Code)

	// Complete and submit.
	body := `{"answers":[{"item_id":"` + insp.Items[0].ID + `","passed":true},
	                     {"item_id":"` + insp.Items[1].ID + `","passed":false}],
	          "inspector_signature_url":"/sig.png"}`
	w = woAPIRequest(t, r, "POST", "/api/v1/inspections/"+insp.ID+"/submit", "tenant-A", body)
	require.Equal(t, http.StatusOK, w.Code)
	var submitted inspection.Inspection
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &submitted))
	assert.Equal(t, "submitted", submitted.Status)
	require.NotNil(t, submitted.Result)
	assert.Equal(t, "conditional", *submitted.Result, "optional failure is conditional")

	// Review once, then a second decision is a conflict.
	w = woAPIRequest(t, r, "POST", "/api/v1/inspections/"+insp.ID+"/review", "tenant-A", `{"approve":true,"notes":"ok"}`)
	require.Equal(t, http.StatusOK, w.Code)
	w = woAPIRequest(t, r, "POST", "/api/v1/inspections/"+insp.ID+"/review", "tenant-A", `{"approve":false}`)
	assert.Equal(t, http.StatusConflict, w.Code)
}

func TestInspectionAPI_RBAC(t *testing.T) {
	db := newMaintHandlerTestDB(t)
	app := newInspectionHandlerApp(t, db, maintDenyAuthSvc{})
	r := chi.NewRouter()
	app.Inspections.RegisterAPIRoutes(r)
	w := woAPIRequest(t, r, "GET", "/api/v1/inspections", "1", "")
	assert.Equal(t, http.StatusForbidden, w.Code)
}

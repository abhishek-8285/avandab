package handlers

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/loadplan"
)

func seedOptimizerPlan(t *testing.T, app *App) string {
	t.Helper()
	svc := loadplan.NewService(app.DB)
	plan, err := svc.CreateFromTrip(t.Context(), "tenant-a", lpTripID, "u-writer")
	require.NoError(t, err)
	_, err = svc.AddItem(t.Context(), "tenant-a", plan.ID, loadplan.ItemInput{
		HandlingUnitCode: "HU-OPT-1", SourceType: loadplan.SourceManual,
		LengthMM: 1200, WidthMM: 800, HeightMM: 600, WeightKG: 300,
		Placement: loadplan.Placement{PositionXMM: 0, PositionYMM: 0, PositionZMM: 0},
	})
	require.NoError(t, err)
	_, err = svc.AddItem(t.Context(), "tenant-a", plan.ID, loadplan.ItemInput{
		HandlingUnitCode: "HU-OPT-2", SourceType: loadplan.SourceManual,
		LengthMM: 1000, WidthMM: 800, HeightMM: 500, WeightKG: 250,
		Placement: loadplan.Placement{PositionXMM: 1400, PositionYMM: 0, PositionZMM: 0},
	})
	require.NoError(t, err)
	return plan.ID
}

// TestFillRateHandlersPreviewApplyAndJSON exercises the optimizer endpoints:
// preview renders on the plan page, apply creates a new plan, JSON computes.
func TestFillRateHandlersPreviewApplyAndJSON(t *testing.T) {
	app, r := setupLoadPlanTestApp(t)
	planID := seedOptimizerPlan(t, app)

	form := url.Values{}
	form.Add("vehicle_ids", lpVehicleID)
	rec := lpForm(r, http.MethodPost, "/load-plans/"+planID+"/optimize", "tenant-a", "writer-user", form)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "Fill-rate optimizer")
	assert.Contains(t, rec.Body.String(), "Apply as new plan")

	var before int
	require.NoError(t, app.DB.QueryRow(`SELECT COUNT(*) FROM load_plans WHERE tenant_id = 'tenant-a'`).Scan(&before))
	form = url.Values{}
	form.Add("vehicle_ids", lpVehicleID)
	form.Add("vehicle_id", lpVehicleID)
	rec = lpForm(r, http.MethodPost, "/load-plans/"+planID+"/optimize/apply", "tenant-a", "writer-user", form)
	require.Equal(t, http.StatusSeeOther, rec.Code)
	assert.Contains(t, rec.Header().Get("Location"), "/load-plans/")

	var after int
	require.NoError(t, app.DB.QueryRow(`SELECT COUNT(*) FROM load_plans WHERE tenant_id = 'tenant-a'`).Scan(&after))
	assert.Equal(t, before+1, after, "apply creates a new plan through the normal service")

	var newPlanID string
	require.NoError(t, app.DB.QueryRow(`SELECT id FROM load_plans WHERE tenant_id = 'tenant-a' ORDER BY created_at DESC LIMIT 1`).Scan(&newPlanID))
	var items int
	require.NoError(t, app.DB.QueryRow(`SELECT COUNT(*) FROM load_plan_items WHERE load_plan_id = ?`, newPlanID).Scan(&items))
	assert.Equal(t, 2, items)

	body := `{"vehicles":[{"id":"v-api","bay_length_mm":2000,"bay_width_mm":1000,"bay_height_mm":1000,"max_payload_kg":800}],
		"candidates":[{"reference":"c1","length_mm":1000,"width_mm":800,"height_mm":500,"weight_kg":300},
		{"reference":"c2","length_mm":1000,"width_mm":800,"height_mm":500,"weight_kg":300}]}`
	rec = lpDo(r, http.MethodPost, "/load-plans/api/optimize", "tenant-a", "reader-user", "application/json", body)
	require.Equal(t, http.StatusOK, rec.Code)
	var res loadplan.OptimizeResult
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &res))
	require.Len(t, res.Vehicles, 1)
	assert.Equal(t, 2, len(res.Vehicles[0].Items))
}

// TestFillRateHandlersRBAC pins the reused trips permission gates.
func TestFillRateHandlersRBAC(t *testing.T) {
	app, r := setupLoadPlanTestApp(t)
	planID := seedOptimizerPlan(t, app)

	form := url.Values{}
	form.Add("vehicle_ids", lpVehicleID)
	assert.Equal(t, http.StatusForbidden,
		lpForm(r, http.MethodPost, "/load-plans/"+planID+"/optimize", "tenant-a", "viewer-user", form).Code,
		"viewer has no trips:read")
	assert.Equal(t, http.StatusForbidden,
		lpForm(r, http.MethodPost, "/load-plans/"+planID+"/optimize/apply", "tenant-a", "reader-user", form).Code,
		"apply needs trips:update")

	// Cross-tenant plan is a 404, never a 500 or a peek at tenant A.
	assert.Equal(t, http.StatusNotFound,
		lpForm(r, http.MethodPost, "/load-plans/"+planID+"/optimize", "tenant-b", "writer-user", form).Code)

	// JSON apply validates the body and stays behind trips:update.
	rec := lpDo(r, http.MethodPost, "/load-plans/api/optimize/apply", "tenant-a", "reader-user", "application/json", `{}`)
	assert.Equal(t, http.StatusForbidden, rec.Code)
}

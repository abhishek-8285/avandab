package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	alertsdomain "transport-app/internal/alerts/domain"
	"transport-app/internal/auth"
	ctapp "transport-app/internal/controltower/application"
	"transport-app/internal/controltower/domain"
	dispatchapp "transport-app/internal/dispatch/application"
	"transport-app/internal/shared"
)

// ── stubs ───────────────────────────────────────────────────────────────

type stubAuth struct{ allow map[string]bool }

func (s stubAuth) Can(_ string, resource, action string) bool { return s.allow[resource+":"+action] }
func (s stubAuth) Reload() error                              { return nil }
func (s stubAuth) AddRoleForUser(string, string) error        { return nil }
func (s stubAuth) DeleteRolesForUser(string) error            { return nil }

type stubTower struct {
	trips  []domain.ControlTowerTrip
	tenant shared.TenantID
	byID   map[string]domain.ControlTowerTrip
}

func (s *stubTower) GetTrips(context.Context, shared.TenantID, string) ([]domain.ControlTowerTrip, error) {
	return s.trips, nil
}

func (s *stubTower) GetTrip(_ context.Context, tenantID shared.TenantID, id string) (*domain.ControlTowerTrip, error) {
	if s.tenant != "" && tenantID != s.tenant {
		return nil, sql.ErrNoRows
	}
	if t, ok := s.byID[id]; ok {
		return &t, nil
	}
	return nil, sql.ErrNoRows
}

type stubDispatch struct{ calls int }

func (s *stubDispatch) AssignDriver(context.Context, dispatchapp.AssignDriverCommand) error {
	s.calls++
	return nil
}

func (s *stubDispatch) AssignVehicle(context.Context, dispatchapp.AssignVehicleCommand) error {
	s.calls++
	return nil
}

type stubAlerts struct{ ackOK bool }

func (s *stubAlerts) ListInbox(context.Context, string, string, int) ([]alertsdomain.Alert, error) {
	return nil, nil
}

func (s *stubAlerts) InboxAck(context.Context, string, string, string) (bool, error) {
	return s.ackOK, nil
}

func (s *stubAlerts) InboxSnooze(context.Context, string, string, string, time.Time) (bool, error) {
	return s.ackOK, nil
}

type stubApproval struct{ id string }

func (s *stubApproval) SubmitProposal(context.Context, string, string, json.RawMessage, string, string) (string, error) {
	return s.id, nil
}

// ── harness ─────────────────────────────────────────────────────────────

type harness struct {
	router   chi.Router
	auth     stubAuth
	tower    *stubTower
	dispatch *stubDispatch
	alerts   *stubAlerts
	svc      *ctapp.RecommendationService
}

func newHarness(t *testing.T, allow map[string]bool) *harness {
	t.Helper()
	eta := time.Now().UTC().Add(-10 * time.Minute)
	trip := domain.ControlTowerTrip{
		TripID: "trip-1", TripNumber: "TRIP-1", Status: "in_transit",
		Driver:      domain.DriverInfo{ID: "d1"},
		Vehicle:     domain.VehicleInfo{ID: "v1"},
		Telemetry:   domain.ControlTowerTelemetry{EtaMax: &eta, MarkerStatus: "running"},
		CurrentStop: &domain.ControlTowerStop{ID: "s1", Latitude: 28.6, Longitude: 77.1, Status: "pending"},
	}
	h := &harness{
		auth:     stubAuth{allow: allow},
		tower:    &stubTower{trips: []domain.ControlTowerTrip{trip}, tenant: "tenant-a", byID: map[string]domain.ControlTowerTrip{"trip-1": trip}},
		dispatch: &stubDispatch{},
		alerts:   &stubAlerts{ackOK: true},
	}
	h.svc = ctapp.NewRecommendationService(nil, h.tower).
		WithDispatch(h.dispatch).
		WithAlerts(h.alerts)

	handler := NewHandler(nil, h.auth).WithRecommendations(h.svc)
	h.router = chi.NewRouter()
	handler.Register(h.router)
	return h
}

func (h *harness) do(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		require.NoError(t, json.NewEncoder(&buf).Encode(body))
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	ctx := shared.ContextWithTenantID(req.Context(), "tenant-a")
	ctx = context.WithValue(ctx, auth.ContextUser, &auth.SessionData{UserID: "user-1", Role: "admin", Name: "Admin"})
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req.WithContext(ctx))
	return rec
}

// ── tests ───────────────────────────────────────────────────────────────

func TestControlTowerRecommendations_RequiresTripsRead(t *testing.T) {
	h := newHarness(t, map[string]bool{})
	rec := h.do(t, http.MethodGet, "/api/v1/control-tower/recommendations", nil)
	assert.Equal(t, http.StatusForbidden, rec.Code)
}

func TestControlTowerRecommendations_JSON(t *testing.T) {
	h := newHarness(t, map[string]bool{"trips:read": true})
	rec := h.do(t, http.MethodGet, "/api/v1/control-tower/recommendations", nil)
	require.Equal(t, http.StatusOK, rec.Code)
	var body struct {
		Recommendations []ctapp.Recommendation `json:"recommendations"`
		Count           int                    `json:"count"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Len(t, body.Recommendations, 1)
	assert.Equal(t, ctapp.RecKindDelayedTrip, body.Recommendations[0].Kind)
	assert.Equal(t, 1, body.Count)
	assert.Nil(t, body.Recommendations[0].AI, "AI must stay off unless requested and configured")
}

func TestControlTowerRecommendations_ApplyRequiresActionPermission(t *testing.T) {
	h := newHarness(t, map[string]bool{"trips:read": true})
	rec := h.do(t, http.MethodPost, "/api/v1/control-tower/recommendations/apply", map[string]any{
		"recommendation_id": "stuck_dispatch:trip-1:no_driver",
		"action":            ctapp.ActionAssignDriver,
		"trip_id":           "trip-1",
		"driver_id":         "d1",
	})
	assert.Equal(t, http.StatusForbidden, rec.Code)
	assert.Zero(t, h.dispatch.calls)
}

func TestControlTowerRecommendations_ApplyAssign(t *testing.T) {
	h := newHarness(t, map[string]bool{"trips:read": true, "trips:assign": true})
	rec := h.do(t, http.MethodPost, "/api/v1/control-tower/recommendations/apply", map[string]any{
		"recommendation_id": "stuck_dispatch:trip-1:no_driver",
		"kind":              ctapp.RecKindStuckDispatch,
		"action":            ctapp.ActionAssignDriver,
		"trip_id":           "trip-1",
		"driver_id":         "d1",
	})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, 1, h.dispatch.calls)
}

func TestControlTowerRecommendations_CrossTenantTripIs404(t *testing.T) {
	h := newHarness(t, map[string]bool{"trips:read": true, "trips:assign": true})
	rec := h.do(t, http.MethodPost, "/api/v1/control-tower/recommendations/apply", map[string]any{
		"recommendation_id": "x",
		"action":            ctapp.ActionAssignDriver,
		"trip_id":           "trip-from-another-tenant",
		"driver_id":         "d1",
	})
	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.Zero(t, h.dispatch.calls)
}

func TestControlTowerRecommendations_AlertActionRequiresAlertsUpdate(t *testing.T) {
	h := newHarness(t, map[string]bool{"trips:read": true, "trips:assign": true})
	rec := h.do(t, http.MethodPost, "/api/v1/control-tower/recommendations/apply", map[string]any{
		"recommendation_id": "critical_alert:alert-1",
		"action":            ctapp.ActionAckAlert,
		"alert_id":          "alert-1",
	})
	assert.Equal(t, http.StatusForbidden, rec.Code)

	h2 := newHarness(t, map[string]bool{"trips:read": true, "alerts:update": true})
	rec = h2.do(t, http.MethodPost, "/api/v1/control-tower/recommendations/apply", map[string]any{
		"recommendation_id": "critical_alert:alert-1",
		"action":            ctapp.ActionAckAlert,
		"alert_id":          "alert-1",
	})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
}

func TestControlTowerRecommendations_AIProposalFailClosedAndAccepted(t *testing.T) {
	h := newHarness(t, map[string]bool{"trips:read": true, "trips:assign": true})
	body := map[string]any{
		"recommendation_id": "stuck_dispatch:trip-1:no_driver",
		"kind":              ctapp.RecKindStuckDispatch,
		"tool":              ctapp.ActionAssignDriver,
		"args":              map[string]string{"trip_id": "trip-1", "driver_id": "d1"},
		"summary":           "Assign nearest driver",
	}
	rec := h.do(t, http.MethodPost, "/api/v1/control-tower/recommendations/ai-proposal", body)
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code, "no approval gate: fail closed")

	h.svc.WithApproval(&stubApproval{id: "act-9"})
	rec = h.do(t, http.MethodPost, "/api/v1/control-tower/recommendations/ai-proposal", body)
	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
	var res struct {
		Result ctapp.ApplyResult `json:"result"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &res))
	assert.Equal(t, "act-9", res.Result.ApprovalActionID)
	assert.Zero(t, h.dispatch.calls, "proposal is queued, never executed")
}

package pnl

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/auth"
	"transport-app/internal/shared"
)

type fakeAuth struct{ allowed map[string]bool }

func (f *fakeAuth) Can(userID, resource, action string) bool {
	return f.allowed[userID+":"+resource+":"+action]
}
func (f *fakeAuth) Reload() error                            { return nil }
func (f *fakeAuth) AddRoleForUser(userID, role string) error { return nil }
func (f *fakeAuth) DeleteRolesForUser(userID string) error   { return nil }

func pnlRequest(method, target, tenant, user, body string) *http.Request {
	var req *http.Request
	if body != "" {
		req = httptest.NewRequest(method, target, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	} else {
		req = httptest.NewRequest(method, target, nil)
	}
	ctx := shared.ContextWithTenantID(context.Background(), shared.TenantID(tenant))
	ctx = context.WithValue(ctx, auth.ContextUser, &auth.SessionData{UserID: user, Name: user})
	return req.WithContext(ctx)
}

func newRollupTestRouter(t *testing.T, allowed map[string]bool) (*chi.Mux, *RollupService, *AIService) {
	t.Helper()
	db := newRollupTestDB(t)
	seedRollupFleet(t, db)
	rollups := NewRollupService(db)
	ai := NewAIService(db, rollups)
	r := chi.NewRouter()
	RegisterRollupAIRoutes(r, rollups, ai, &fakeAuth{allowed: allowed})
	return r, rollups, ai
}

func TestPnLRollupRoutes_RBAC(t *testing.T) {
	r, _, _ := newRollupTestRouter(t, map[string]bool{
		"u-read:pnl:read":   true,
		"u-write:pnl:write": true,
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, pnlRequest(http.MethodGet, "/api/v1/pnl/rollups?dimension=route", "t1", "u-noperm", ""))
	assert.Equal(t, http.StatusForbidden, rec.Code)

	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, pnlRequest(http.MethodGet, "/api/v1/pnl/rollups?dimension=route", "t1", "u-read", ""))
	assert.Equal(t, http.StatusOK, rec.Code)

	// Read permission cannot rebuild the materialization.
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, pnlRequest(http.MethodPost, "/api/v1/pnl/rollups/refresh", "t1", "u-read",
		`{"from":"2026-01-01","to":"2026-01-31"}`))
	assert.Equal(t, http.StatusForbidden, rec.Code)

	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, pnlRequest(http.MethodPost, "/api/v1/pnl/rollups/refresh", "t1", "u-write",
		`{"from":"2026-01-01","to":"2026-01-31"}`))
	require.Equal(t, http.StatusOK, rec.Code)
	var res RefreshResult
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &res))
	assert.Equal(t, 2, res.RouteRows)
	assert.Equal(t, 2, res.VehicleRows)

	// The refreshed rows are now served by the indexed read.
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, pnlRequest(http.MethodGet, "/api/v1/pnl/rollups?dimension=vehicle&from=2026-01-01&to=2026-01-31", "t1", "u-read", ""))
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "MH-01-AA-1111")

	// Bad range is a 400, not a silent default.
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, pnlRequest(http.MethodGet, "/api/v1/pnl/rollups?from=2026-02-01&to=2026-01-01", "t1", "u-read", ""))
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestPnLRollupRoutes_AIReportRBACAndCrossTenant404(t *testing.T) {
	r, _, ai := newRollupTestRouter(t, map[string]bool{
		"u-read:pnl:read":   true,
		"u-write:pnl:write": true,
	})

	// Generation needs write.
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, pnlRequest(http.MethodPost, "/api/v1/pnl/ai-reports", "t1", "u-read",
		`{"from":"2026-01-01","to":"2026-01-31"}`))
	assert.Equal(t, http.StatusForbidden, rec.Code)

	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, pnlRequest(http.MethodPost, "/api/v1/pnl/ai-reports", "t1", "u-write",
		`{"from":"2026-01-01","to":"2026-01-31"}`))
	require.Equal(t, http.StatusCreated, rec.Code)
	var mine AIReport
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &mine))
	assert.True(t, mine.AISummaryUnavailable, "no LLM in tests: deterministic report only")

	// A report owned by another tenant is invisible, even to a writer.
	ctx := shared.ContextWithTenantID(context.Background(), shared.TenantID("t2"))
	theirs, err := ai.Generate(ctx, "t2", janInput(), "other")
	require.NoError(t, err)

	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, pnlRequest(http.MethodGet, "/api/v1/pnl/ai-reports/"+theirs.ID, "t1", "u-read", ""))
	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.NotContains(t, rec.Body.String(), theirs.ID)

	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, pnlRequest(http.MethodPost, "/api/v1/pnl/ai-reports/"+theirs.ID+"/approve", "t1", "u-write", `{}`))
	assert.Equal(t, http.StatusNotFound, rec.Code)

	// Own report approves once, then conflicts.
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, pnlRequest(http.MethodPost, "/api/v1/pnl/ai-reports/"+mine.ID+"/approve", "t1", "u-write", `{}`))
	require.Equal(t, http.StatusOK, rec.Code)
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, pnlRequest(http.MethodPost, "/api/v1/pnl/ai-reports/"+mine.ID+"/approve", "t1", "u-write", `{}`))
	assert.Equal(t, http.StatusConflict, rec.Code)
}

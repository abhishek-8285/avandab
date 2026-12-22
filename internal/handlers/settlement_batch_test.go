package handlers

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/auth"
	settlementApp "transport-app/internal/settlement/application"
	settlementDomain "transport-app/internal/settlement/domain"
	settlementSQL "transport-app/internal/settlement/infrastructure/persistence/sql"
	"transport-app/internal/shared"
)

// seedBatchDesk inserts one tenant-1 batch with one line for handler tests.
func seedBatchDesk(t *testing.T, db *sql.DB) {
	t.Helper()
	_, err := db.Exec(`
		INSERT OR IGNORE INTO tenants (id, name) VALUES ('1', 'Default'), ('2', 'Other');
		INSERT INTO settlement_batches (id, tenant_id, batch_number, provider, status, currency, total_minor, line_count, created_by, submitted_at, settled_at, created_at, updated_at)
		VALUES ('sbat-h1', '1', 'SB|drv-1|20260101|20260131', '', 'submitted', 'INR', 12345, 1, 'u-maker', NULL, NULL, datetime('now'), datetime('now'));
		INSERT INTO settlement_batch_lines (id, tenant_id, batch_id, payout_instruction_id, source_type, source_ref, description, amount_minor, currency, created_at)
		VALUES ('sbl-h1', '1', 'sbat-h1', NULL, 'other', 'driver_settlement:stl-1', 'Settlement stl-1', 12345, 'INR', datetime('now'));`)
	require.NoError(t, err)
}

// newBatchDeskRouter mounts the real settlement handler with a batch service
// on a tenant/session-injecting router.
func newBatchDeskRouter(t *testing.T, db *sql.DB, allowed map[string]bool, tenant string) *chi.Mux {
	t.Helper()
	authSvc := &mockAuthSvc{allowed: allowed}
	tmpl, err := parseTemplates(authSvc)
	require.NoError(t, err)
	app := &App{Templates: tmpl, AuthSrv: authSvc, DB: db}

	payoutSvc := settlementApp.NewSettlementAppService(settlementSQL.NewSQLSettlementRepository(db), "secret", 100)
	h := NewSettlementHandlers(app, nil, authSvc)
	h.SetBatchService(settlementApp.NewSettlementBatchService(settlementSQL.NewSQLSettlementBatchRepository(db), payoutSvc))

	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ctx := shared.ContextWithTenantID(req.Context(), shared.TenantID(tenant))
			ctx = context.WithValue(ctx, auth.ContextUser, &auth.SessionData{UserID: "u-1", Role: "admin"})
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	h.Mount(r)
	return r
}

func TestSettlementBatchHandler_RBACDeniedVsAllowed(t *testing.T) {
	db := newSettlementUITestDB(t)
	seedBatchDesk(t, db)

	t.Run("denied without settlements:read", func(t *testing.T) {
		r := newBatchDeskRouter(t, db, map[string]bool{}, "1")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", "/settlement-batches", nil))
		assert.Equal(t, http.StatusForbidden, w.Code)
	})

	t.Run("allowed with settlements:read", func(t *testing.T) {
		r := newBatchDeskRouter(t, db, map[string]bool{"u-1:settlements:read": true}, "1")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", "/settlement-batches", nil))
		assert.Equal(t, http.StatusOK, w.Code)
		assert.Contains(t, w.Body.String(), "Settlement Batches")
		assert.Contains(t, w.Body.String(), "SB|drv-1|20260101|20260131")
	})

	t.Run("approve denied without settlements:approve", func(t *testing.T) {
		r := newBatchDeskRouter(t, db, map[string]bool{"u-1:settlements:read": true}, "1")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("POST", "/settlement-batches/sbat-h1/approve", nil))
		assert.Equal(t, http.StatusForbidden, w.Code)
	})
}

// Bulk create needs settlements:write; bulk approve needs settlements:approve.
func TestSettlementBatchHandler_BulkRBAC(t *testing.T) {
	db := newSettlementUITestDB(t)
	body := `{"items":[{"payee_id":"drv-1","amount":250,"mode":"NEFT"}]}`

	t.Run("bulk create denied without settlements:write", func(t *testing.T) {
		r := newBatchDeskRouter(t, db, map[string]bool{}, "1")
		w := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/api/v1/settlement-batches/bulk", nil)
		r.ServeHTTP(w, req)
		assert.Equal(t, http.StatusForbidden, w.Code)
	})

	var batchID string
	t.Run("bulk create allowed with settlements:write", func(t *testing.T) {
		r := newBatchDeskRouter(t, db, map[string]bool{"u-1:settlements:write": true}, "1")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("POST", "/api/v1/settlement-batches/bulk", strings.NewReader(body)))
		require.Equal(t, http.StatusCreated, w.Code)
		var batch settlementDomain.SettlementBatch
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &batch))
		assert.True(t, settlementDomain.IsBulkBatchNumber(batch.BatchNumber))
		batchID = batch.ID
		// The desk user created it; a checker must be someone else.
		_, err := db.Exec(`UPDATE settlement_batches SET created_by = 'u-maker' WHERE id = ?`, batchID)
		require.NoError(t, err)
	})

	t.Run("bulk approve denied without settlements:approve", func(t *testing.T) {
		r := newBatchDeskRouter(t, db, map[string]bool{"u-1:settlements:read": true}, "1")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("POST", "/api/v1/settlement-batches/"+batchID+"/approve", nil))
		assert.Equal(t, http.StatusForbidden, w.Code)
	})

	t.Run("bulk approve allowed but rail disabled", func(t *testing.T) {
		r := newBatchDeskRouter(t, db, map[string]bool{"u-1:settlements:approve": true}, "1")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("POST", "/api/v1/settlement-batches/"+batchID+"/approve", nil))
		assert.Equal(t, http.StatusServiceUnavailable, w.Code, "permission must pass the gate; rail is the blocker")
	})
}

func TestSettlementBatchHandler_CrossTenantIs404(t *testing.T) {
	db := newSettlementUITestDB(t)
	seedBatchDesk(t, db)

	// The batch belongs to tenant 1; tenant 2 must get a 404, not the row.
	r := newBatchDeskRouter(t, db, map[string]bool{"u-1:settlements:read": true}, "2")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/settlement-batches/sbat-h1", nil))
	assert.Equal(t, http.StatusNotFound, w.Code)
	assert.NotContains(t, w.Body.String(), "driver_settlement:stl-1")

	wJSON := httptest.NewRecorder()
	r.ServeHTTP(wJSON, httptest.NewRequest("GET", "/api/v1/settlement-batches/sbat-h1", nil))
	assert.Equal(t, http.StatusNotFound, wJSON.Code)
}

func TestSettlementBatchHandler_JSONListAndDetail(t *testing.T) {
	db := newSettlementUITestDB(t)
	seedBatchDesk(t, db)
	r := newBatchDeskRouter(t, db, map[string]bool{"u-1:settlements:read": true}, "1")

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/settlement-batches", nil))
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `"count":1`)

	wDetail := httptest.NewRecorder()
	r.ServeHTTP(wDetail, httptest.NewRequest("GET", "/api/v1/settlement-batches/sbat-h1", nil))
	assert.Equal(t, http.StatusOK, wDetail.Code)
	assert.Contains(t, wDetail.Body.String(), "driver_settlement:stl-1")
}

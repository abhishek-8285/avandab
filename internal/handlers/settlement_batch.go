package handlers

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"transport-app/internal/httpx"
	settlementApp "transport-app/internal/settlement/application"
	settlementDomain "transport-app/internal/settlement/domain"
	"transport-app/internal/shared"
)

// Settlement batch desk. Reuses the settlement domain permissions seeded by
// 00051: settlements:read / settlements:write / settlements:approve.

func (h *SettlementHandlers) batchIdentity(r *http.Request) (tenantID, userID string, ok bool) {
	tenantID = string(shared.TenantIDFromContext(r.Context()))
	session, hasUser := h.getUserFromContext(r)
	if tenantID == "" || !hasUser || session == nil || session.UserID == "" {
		return "", "", false
	}
	return tenantID, session.UserID, true
}

func parseBatchPeriod(fromRaw, toRaw string) (time.Time, time.Time, error) {
	from, err := time.Parse("2006-01-02", fromRaw)
	if err != nil {
		return time.Time{}, time.Time{}, errors.New("from must be YYYY-MM-DD")
	}
	to, err := time.Parse("2006-01-02", toRaw)
	if err != nil {
		return time.Time{}, time.Time{}, errors.New("to must be YYYY-MM-DD")
	}
	if to.Before(from) {
		return time.Time{}, time.Time{}, errors.New("to must not be before from")
	}
	return from, to.Add(24*time.Hour - time.Second), nil
}

// batchErrorStatus maps service errors to HTTP codes (JSON and web alike).
func batchErrorStatus(err error) int {
	switch {
	case errors.Is(err, settlementDomain.ErrBatchNotFound):
		return http.StatusNotFound
	case errors.Is(err, settlementDomain.ErrBatchMakerChecker),
		errors.Is(err, settlementDomain.ErrBatchIllegalTransition),
		errors.Is(err, settlementDomain.ErrBatchStateConflict),
		errors.Is(err, settlementDomain.ErrBatchPayoutExists),
		errors.Is(err, settlementDomain.ErrBatchNotPayable):
		return http.StatusConflict
	case errors.Is(err, settlementDomain.ErrBatchEmpty):
		return http.StatusUnprocessableEntity
	case errors.Is(err, settlementApp.ErrPayoutRailDisabled):
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}

func (h *SettlementHandlers) batchServiceOrError(w http.ResponseWriter) bool {
	if h.batchSvc != nil {
		return true
	}
	httpx.JSON(w, http.StatusServiceUnavailable, map[string]string{"error": "settlement batch service unavailable"})
	return false
}

// ListBatches serves GET /api/v1/settlement-batches (JSON).
func (h *SettlementHandlers) ListBatches(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	if tenantID == "" {
		httpx.JSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return
	}
	if !h.batchServiceOrError(w) {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	batches, err := h.batchSvc.ListBatches(r.Context(), tenantID, r.URL.Query().Get("status"), limit, offset)
	if err != nil {
		httpx.JSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"batches": batches, "count": len(batches)})
}

// CreateBatch serves POST /api/v1/settlement-batches (JSON).
func (h *SettlementHandlers) CreateBatch(w http.ResponseWriter, r *http.Request) {
	tenantID, userID, ok := h.batchIdentity(r)
	if !ok {
		httpx.JSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return
	}
	if !h.batchServiceOrError(w) {
		return
	}
	var req struct {
		PayeeID string `json:"payee_id"`
		From    string `json:"from"`
		To      string `json:"to"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpx.JSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if req.PayeeID == "" {
		httpx.JSON(w, http.StatusBadRequest, map[string]string{"error": "payee_id is required"})
		return
	}
	from, to, err := parseBatchPeriod(req.From, req.To)
	if err != nil {
		httpx.JSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	batch, err := h.batchSvc.PrepareBatch(r.Context(), tenantID, userID, settlementApp.PrepareBatchRequest{PayeeID: req.PayeeID, From: from, To: to})
	if err != nil {
		httpx.JSON(w, batchErrorStatus(err), map[string]string{"error": err.Error()})
		return
	}
	httpx.JSON(w, http.StatusCreated, batch)
}

// CreateBulkBatch serves POST /api/v1/settlement-batches/bulk (JSON): N payees
// in one batch that is approved once and paid per item.
func (h *SettlementHandlers) CreateBulkBatch(w http.ResponseWriter, r *http.Request) {
	tenantID, userID, ok := h.batchIdentity(r)
	if !ok {
		httpx.JSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return
	}
	if !h.batchServiceOrError(w) {
		return
	}
	var req settlementApp.PrepareBulkRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpx.JSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	batch, err := h.batchSvc.PrepareBulkBatch(r.Context(), tenantID, userID, req)
	if err != nil {
		httpx.JSON(w, batchErrorStatus(err), map[string]string{"error": err.Error()})
		return
	}
	httpx.JSON(w, http.StatusCreated, batch)
}

// GetBatch serves GET /api/v1/settlement-batches/{id} (JSON).
func (h *SettlementHandlers) GetBatch(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	if tenantID == "" {
		httpx.JSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return
	}
	if !h.batchServiceOrError(w) {
		return
	}
	batch, err := h.batchSvc.GetBatch(r.Context(), tenantID, chi.URLParam(r, "id"))
	if err != nil {
		httpx.JSON(w, batchErrorStatus(err), map[string]string{"error": err.Error()})
		return
	}
	httpx.JSON(w, http.StatusOK, batch)
}

// ApproveBatch serves POST /api/v1/settlement-batches/{id}/approve (JSON).
func (h *SettlementHandlers) ApproveBatch(w http.ResponseWriter, r *http.Request) {
	tenantID, userID, ok := h.batchIdentity(r)
	if !ok {
		httpx.JSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return
	}
	if !h.batchServiceOrError(w) {
		return
	}
	batch, err := h.batchSvc.ApproveBatch(r.Context(), tenantID, chi.URLParam(r, "id"), userID)
	if err != nil {
		// A partial bulk approval still returns per-item results: the caller
		// needs to see which payees were paid and which can be retried.
		if errors.Is(err, settlementDomain.ErrBatchPayoutPartial) {
			httpx.JSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "batch": batch})
			return
		}
		httpx.JSON(w, batchErrorStatus(err), map[string]string{"error": err.Error()})
		return
	}
	httpx.JSON(w, http.StatusOK, batch)
}

// RejectBatch serves POST /api/v1/settlement-batches/{id}/reject (JSON).
func (h *SettlementHandlers) RejectBatch(w http.ResponseWriter, r *http.Request) {
	tenantID, userID, ok := h.batchIdentity(r)
	if !ok {
		httpx.JSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return
	}
	if !h.batchServiceOrError(w) {
		return
	}
	var req struct {
		Reason string `json:"reason"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	batch, err := h.batchSvc.RejectBatch(r.Context(), tenantID, chi.URLParam(r, "id"), userID, req.Reason)
	if err != nil {
		httpx.JSON(w, batchErrorStatus(err), map[string]string{"error": err.Error()})
		return
	}
	httpx.JSON(w, http.StatusOK, batch)
}

// MarkBatchPaid serves POST /api/v1/settlement-batches/{id}/mark-paid (JSON).
func (h *SettlementHandlers) MarkBatchPaid(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	if tenantID == "" {
		httpx.JSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return
	}
	if !h.batchServiceOrError(w) {
		return
	}
	batch, err := h.batchSvc.MarkPaid(r.Context(), tenantID, chi.URLParam(r, "id"))
	if err != nil {
		httpx.JSON(w, batchErrorStatus(err), map[string]string{"error": err.Error()})
		return
	}
	httpx.JSON(w, http.StatusOK, batch)
}

// BatchListPage renders GET /settlement-batches (HTML desk).
func (h *SettlementHandlers) BatchListPage(w http.ResponseWriter, r *http.Request) {
	session, _ := h.getUserFromContext(r)
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	status := r.URL.Query().Get("status")
	var batches []settlementDomain.SettlementBatch
	if h.batchSvc != nil && tenantID != "" {
		batches, _ = h.batchSvc.ListBatches(r.Context(), tenantID, status, 100, 0)
	}
	h.renderPage(w, r, "settlement_batches.html", PageData{
		Title: "Settlement Batches",
		User:  session,
		Extra: map[string]interface{}{
			"Batches":      batches,
			"StatusFilter": status,
			"Error":        r.URL.Query().Get("error"),
			"Success":      r.URL.Query().Get("success"),
			"BatchReady":   h.batchSvc != nil,
		},
	})
}

// CreateBatchWeb handles the desk's create form (HTML).
func (h *SettlementHandlers) CreateBatchWeb(w http.ResponseWriter, r *http.Request) {
	tenantID, userID, ok := h.batchIdentity(r)
	if !ok || h.batchSvc == nil {
		http.Redirect(w, r, "/settlement-batches?error=unavailable", http.StatusSeeOther)
		return
	}
	from, to, err := parseBatchPeriod(r.FormValue("from"), r.FormValue("to"))
	if err != nil {
		http.Redirect(w, r, "/settlement-batches?error="+urlQuery(err.Error()), http.StatusSeeOther)
		return
	}
	batch, err := h.batchSvc.PrepareBatch(r.Context(), tenantID, userID, settlementApp.PrepareBatchRequest{PayeeID: r.FormValue("payee_id"), From: from, To: to})
	if err != nil {
		http.Redirect(w, r, "/settlement-batches?error="+urlQuery(err.Error()), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/settlement-batches/"+batch.ID, http.StatusSeeOther)
}

// BatchViewPage renders GET /settlement-batches/{id} (HTML detail).
func (h *SettlementHandlers) BatchViewPage(w http.ResponseWriter, r *http.Request) {
	session, _ := h.getUserFromContext(r)
	id := chi.URLParam(r, "id")
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	var batch *settlementDomain.SettlementBatch
	if h.batchSvc != nil && tenantID != "" {
		batch, _ = h.batchSvc.GetBatch(r.Context(), tenantID, id)
	}
	if batch == nil {
		h.renderError(w, http.StatusNotFound, "Batch Not Found", "No settlement batch found with ID \""+id+"\".", session)
		return
	}
	h.renderPage(w, r, "settlement_batch_view.html", PageData{
		Title: "Settlement Batch " + batch.BatchNumber,
		User:  session,
		Extra: map[string]interface{}{
			"Batch":   batch,
			"Lines":   batch.Lines,
			"Error":   r.URL.Query().Get("error"),
			"Success": r.URL.Query().Get("success"),
		},
	})
}

// batchActionWeb runs one approve/reject/mark-paid action then redirects.
func (h *SettlementHandlers) batchActionWeb(action func(tenantID, userID, batchID string) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tenantID, userID, ok := h.batchIdentity(r)
		batchID := chi.URLParam(r, "id")
		if !ok || h.batchSvc == nil {
			http.Redirect(w, r, "/settlement-batches?error=unavailable", http.StatusSeeOther)
			return
		}
		if err := action(tenantID, userID, batchID); err != nil {
			http.Redirect(w, r, "/settlement-batches/"+batchID+"?error="+urlQuery(err.Error()), http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, "/settlement-batches/"+batchID+"?success=1", http.StatusSeeOther)
	}
}

// ApproveBatchWeb handles the checker approve button (HTML).
func (h *SettlementHandlers) ApproveBatchWeb(w http.ResponseWriter, r *http.Request) {
	h.batchActionWeb(func(tenantID, userID, batchID string) error {
		_, err := h.batchSvc.ApproveBatch(r.Context(), tenantID, batchID, userID)
		return err
	})(w, r)
}

// RejectBatchWeb handles the checker reject button (HTML).
func (h *SettlementHandlers) RejectBatchWeb(w http.ResponseWriter, r *http.Request) {
	h.batchActionWeb(func(tenantID, userID, batchID string) error {
		_, err := h.batchSvc.RejectBatch(r.Context(), tenantID, batchID, userID, r.FormValue("reason"))
		return err
	})(w, r)
}

// MarkBatchPaidWeb handles the manual paid confirmation (HTML).
func (h *SettlementHandlers) MarkBatchPaidWeb(w http.ResponseWriter, r *http.Request) {
	h.batchActionWeb(func(tenantID, _, batchID string) error {
		_, err := h.batchSvc.MarkPaid(r.Context(), tenantID, batchID)
		return err
	})(w, r)
}

// urlQuery escapes a value for a redirect query string.
func urlQuery(s string) string {
	return url.QueryEscape(s)
}

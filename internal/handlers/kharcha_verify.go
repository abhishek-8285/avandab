package handlers

import (
	"database/sql"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"

	"transport-app/internal/httpx"
	kharchaapp "transport-app/internal/kharcha/application"
	"transport-app/internal/service"
	"transport-app/internal/shared"
)

// KharchaVerifyHandlers serve S8 verification APIs (Spec 22 §2.7).
type KharchaVerifyHandlers struct {
	app *App
	svc *service.KharchaVerifyService
}

func NewKharchaVerifyHandlers(app *App, svc *service.KharchaVerifyService) *KharchaVerifyHandlers {
	return &KharchaVerifyHandlers{app: app, svc: svc}
}

// OCRExtract handles POST /api/expenses/{id}/ocr (trips:update).
func (h *KharchaVerifyHandlers) OCRExtract(w http.ResponseWriter, r *http.Request) {
	expenseID := chi.URLParam(r, "id")
	state, err := h.svc.VerifyExpense(r.Context(), expenseID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			httpx.JSON(w, http.StatusNotFound, map[string]string{"error": "expense not found"})
			return
		}
		httpx.Error(w, r, err)
		return
	}
	tenantID := string(shared.MustTenantID(r.Context()))
	amt, conf, err := kharchaapp.ExpenseOCRFields(r.Context(), h.app.DB, tenantID, expenseID)
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"verification_state": state, "ocr_amount": amt, "ocr_confidence": conf})
}

// FlaggedQueue handles GET /api/expenses/flagged (kharcha:approve).
func (h *KharchaVerifyHandlers) FlaggedQueue(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	expenses, err := h.svc.ListFlaggedExpenses(r.Context(), tenantID, 100)
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"expenses": expenses})
}

package handlers

// Driver-facing E-Way Bill read. The admin console's GET /trips/{id}/ewaybill
// is gated on ewaybill:read, which the driver role does not hold; drivers do
// hold trips:read. Self-scope is enforced here, not by the permission.

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"transport-app/internal/ewaybill"
	"transport-app/internal/shared"
	"transport-app/internal/sharing"
)

// GetForTripDriver returns the latest E-Way Bill for a trip the caller drives.
// Unknown trips, another driver's trip and a trip without an EWB all return
// 404: the response must not reveal which trip ids exist.
func (h *EWayBillHandlers) GetForTripDriver(w http.ResponseWriter, r *http.Request) {
	user, ok := h.getUserFromContext(r)
	if !ok || user == nil {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}
	tenantID, err := shared.TenantRequired(r.Context())
	if err != nil {
		http.Error(w, `{"error":"tenant required"}`, http.StatusUnauthorized)
		return
	}
	tripID := chi.URLParam(r, "id")
	if tripID == "" {
		http.Error(w, `{"error":"trip id required"}`, http.StatusBadRequest)
		return
	}

	onTrip, err := sharing.New(h.DB).IsDriverOnTrip(r.Context(), string(tenantID), tripID, user.UserID)
	if err != nil {
		http.Error(w, `{"error":"database error"}`, http.StatusInternalServerError)
		return
	}
	if !onTrip {
		http.Error(w, `{"error":"trip not found"}`, http.StatusNotFound)
		return
	}

	record, err := h.svc.GetByTripForTenant(r.Context(), tripID, string(tenantID))
	if err != nil {
		if err == ewaybill.ErrEWBNotFound {
			http.Error(w, `{"error":"no e-way bill found for trip"}`, http.StatusNotFound)
			return
		}
		http.Error(w, `{"error":"could not load e-way bill"}`, http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, record)
}

package handlers

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	dispatchapp "transport-app/internal/dispatch/application"
	"transport-app/internal/geofence/application"
	"transport-app/internal/geofence/domain"
	geofencerepo "transport-app/internal/geofence/infrastructure/persistence/sql"
	"transport-app/internal/middleware"
	"transport-app/internal/shared"
	id "transport-app/internal/shared/id"
	uow "transport-app/internal/shared/uow"
)

// Tracking insights: auto-geofencing review + unknown-POI stoppage report +
// the map's vehicle assignment action. Business rules live in
// internal/geofence/application and internal/dispatch/application; this file
// only parses HTTP, checks the existing permissions and renders.

// insightUseCase wires the geofence insight use case against the app DB.
func (h *TrackingHandlers) insightUseCase() *application.InsightUseCase {
	return application.NewInsightUseCase(
		uow.NewSQLUnitOfWork(h.DB),
		geofencerepo.NewSuggestionRepository(h.DB),
		geofencerepo.NewGeofenceRepository(h.DB),
		id.NewUUIDGenerator(),
	)
}

// can reports a permission for the acting user. A nil authorization service
// denies (tests and unauthenticated renders never leak sections).
func (h *TrackingHandlers) can(r *http.Request, resource, action string) bool {
	if h.AuthSrv == nil {
		return false
	}
	session, ok := h.getUserFromContext(r)
	return ok && session != nil && h.AuthSrv.Can(session.UserID, resource, action)
}

// addInsightData fills the tracking page sections. Every failure is best
// effort: the live map must never fail because an analytics query did.
func (h *TrackingHandlers) addInsightData(r *http.Request, extra map[string]interface{}) {
	if h.DB == nil || !h.can(r, "geofences", "read") {
		return
	}
	tenant := shared.TenantIDFromContext(r.Context())
	if tenant == "" {
		return
	}
	uc := h.insightUseCase()
	extra["ShowInsights"] = true
	extra["CanManageGeofences"] = h.can(r, "geofences", "update") || h.can(r, "geofences", "create")

	if suggestions, err := uc.List(r.Context(), tenant, domain.SuggestionPending); err == nil {
		extra["Suggestions"] = suggestions
	}
	from, to, vehicleID, err := stoppageRange(r)
	if err != nil {
		return
	}
	extra["StoppageFrom"] = from.Format("2006-01-02")
	extra["StoppageTo"] = to.Format("2006-01-02")
	extra["StoppageVehicleID"] = vehicleID
	if report, err := uc.StoppageReport(r.Context(), tenant, vehicleID, from, to); err == nil {
		extra["Stoppage"] = report
	}
}

// stoppageRange parses ?from=&to=&vehicle_id= (dates or RFC3339), defaulting
// to the last 24 hours.
func stoppageRange(r *http.Request) (time.Time, time.Time, string, error) {
	q := r.URL.Query()
	parse := func(name string) (time.Time, bool, error) {
		raw := strings.TrimSpace(q.Get(name))
		if raw == "" {
			return time.Time{}, false, nil
		}
		for _, layout := range []string{time.RFC3339, "2006-01-02"} {
			if t, err := time.Parse(layout, raw); err == nil {
				return t.UTC(), true, nil
			}
		}
		return time.Time{}, false, errors.New("invalid " + name + " date")
	}
	from, hasFrom, err := parse("from")
	if err != nil {
		return time.Time{}, time.Time{}, "", err
	}
	to, hasTo, err := parse("to")
	if err != nil {
		return time.Time{}, time.Time{}, "", err
	}
	if !hasTo {
		to = time.Now().UTC()
	}
	if !hasFrom {
		from = to.Add(-24 * time.Hour)
	}
	if !from.Before(to) {
		return time.Time{}, time.Time{}, "", errors.New("from must be before to")
	}
	return from, to, strings.TrimSpace(q.Get("vehicle_id")), nil
}

// ── web actions (forms on the tracking page) ────────────────────────────────

func (h *TrackingHandlers) redirectTracking(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, "/tracking", http.StatusSeeOther)
}

// GenerateSuggestions clusters historical stops into pending candidates.
func (h *TrackingHandlers) GenerateSuggestions(w http.ResponseWriter, r *http.Request) {
	days, _ := strconv.Atoi(r.PostFormValue("days"))
	if days <= 0 || days > 90 {
		days = 7
	}
	res, err := h.insightUseCase().Generate(r.Context(), shared.TenantIDFromContext(r.Context()), time.Duration(days)*24*time.Hour)
	if err != nil {
		http.SetCookie(w, flashCookie("flash_error", "Zone scan failed: "+err.Error()))
	} else {
		http.SetCookie(w, flashCookie("flash_success", "Zone scan: "+
			strconv.Itoa(res.Created)+" suggested, "+strconv.Itoa(res.SkippedOverlap)+" already covered"))
	}
	h.redirectTracking(w, r)
}

// ApproveSuggestion turns a candidate into a real geofence.
func (h *TrackingHandlers) ApproveSuggestion(w http.ResponseWriter, r *http.Request) {
	session, _ := h.getUserFromContext(r)
	reviewer := ""
	if session != nil {
		reviewer = session.UserID
	}
	_, err := h.insightUseCase().Approve(r.Context(), shared.TenantIDFromContext(r.Context()), chi.URLParam(r, "id"), reviewer)
	if err != nil {
		http.SetCookie(w, flashCookie("flash_error", "Approve failed: "+err.Error()))
	} else {
		http.SetCookie(w, flashCookie("flash_success", "Geofence created from suggestion"))
	}
	h.redirectTracking(w, r)
}

// RejectSuggestion dismisses a candidate.
func (h *TrackingHandlers) RejectSuggestion(w http.ResponseWriter, r *http.Request) {
	session, _ := h.getUserFromContext(r)
	reviewer := ""
	if session != nil {
		reviewer = session.UserID
	}
	if err := h.insightUseCase().Reject(r.Context(), shared.TenantIDFromContext(r.Context()), chi.URLParam(r, "id"), reviewer); err != nil {
		http.SetCookie(w, flashCookie("flash_error", "Reject failed: "+err.Error()))
	} else {
		http.SetCookie(w, flashCookie("flash_success", "Suggestion rejected"))
	}
	h.redirectTracking(w, r)
}

// ── JSON API (mounted under the protected /api/v1 group) ───────────────────

// RegisterAPIRoutes mounts the tracking insight + map assignment endpoints.
// Permissions mirror the owning web features (geofences, vehicles).
func (h *TrackingHandlers) RegisterAPIRoutes(r chi.Router) {
	r.With(middleware.RequirePermission(h.AuthSrv, "geofences", "read")).
		Get("/api/v1/geofences/suggestions", h.APIListSuggestions)
	r.With(middleware.RequirePermission(h.AuthSrv, "geofences", "create")).
		Post("/api/v1/geofences/suggestions/generate", h.APIGenerateSuggestions)
	r.With(middleware.RequirePermission(h.AuthSrv, "geofences", "update")).
		Post("/api/v1/geofences/suggestions/{id}/approve", h.APIApproveSuggestion)
	r.With(middleware.RequirePermission(h.AuthSrv, "geofences", "update")).
		Post("/api/v1/geofences/suggestions/{id}/reject", h.APIRejectSuggestion)
	r.With(middleware.RequirePermission(h.AuthSrv, "geofences", "read")).
		Get("/api/v1/geofences/stoppage-analytics", h.APIStoppageAnalytics)

	r.With(middleware.RequirePermission(h.AuthSrv, "vehicles", "update")).
		Get("/api/v1/tracking/assignable-drivers", h.APIListAssignableDrivers)
	r.With(middleware.RequirePermission(h.AuthSrv, "vehicles", "update")).
		Post("/api/v1/tracking/vehicles/{id}/assign-driver", h.APIAssignDriver)
}

func (h *TrackingHandlers) APIListSuggestions(w http.ResponseWriter, r *http.Request) {
	status := r.URL.Query().Get("status")
	if status != "" && status != domain.SuggestionPending && status != domain.SuggestionApproved && status != domain.SuggestionRejected {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid status"})
		return
	}
	suggestions, err := h.insightUseCase().List(r.Context(), shared.TenantIDFromContext(r.Context()), status)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "suggestion query failed"})
		return
	}
	if suggestions == nil {
		suggestions = []domain.GeofenceSuggestion{}
	}
	writeJSON(w, http.StatusOK, suggestions)
}

func (h *TrackingHandlers) APIGenerateSuggestions(w http.ResponseWriter, r *http.Request) {
	days, _ := strconv.Atoi(r.URL.Query().Get("days"))
	if days <= 0 || days > 90 {
		days = 7
	}
	res, err := h.insightUseCase().Generate(r.Context(), shared.TenantIDFromContext(r.Context()), time.Duration(days)*24*time.Hour)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "zone scan failed"})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *TrackingHandlers) APIApproveSuggestion(w http.ResponseWriter, r *http.Request) {
	session, _ := h.getUserFromContext(r)
	reviewer := ""
	if session != nil {
		reviewer = session.UserID
	}
	zoneID, err := h.insightUseCase().Approve(r.Context(), shared.TenantIDFromContext(r.Context()), chi.URLParam(r, "id"), reviewer)
	if err != nil {
		if errors.Is(err, application.ErrSuggestionNotPending) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "approve failed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "approved", "geofence_id": zoneID})
}

func (h *TrackingHandlers) APIRejectSuggestion(w http.ResponseWriter, r *http.Request) {
	session, _ := h.getUserFromContext(r)
	reviewer := ""
	if session != nil {
		reviewer = session.UserID
	}
	if err := h.insightUseCase().Reject(r.Context(), shared.TenantIDFromContext(r.Context()), chi.URLParam(r, "id"), reviewer); err != nil {
		if errors.Is(err, application.ErrSuggestionNotPending) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "reject failed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "rejected"})
}

func (h *TrackingHandlers) APIStoppageAnalytics(w http.ResponseWriter, r *http.Request) {
	from, to, vehicleID, err := stoppageRange(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	report, err := h.insightUseCase().StoppageReport(r.Context(), shared.TenantIDFromContext(r.Context()), vehicleID, from, to)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "stoppage query failed"})
		return
	}
	writeJSON(w, http.StatusOK, report)
}

func (h *TrackingHandlers) APIListAssignableDrivers(w http.ResponseWriter, r *http.Request) {
	drivers, err := dispatchapp.NewAssignmentService(h.DB).ListAssignableDrivers(r.Context(), shared.TenantIDFromContext(r.Context()))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "driver query failed"})
		return
	}
	if drivers == nil {
		drivers = []dispatchapp.AssignableDriver{}
	}
	writeJSON(w, http.StatusOK, drivers)
}

func (h *TrackingHandlers) APIAssignDriver(w http.ResponseWriter, r *http.Request) {
	vehicleID := chi.URLParam(r, "id")
	driverID := r.PostFormValue("driver_id")
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		var body struct {
			DriverID string `json:"driver_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
			return
		}
		driverID = body.DriverID
	}
	if vehicleID == "" || driverID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "vehicle id and driver_id are required"})
		return
	}
	session, _ := h.getUserFromContext(r)
	assignedBy := ""
	if session != nil {
		assignedBy = session.UserID
	}
	err := dispatchapp.NewAssignmentService(h.DB).AssignVehicleToDriver(r.Context(), dispatchapp.AssignVehicleToDriverCommand{
		TenantID:   shared.TenantIDFromContext(r.Context()),
		DriverID:   driverID,
		VehicleID:  vehicleID,
		AssignedBy: assignedBy,
	})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "driver or vehicle not found"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "assignment failed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "assigned", "vehicle_id": vehicleID, "driver_id": driverID})
}

package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	alertpipeline "transport-app/internal/alerts/pipeline"
	alertrepo "transport-app/internal/alerts/repository"
	"transport-app/internal/maintenance"
	"transport-app/internal/middleware"
	"transport-app/internal/shared"
	"transport-app/internal/tyre"
)

// ---------------------------------------------------------------------------
// RFID tyre tagging (00222): reader registry, tag bindings, read ingest,
// mismatch exception queue. Reuses the existing tyres RBAC.
// ---------------------------------------------------------------------------

// registerRFIDAPIRoutes mounts /api/v1/tyres/rfid. Static paths win over the
// existing /api/v1/tyres/{id} route in chi.
func (h *TyreHandlers) registerRFIDAPIRoutes(r chi.Router) {
	r.Route("/api/v1/tyres/rfid", func(r chi.Router) {
		r.With(middleware.RequirePermission(h.AuthSrv, "tyres", "read")).Get("/readers", h.APIListRFIDReaders)
		r.With(middleware.RequirePermission(h.AuthSrv, "tyres", "write")).Post("/readers", h.APICreateRFIDReader)
		r.With(middleware.RequirePermission(h.AuthSrv, "tyres", "write")).Post("/readers/{id}/status", h.APISetRFIDReaderStatus)
		r.With(middleware.RequirePermission(h.AuthSrv, "tyres", "read")).Get("/tags", h.APIListRFIDTags)
		r.With(middleware.RequirePermission(h.AuthSrv, "tyres", "write")).Post("/tags", h.APIBindRFIDTag)
		r.With(middleware.RequirePermission(h.AuthSrv, "tyres", "write")).Post("/tags/{id}/retire", h.APIRetireRFIDTag)
		r.With(middleware.RequirePermission(h.AuthSrv, "tyres", "write")).Post("/reads", h.APIIngestRFIDRead)
		r.With(middleware.RequirePermission(h.AuthSrv, "tyres", "read")).Get("/reads", h.APIListRFIDExceptions)
	})
}

func (h *TyreHandlers) rfidService() *tyre.RFIDService {
	svc := tyre.NewRFIDService(tyre.NewSQLRepository(h.DB))
	if h.AlertsRepo != nil {
		svc = svc.WithAlerter(&tyreMismatchAlerter{
			repo:   h.AlertsRepo,
			engine: alertpipeline.NewEngine(h.AlertsRepo, nil, nil),
		})
	}
	return svc
}

func (h *TyreHandlers) APIListRFIDReaders(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	readers, err := h.rfidService().ListReaders(r.Context(), tenantID)
	if err != nil {
		writeTyreError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeTyreJSON(w, http.StatusOK, map[string]interface{}{"readers": readers, "total": len(readers)})
}

func (h *TyreHandlers) APICreateRFIDReader(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	var in tyre.CreateRFIDReaderInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeTyreError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return
	}
	reader, err := h.rfidService().CreateReader(r.Context(), tenantID, in)
	if err != nil {
		if errors.Is(err, tyre.ErrRFIDReaderExists) {
			writeTyreError(w, http.StatusConflict, err.Error())
			return
		}
		writeTyreError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeTyreJSON(w, http.StatusCreated, reader)
}

func (h *TyreHandlers) APISetRFIDReaderStatus(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	readerID := chi.URLParam(r, "id")
	var in struct {
		Status string `json:"status"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeTyreError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return
	}
	reader, err := h.rfidService().SetReaderStatus(r.Context(), tenantID, readerID, in.Status)
	if err != nil {
		if errors.Is(err, tyre.ErrRFIDReaderNotFound) {
			writeTyreError(w, http.StatusNotFound, err.Error())
			return
		}
		writeTyreError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeTyreJSON(w, http.StatusOK, reader)
}

func (h *TyreHandlers) APIListRFIDTags(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	tags, err := h.rfidService().ListTags(r.Context(), tenantID, r.URL.Query().Get("tyre_id"))
	if err != nil {
		writeTyreError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeTyreJSON(w, http.StatusOK, map[string]interface{}{"tags": tags, "total": len(tags)})
}

func (h *TyreHandlers) APIBindRFIDTag(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	var in tyre.BindRFIDTagInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeTyreError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return
	}
	tag, err := h.rfidService().BindTag(r.Context(), tenantID, in)
	if err != nil {
		switch {
		case errors.Is(err, tyre.ErrRFIDTyreNotFound):
			writeTyreError(w, http.StatusNotFound, err.Error())
		case errors.Is(err, tyre.ErrRFIDTagEPCInUse):
			writeTyreError(w, http.StatusConflict, err.Error())
		default:
			writeTyreError(w, http.StatusBadRequest, err.Error())
		}
		return
	}
	writeTyreJSON(w, http.StatusCreated, tag)
}

func (h *TyreHandlers) APIRetireRFIDTag(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	tagID := chi.URLParam(r, "id")
	if err := h.rfidService().RetireTag(r.Context(), tenantID, tagID); err != nil {
		if errors.Is(err, tyre.ErrRFIDTagNotFound) {
			writeTyreError(w, http.StatusNotFound, err.Error())
			return
		}
		writeTyreError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeTyreJSON(w, http.StatusOK, map[string]string{"status": tyre.RFIDTagRetired, "id": tagID})
}

func (h *TyreHandlers) APIIngestRFIDRead(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	var in tyre.IngestRFIDReadInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeTyreError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return
	}
	read, inserted, err := h.rfidService().IngestRead(r.Context(), tenantID, in)
	if err != nil {
		if errors.Is(err, tyre.ErrRFIDReaderNotFound) {
			writeTyreError(w, http.StatusNotFound, err.Error())
			return
		}
		writeTyreError(w, http.StatusBadRequest, err.Error())
		return
	}
	code := http.StatusOK
	if inserted {
		code = http.StatusCreated
	}
	writeTyreJSON(w, code, map[string]interface{}{"read": read, "inserted": inserted})
}

func (h *TyreHandlers) APIListRFIDExceptions(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	reads, total, err := h.rfidService().ListExceptions(r.Context(), tenantID, limit, offset)
	if err != nil {
		writeTyreError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeTyreJSON(w, http.StatusOK, map[string]interface{}{"reads": reads, "total": total})
}

// tyreMismatchAlerter raises RFID mismatches through the canonical alerts
// pipeline. Dedupe is the pipeline's: same source+type+EPC inside the rule
// cooldown increments the open alert instead of creating a second one.
type tyreMismatchAlerter struct {
	repo   alertrepo.AlertRepository
	engine *alertpipeline.Engine
}

func (a *tyreMismatchAlerter) RaiseMismatch(ctx context.Context, m tyre.RFIDMismatchAlert) (string, error) {
	const source = "tyre"
	const alertType = "rfid_mismatch"
	entityID := m.EPC

	err := a.engine.Ingest(ctx, alertpipeline.IngestEvent{
		Source:     source,
		AlertType:  alertType,
		Severity:   "warning",
		Title:      "Tyre RFID tag mismatch",
		Message:    fmt.Sprintf("EPC %s read by reader %s: %s", m.EPC, m.ReaderID, m.Reason),
		EntityType: "tyre_rfid_tag",
		EntityID:   entityID,
		TenantID:   m.TenantID,
		Metadata: map[string]interface{}{
			"epc":             m.EPC,
			"reader_id":       m.ReaderID,
			"tyre_id":         m.TyreID,
			"vehicle_id":      m.VehicleID,
			"read_id":         m.ReadID,
			"mismatch_reason": m.Reason,
		},
	})
	if err != nil {
		return "", err
	}

	alert, err := a.repo.FindOpenByDedupKey(ctx, fmt.Sprintf("%s:%s:%s", source, alertType, entityID))
	if err != nil || alert == nil {
		return "", err
	}
	return alert.ID, nil
}

// WebTyresDashboard renders the tyre lifecycle and CPKM management cockpit.
func (h *TyreHandlers) WebTyresDashboard(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	user, _ := h.getUserFromContext(r)

	summary, err := h.service().GetFleetSummary(r.Context(), tenantID)
	if err != nil {
		h.renderError(w, http.StatusInternalServerError, "Failed to load tyre metrics", err.Error(), user)
		return
	}

	statusFilter := r.URL.Query().Get("status")
	tyres, _, err := h.service().ListTyres(r.Context(), tyre.TyreFilter{
		TenantID: tenantID,
		Status:   statusFilter,
		Search:   r.URL.Query().Get("search"),
		Limit:    50,
	})
	if err != nil {
		h.renderError(w, http.StatusInternalServerError, "Failed to load tyres", err.Error(), user)
		return
	}

	// Fetch vehicles for mounting dropdown
	vehicleOptions := maintenance.VehicleOptions(r.Context(), h.DB, tenantID)
	var allVehicles []map[string]string
	for _, v := range vehicleOptions {
		allVehicles = append(allVehicles, map[string]string{
			"ID":                 v.ID,
			"VehicleNumber":      v.VehicleNumber,
			"RegistrationNumber": v.RegistrationNumber,
		})
	}

	// RFID reader registry + mismatch exception queue (00222). Read-only on
	// the dashboard; a query failure must not take down the tyre cockpit.
	readers, _ := h.rfidService().ListReaders(r.Context(), tenantID)
	exceptions, exceptionTotal, _ := h.rfidService().ListExceptions(r.Context(), tenantID, 10, 0)

	// TPMS latest projection (00235). Also read-only and best-effort.
	tpmsReadings, _ := h.tpmsService().Latest(r.Context(), tenantID, "")

	data := PageData{
		Title: "Tyre Management",
		User:  user,
		Extra: map[string]interface{}{
			"Summary":            summary,
			"Tyres":              tyres,
			"AllVehicles":        allVehicles,
			"Status":             statusFilter,
			"RFIDReaders":        readers,
			"RFIDExceptions":     exceptions,
			"RFIDExceptionTotal": exceptionTotal,
			"TPMSReadings":       tpmsReadings,
		},
	}

	h.renderPage(w, r, "tyres_dashboard.html", data)
}

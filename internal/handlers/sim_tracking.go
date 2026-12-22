package handlers

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"transport-app/internal/middleware"
	"transport-app/internal/shared"
	"transport-app/internal/simtracking"
)

// SimTrackingHandlers exposes the SIM-based tracking vertical slice: the
// registry UI, the carrier ingest endpoint and the map/staleness JSON reads.
// Device registry writes reuse telemetry:update (the same permission as the
// existing telemetry device registry); map reads reuse vehicles:read.
type SimTrackingHandlers struct {
	*App
	svc *simtracking.Service
}

// NewSimTrackingHandlers wires the SIM tracking service against the app DB.
func NewSimTrackingHandlers(app *App, db *sql.DB) *SimTrackingHandlers {
	return &SimTrackingHandlers{App: app, svc: simtracking.NewService(simtracking.NewSQLRepository(db))}
}

const simTrackingPath = "/sim-tracking"

// Routes mounts the registry web UI (HTML forms).
func (h *SimTrackingHandlers) Routes(r chi.Router) {
	r.With(middleware.ResourcePermission(h.AuthSrv, "vehicles", "read")).Get("/", h.Page)
	r.With(middleware.ResourcePermission(h.AuthSrv, "telemetry", "update")).Post("/devices", h.CreateDevice)
	r.With(middleware.ResourcePermission(h.AuthSrv, "telemetry", "update")).Post("/devices/{id}", h.UpdateDevice)
	r.With(middleware.ResourcePermission(h.AuthSrv, "telemetry", "update")).Post("/devices/{id}/delete", h.DeleteDevice)
}

// RegisterAPIRoutes mounts the JSON API on the protected API router
// (RequireAPIAuth already resolved the tenant). Ingest requires the telemetry
// update permission: sim_tracking_devices carries no device secret, so the
// bearer principal (not an unverified body device id) is the trust boundary.
func (h *SimTrackingHandlers) RegisterAPIRoutes(r chi.Router) {
	r.With(middleware.RequirePermission(h.AuthSrv, "telemetry", "update")).Post("/api/v1/telemetry/sim/positions", h.APIIngestPosition)
	r.With(middleware.RequirePermission(h.AuthSrv, "vehicles", "read")).Get("/api/v1/telemetry/sim/latest", h.APILatest)
	r.With(middleware.RequirePermission(h.AuthSrv, "vehicles", "read")).Get("/api/v1/telemetry/sim/stale", h.APIStale)
	r.With(middleware.RequirePermission(h.AuthSrv, "telemetry", "read")).Get("/api/v1/telemetry/sim/devices", h.APIListDevices)
	r.With(middleware.RequirePermission(h.AuthSrv, "telemetry", "read")).Get("/api/v1/telemetry/sim/devices/{id}", h.APIGetDevice)
	r.With(middleware.RequirePermission(h.AuthSrv, "telemetry", "update")).Post("/api/v1/telemetry/sim/devices", h.APICreateDevice)
	r.With(middleware.RequirePermission(h.AuthSrv, "telemetry", "update")).Put("/api/v1/telemetry/sim/devices/{id}", h.APIUpdateDevice)
	r.With(middleware.RequirePermission(h.AuthSrv, "telemetry", "update")).Delete("/api/v1/telemetry/sim/devices/{id}", h.APIDeleteDevice)
}

// Page renders the SIM registry, latest fallback positions and stale list.
func (h *SimTrackingHandlers) Page(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tid, terr := shared.TenantRequired(ctx)
	if terr != nil {
		http.Error(w, "tenant required", http.StatusUnauthorized)
		return
	}
	tenant := string(tid)
	session, _ := h.getUserFromContext(r)
	flash := readFlashCookies(r, w)

	devices, err := h.svc.ListDevices(ctx, tenant)
	if err != nil {
		http.Error(w, "Failed to list SIM devices", http.StatusInternalServerError)
		return
	}
	now := time.Now().UTC()
	gpsStale := simtracking.DefaultGPSStaleAfter
	if h.Config != nil && h.Config.LiveMap.TelemetryStaleMin > 0 {
		gpsStale = time.Duration(h.Config.LiveMap.TelemetryStaleMin) * time.Minute
	}
	latest, err := h.svc.LatestForMap(ctx, simtracking.MapQuery{
		TenantID: tenant, GPSStaleAfter: gpsStale,
		SIMStaleAfter: simtracking.DefaultSIMStaleAfter, Now: now,
	})
	if err != nil {
		http.Error(w, "Failed to read SIM positions", http.StatusInternalServerError)
		return
	}
	stale, err := h.svc.Stale(ctx, tenant, now, simtracking.DefaultSIMStaleAfter)
	if err != nil {
		http.Error(w, "Failed to read stale SIM positions", http.StatusInternalServerError)
		return
	}

	vehicles, err := h.svc.VehicleOptions(ctx, tenant)
	if err != nil {
		http.Error(w, "Failed to load vehicles", http.StatusInternalServerError)
		return
	}
	drivers, err := h.svc.DriverOptions(ctx, tenant)
	if err != nil {
		http.Error(w, "Failed to load drivers", http.StatusInternalServerError)
		return
	}

	h.renderPage(w, r, "sim_tracking.html", PageData{
		Title:      "SIM Tracking",
		User:       session,
		FlashError: flash.error, FlashSuccess: flash.success,
		Extra: map[string]interface{}{
			"Devices":  devices,
			"Latest":   latest,
			"Stale":    stale,
			"Vehicles": vehicles,
			"Drivers":  drivers,
		},
	})
}

// CreateDevice registers a device from the web form.
func (h *SimTrackingHandlers) CreateDevice(w http.ResponseWriter, r *http.Request) {
	tid, terr := shared.TenantRequired(r.Context())
	if terr != nil {
		http.Error(w, "tenant required", http.StatusUnauthorized)
		return
	}
	tenant := string(tid)
	if _, err := h.svc.CreateDevice(r.Context(), tenant, deviceInputFromForm(r)); err != nil {
		http.SetCookie(w, flashCookie("flash_error", simFlash(err)))
	} else {
		http.SetCookie(w, flashCookie("flash_success", "SIM device registered"))
	}
	redirectLocal(w, r, simTrackingPath)
}

// UpdateDevice rebinds/updates a registry row from the web form.
func (h *SimTrackingHandlers) UpdateDevice(w http.ResponseWriter, r *http.Request) {
	tid, terr := shared.TenantRequired(r.Context())
	if terr != nil {
		http.Error(w, "tenant required", http.StatusUnauthorized)
		return
	}
	tenant := string(tid)
	if _, err := h.svc.UpdateDevice(r.Context(), tenant, chi.URLParam(r, "id"), deviceInputFromForm(r)); err != nil {
		http.SetCookie(w, flashCookie("flash_error", simFlash(err)))
	} else {
		http.SetCookie(w, flashCookie("flash_success", "SIM device updated"))
	}
	redirectLocal(w, r, simTrackingPath)
}

// DeleteDevice removes a registry row.
func (h *SimTrackingHandlers) DeleteDevice(w http.ResponseWriter, r *http.Request) {
	tid, terr := shared.TenantRequired(r.Context())
	if terr != nil {
		http.Error(w, "tenant required", http.StatusUnauthorized)
		return
	}
	tenant := string(tid)
	if err := h.svc.DeleteDevice(r.Context(), tenant, chi.URLParam(r, "id")); err != nil {
		http.SetCookie(w, flashCookie("flash_error", simFlash(err)))
	} else {
		http.SetCookie(w, flashCookie("flash_success", "SIM device deleted"))
	}
	redirectLocal(w, r, simTrackingPath)
}

func deviceInputFromForm(r *http.Request) simtracking.DeviceInput {
	_ = r.ParseForm()
	return simtracking.DeviceInput{
		Kind:      r.PostFormValue("kind"),
		IMEI:      r.PostFormValue("imei"),
		MSISDN:    r.PostFormValue("msisdn"),
		ICCID:     r.PostFormValue("iccid"),
		Carrier:   r.PostFormValue("carrier"),
		DriverID:  r.PostFormValue("driver_id"),
		VehicleID: r.PostFormValue("vehicle_id"),
		Status:    r.PostFormValue("status"),
	}
}

// simIngestRequest is the carrier/provider payload.
type simIngestRequest struct {
	DeviceID      string   `json:"device_id"`
	MSISDN        string   `json:"msisdn"`
	IMEI          string   `json:"imei"`
	ICCID         string   `json:"iccid"`
	ProviderMsgID string   `json:"provider_msg_id"`
	Source        string   `json:"source"`
	Latitude      float64  `json:"latitude"`
	Longitude     float64  `json:"longitude"`
	AccuracyM     *float64 `json:"accuracy_m"`
	MCC           string   `json:"mcc"`
	MNC           string   `json:"mnc"`
	LAC           string   `json:"lac"`
	CellID        string   `json:"cell_id"`
	SignalDBM     *int     `json:"signal_dbm"`
	ObservedAt    string   `json:"observed_at"`
}

// APIIngestPosition accepts one carrier fix. Idempotent on
// (device, provider_msg_id); the response says whether it was a replay.
func (h *SimTrackingHandlers) APIIngestPosition(w http.ResponseWriter, r *http.Request) {
	tenant, ok := apiTenant(w, r)
	if !ok {
		return
	}
	var req simIngestRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid body"})
		return
	}
	observed := time.Time{}
	if strings.TrimSpace(req.ObservedAt) != "" {
		t, err := time.Parse(time.RFC3339, req.ObservedAt)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "observed_at must be RFC3339"})
			return
		}
		observed = t
	}
	res, err := h.svc.Ingest(r.Context(), tenant, simtracking.IngestInput{
		DeviceID: req.DeviceID, MSISDN: req.MSISDN, IMEI: req.IMEI, ICCID: req.ICCID,
		ProviderMsgID: req.ProviderMsgID, Source: req.Source,
		Latitude: req.Latitude, Longitude: req.Longitude, AccuracyM: req.AccuracyM,
		MCC: req.MCC, MNC: req.MNC, LAC: req.LAC, CellID: req.CellID,
		SignalDBM: req.SignalDBM, ObservedAt: observed,
	})
	if err != nil {
		status, msg := simError(err)
		writeJSON(w, status, map[string]string{"error": msg})
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"accepted": true, "duplicate": res.Duplicate,
		"position_id": res.PositionID, "latest_updated": res.LatestUpdated,
		"low_accuracy": res.LowAccuracy,
	})
}

// APILatest serves the map fallback: SIM position per vehicle only when the
// GPS fix is stale. accuracy_m is always present.
func (h *SimTrackingHandlers) APILatest(w http.ResponseWriter, r *http.Request) {
	tenant, ok := apiTenant(w, r)
	if !ok {
		return
	}
	now := time.Now().UTC()
	rows, err := h.svc.LatestForMap(r.Context(), simtracking.MapQuery{
		TenantID: tenant, GPSStaleAfter: durationParam(r, "gps_stale_min", simtracking.DefaultGPSStaleAfter),
		SIMStaleAfter: durationParam(r, "stale_min", simtracking.DefaultSIMStaleAfter), Now: now,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "query failed"})
		return
	}
	if rows == nil {
		rows = []simtracking.MapPosition{}
	}
	writeJSON(w, http.StatusOK, rows)
}

// APIStale lists vehicles whose latest SIM fix is stale.
func (h *SimTrackingHandlers) APIStale(w http.ResponseWriter, r *http.Request) {
	tenant, ok := apiTenant(w, r)
	if !ok {
		return
	}
	rows, err := h.svc.Stale(r.Context(), tenant, time.Now().UTC(),
		durationParam(r, "stale_min", simtracking.DefaultSIMStaleAfter))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "query failed"})
		return
	}
	if rows == nil {
		rows = []simtracking.MapPosition{}
	}
	writeJSON(w, http.StatusOK, rows)
}

// APIListDevices lists the tenant registry.
func (h *SimTrackingHandlers) APIListDevices(w http.ResponseWriter, r *http.Request) {
	tenant, ok := apiTenant(w, r)
	if !ok {
		return
	}
	devices, err := h.svc.ListDevices(r.Context(), tenant)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "query failed"})
		return
	}
	if devices == nil {
		devices = []simtracking.Device{}
	}
	writeJSON(w, http.StatusOK, devices)
}

// APIGetDevice returns one device or 404 (also for another tenant's id).
func (h *SimTrackingHandlers) APIGetDevice(w http.ResponseWriter, r *http.Request) {
	tenant, ok := apiTenant(w, r)
	if !ok {
		return
	}
	d, err := h.svc.GetDevice(r.Context(), tenant, chi.URLParam(r, "id"))
	if err != nil {
		status, msg := simError(err)
		writeJSON(w, status, map[string]string{"error": msg})
		return
	}
	writeJSON(w, http.StatusOK, d)
}

type simDeviceRequest struct {
	Kind      string `json:"kind"`
	IMEI      string `json:"imei"`
	MSISDN    string `json:"msisdn"`
	ICCID     string `json:"iccid"`
	Carrier   string `json:"carrier"`
	DriverID  string `json:"driver_id"`
	VehicleID string `json:"vehicle_id"`
	Status    string `json:"status"`
}

func (req simDeviceRequest) input() simtracking.DeviceInput {
	return simtracking.DeviceInput{
		Kind: req.Kind, IMEI: req.IMEI, MSISDN: req.MSISDN, ICCID: req.ICCID,
		Carrier: req.Carrier, DriverID: req.DriverID, VehicleID: req.VehicleID,
		Status: req.Status,
	}
}

// APICreateDevice registers a device over JSON.
func (h *SimTrackingHandlers) APICreateDevice(w http.ResponseWriter, r *http.Request) {
	tenant, ok := apiTenant(w, r)
	if !ok {
		return
	}
	var req simDeviceRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid body"})
		return
	}
	d, err := h.svc.CreateDevice(r.Context(), tenant, req.input())
	if err != nil {
		status, msg := simError(err)
		writeJSON(w, status, map[string]string{"error": msg})
		return
	}
	writeJSON(w, http.StatusCreated, d)
}

// APIUpdateDevice replaces a device's mutable fields.
func (h *SimTrackingHandlers) APIUpdateDevice(w http.ResponseWriter, r *http.Request) {
	tenant, ok := apiTenant(w, r)
	if !ok {
		return
	}
	var req simDeviceRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid body"})
		return
	}
	d, err := h.svc.UpdateDevice(r.Context(), tenant, chi.URLParam(r, "id"), req.input())
	if err != nil {
		status, msg := simError(err)
		writeJSON(w, status, map[string]string{"error": msg})
		return
	}
	writeJSON(w, http.StatusOK, d)
}

// APIDeleteDevice removes a device.
func (h *SimTrackingHandlers) APIDeleteDevice(w http.ResponseWriter, r *http.Request) {
	tenant, ok := apiTenant(w, r)
	if !ok {
		return
	}
	if err := h.svc.DeleteDevice(r.Context(), tenant, chi.URLParam(r, "id")); err != nil {
		status, msg := simError(err)
		writeJSON(w, status, map[string]string{"error": msg})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// apiTenant resolves the tenant for JSON handlers; missing tenant is a 401.
func apiTenant(w http.ResponseWriter, r *http.Request) (string, bool) {
	tid := string(shared.TenantIDFromContext(r.Context()))
	if tid == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "tenant context required"})
		return "", false
	}
	return tid, true
}

// durationParam parses a minutes query param, clamped to 1..1440.
func durationParam(r *http.Request, name string, def time.Duration) time.Duration {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return def
	}
	if n > 1440 {
		n = 1440
	}
	return time.Duration(n) * time.Minute
}

// simError maps application errors to HTTP status + safe message.
func simError(err error) (int, string) {
	switch {
	case errors.Is(err, simtracking.ErrNotFound), errors.Is(err, simtracking.ErrDeviceNotFound):
		return http.StatusNotFound, "not found"
	case errors.Is(err, simtracking.ErrConflict):
		return http.StatusConflict, "device already registered"
	case errors.Is(err, simtracking.ErrAccuracyExceeded):
		return http.StatusUnprocessableEntity, err.Error()
	case errors.Is(err, simtracking.ErrInvalidInput):
		return http.StatusBadRequest, err.Error()
	case errors.Is(err, simtracking.ErrTenantRequired):
		return http.StatusUnauthorized, "tenant context required"
	default:
		return http.StatusInternalServerError, "internal error"
	}
}

// simFlash is the user-facing web form message.
func simFlash(err error) string {
	switch {
	case errors.Is(err, simtracking.ErrConflict):
		return "That IMEI/MSISDN is already registered"
	case errors.Is(err, simtracking.ErrNotFound):
		return "Vehicle, driver or device not found in this organisation"
	case errors.Is(err, simtracking.ErrInvalidInput):
		return fmt.Sprintf("Invalid device: %v", err)
	default:
		return "SIM device operation failed"
	}
}

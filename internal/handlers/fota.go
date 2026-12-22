package handlers

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"transport-app/internal/fota"
	"transport-app/internal/middleware"
	"transport-app/internal/shared"
)

// FOTAHandlers serves the firmware release/rollout console and the device
// progress API. Reuses the existing telemetry RBAC (no new permissions).
type FOTAHandlers struct {
	*App
	Svc *fota.Service
}

func NewFOTAHandlers(app *App) *FOTAHandlers { return &FOTAHandlers{App: app} }

func (h *FOTAHandlers) svc() *fota.Service {
	if h.Svc == nil {
		h.Svc = fota.NewService(h.DB)
	}
	return h.Svc
}

// Routes mounts the browser console; every route carries a telemetry
// permission.
func (h *FOTAHandlers) Routes(r chi.Router) {
	read := middleware.ResourcePermission(h.AuthSrv, "telemetry", "read")
	create := middleware.ResourcePermission(h.AuthSrv, "telemetry", "update")
	update := middleware.ResourcePermission(h.AuthSrv, "telemetry", "update")

	r.With(read).Get("/", h.Page)
	r.With(read).Get("/api/releases", h.ListReleases)
	r.With(read).Get("/api/campaigns", h.ListCampaigns)
	r.With(read).Get("/jobs/{id}", h.JobDetail)
	r.With(create).Post("/releases", h.CreateRelease)
	r.With(update).Post("/releases/{id}/publish", h.PublishRelease)
	r.With(create).Post("/campaigns", h.CreateCampaign)
	r.With(update).Post("/campaigns/{id}/start", h.StartCampaign)
	r.With(update).Post("/campaigns/{id}/pause", h.PauseCampaign)
	r.With(update).Post("/jobs/{id}/rollback", h.Rollback)
}

// RegisterAPIRoutes mounts the device-facing endpoints. They sit behind the
// bearer API auth (like telemetry) and carry no per-route permission gate.
func (h *FOTAHandlers) RegisterAPIRoutes(r chi.Router) {
	r.Get("/device/jobs", h.DeviceJobs)
	r.Post("/device/jobs/{id}/progress", h.DeviceProgress)
}

func fotaTenant(r *http.Request) string {
	return string(shared.TenantIDFromContext(r.Context()))
}

func (h *FOTAHandlers) actorID(r *http.Request) string {
	user, _ := h.getUserFromContext(r)
	if user == nil {
		return ""
	}
	return user.UserID
}

func (h *FOTAHandlers) writeErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, fota.ErrNotFound):
		WriteJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
	case errors.Is(err, fota.ErrTenantRequired):
		WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "tenant required"})
	case errors.Is(err, fota.ErrIllegalTransition):
		WriteJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case errors.Is(err, fota.ErrChecksumRequired), errors.Is(err, fota.ErrValidation), errors.Is(err, fota.ErrRollbackTarget):
		WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	default:
		WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
	}
}

func (h *FOTAHandlers) redirectFlash(w http.ResponseWriter, r *http.Request, flash, errMsg string) {
	target := "/fota"
	q := []string{}
	if flash != "" {
		q = append(q, "flash="+url.QueryEscape(flash))
	}
	if errMsg != "" {
		q = append(q, "error="+url.QueryEscape(errMsg))
	}
	if len(q) > 0 {
		target += "?" + strings.Join(q, "&")
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// Page renders the firmware console.
func (h *FOTAHandlers) Page(w http.ResponseWriter, r *http.Request) {
	user, _ := h.getUserFromContext(r)
	tenantID := fotaTenant(r)
	releases, err := h.svc().ListReleases(r.Context(), tenantID, 50)
	if err != nil {
		http.Error(w, "failed to load firmware releases", http.StatusInternalServerError)
		return
	}
	campaigns, err := h.svc().ListCampaigns(r.Context(), tenantID, 50)
	if err != nil {
		http.Error(w, "failed to load fota campaigns", http.StatusInternalServerError)
		return
	}
	var jobs []fota.Job
	if campaignID := strings.TrimSpace(r.URL.Query().Get("campaign_id")); campaignID != "" {
		jobs, _ = h.svc().ListCampaignJobs(r.Context(), tenantID, campaignID)
	}
	h.renderPage(w, r, "fota.html", PageData{
		Title: "Firmware Updates",
		User:  user,
		Extra: map[string]interface{}{
			"Releases":   releases,
			"Campaigns":  campaigns,
			"Jobs":       jobs,
			"CampaignID": r.URL.Query().Get("campaign_id"),
			"Flash":      r.URL.Query().Get("flash"),
			"Error":      r.URL.Query().Get("error"),
		},
	})
}

func (h *FOTAHandlers) ListReleases(w http.ResponseWriter, r *http.Request) {
	releases, err := h.svc().ListReleases(r.Context(), fotaTenant(r), 100)
	if err != nil {
		h.writeErr(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, map[string]any{"releases": releases, "total": len(releases)})
}

func (h *FOTAHandlers) ListCampaigns(w http.ResponseWriter, r *http.Request) {
	campaigns, err := h.svc().ListCampaigns(r.Context(), fotaTenant(r), 100)
	if err != nil {
		h.writeErr(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, map[string]any{"campaigns": campaigns, "total": len(campaigns)})
}

// JobDetail is the tenant-scoped read-by-id used by the console: another
// tenant's id must answer 404, never 403 with leaked existence.
func (h *FOTAHandlers) JobDetail(w http.ResponseWriter, r *http.Request) {
	tenantID := fotaTenant(r)
	id := chi.URLParam(r, "id")
	job, err := h.svc().GetJob(r.Context(), tenantID, id)
	if err != nil {
		h.writeErr(w, err)
		return
	}
	events, err := h.svc().ListJobEvents(r.Context(), tenantID, id)
	if err != nil {
		h.writeErr(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, map[string]any{"job": job, "events": events})
}

func (h *FOTAHandlers) CreateRelease(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.redirectFlash(w, r, "", "invalid form")
		return
	}
	pkgBytes, _ := strconv.ParseInt(strings.TrimSpace(r.FormValue("package_bytes")), 10, 64)
	_, err := h.svc().CreateRelease(r.Context(), fota.ReleaseInput{
		TenantID:       fotaTenant(r),
		DeviceModel:    r.FormValue("device_model"),
		Version:        r.FormValue("version"),
		PackageURL:     r.FormValue("package_url"),
		ChecksumSHA256: r.FormValue("checksum_sha256"),
		PackageBytes:   pkgBytes,
		ReleaseNotes:   r.FormValue("release_notes"),
		Mandatory:      r.FormValue("mandatory") == "1",
		CreatedBy:      h.actorID(r),
	})
	if err != nil {
		h.redirectFlash(w, r, "", err.Error())
		return
	}
	h.redirectFlash(w, r, "release created", "")
}

func (h *FOTAHandlers) PublishRelease(w http.ResponseWriter, r *http.Request) {
	_, err := h.svc().PublishRelease(r.Context(), fotaTenant(r), chi.URLParam(r, "id"))
	if err != nil {
		h.redirectFlash(w, r, "", err.Error())
		return
	}
	h.redirectFlash(w, r, "release published", "")
}

func (h *FOTAHandlers) CreateCampaign(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.redirectFlash(w, r, "", "invalid form")
		return
	}
	rollout := 100
	if raw := strings.TrimSpace(r.FormValue("rollout_percent")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil {
			h.redirectFlash(w, r, "", "rollout_percent must be a number")
			return
		}
		rollout = n
	}
	_, err := h.svc().CreateCampaign(r.Context(), fota.CampaignInput{
		TenantID:       fotaTenant(r),
		Name:           r.FormValue("name"),
		ReleaseID:      r.FormValue("release_id"),
		DeviceModel:    r.FormValue("device_model"),
		RolloutPercent: &rollout,
		TargetJSON:     r.FormValue("target_json"),
		ScheduledAt:    r.FormValue("scheduled_at"),
		CreatedBy:      h.actorID(r),
	})
	if err != nil {
		h.redirectFlash(w, r, "", err.Error())
		return
	}
	h.redirectFlash(w, r, "campaign created", "")
}

func (h *FOTAHandlers) StartCampaign(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	_, created, err := h.svc().StartCampaign(r.Context(), fotaTenant(r), id)
	if err != nil {
		h.redirectFlash(w, r, "", err.Error())
		return
	}
	h.redirectFlash(w, r, strconv.Itoa(created)+" device jobs created", "")
}

func (h *FOTAHandlers) PauseCampaign(w http.ResponseWriter, r *http.Request) {
	if _, err := h.svc().PauseCampaign(r.Context(), fotaTenant(r), chi.URLParam(r, "id")); err != nil {
		h.redirectFlash(w, r, "", err.Error())
		return
	}
	h.redirectFlash(w, r, "campaign paused", "")
}

func (h *FOTAHandlers) Rollback(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.redirectFlash(w, r, "", "invalid form")
		return
	}
	id := chi.URLParam(r, "id")
	_, err := h.svc().Rollback(r.Context(), fotaTenant(r), id, r.FormValue("target_version"))
	if err != nil {
		h.redirectFlash(w, r, "", err.Error())
		return
	}
	h.redirectFlash(w, r, "job rolled back", "")
}

// DeviceJobs is the in-cab fetch-next. The X-Device-Token proves the caller
// is the registered device; the tenant bearer alone is not enough.
func (h *FOTAHandlers) DeviceJobs(w http.ResponseWriter, r *http.Request) {
	ref := strings.TrimSpace(r.URL.Query().Get("device_id"))
	dev, err := h.authenticateDevice(r, ref)
	if err != nil {
		writeDeviceAuthError(w, err)
		return
	}
	jobs, err := h.svc().FetchJobsForDevice(r.Context(), fotaTenant(r), dev.ID)
	if err != nil {
		h.writeErr(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, map[string]any{"jobs": jobs, "total": len(jobs)})
}

type deviceProgressRequest struct {
	DeviceID    string          `json:"device_id"`
	Status      string          `json:"status"`
	ProgressPct int             `json:"progress_pct"`
	Message     string          `json:"message"`
	Details     json.RawMessage `json:"details"`
}

func (h *FOTAHandlers) DeviceProgress(w http.ResponseWriter, r *http.Request) {
	var body deviceProgressRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json body"})
		return
	}
	dev, err := h.authenticateDevice(r, body.DeviceID)
	if err != nil {
		writeDeviceAuthError(w, err)
		return
	}
	job, err := h.svc().ReportProgress(r.Context(), fota.ProgressInput{
		TenantID:    fotaTenant(r),
		DeviceID:    dev.ID,
		JobID:       chi.URLParam(r, "id"),
		Status:      body.Status,
		ProgressPct: body.ProgressPct,
		Message:     body.Message,
		Details:     string(body.Details),
	})
	if err != nil {
		h.writeErr(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, job)
}

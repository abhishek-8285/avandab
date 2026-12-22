package handlers

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"transport-app/internal/epod"
	"transport-app/internal/middleware"
	"transport-app/internal/shared"
)

// EPODExceptionHandlers serves the ePOD exception queue and resolution loop.
// It reuses the trip permissions: trips:read for the queue, trips:update for
// decisions (the same gate the POD submission API already uses).
type EPODExceptionHandlers struct {
	*App
	svc    *epod.Service
	assist *epod.Assist
}

func NewEPODExceptionHandlers(app *App, svc *epod.Service) *EPODExceptionHandlers {
	if svc == nil && app != nil {
		svc = epod.NewService(app.DB)
	}
	return &EPODExceptionHandlers{App: app, svc: svc}
}

// Service exposes the application layer for the POD submission hook and the
// agent tool. Nil-safe for handler tests that do not build the module.
func (h *EPODExceptionHandlers) Service() *epod.Service {
	if h == nil {
		return nil
	}
	return h.svc
}

// SetAssist wires the optional AI assist (approval-gated). Left nil in
// deployments without an agent, where every assist endpoint fails closed.
func (h *EPODExceptionHandlers) SetAssist(a *epod.Assist) {
	if h != nil {
		h.assist = a
	}
}

func (h *EPODExceptionHandlers) Routes(r chi.Router) {
	r.With(middleware.ResourcePermission(h.AuthSrv, "trips", "read")).Get("/", h.Index)
	r.With(middleware.ResourcePermission(h.AuthSrv, "trips", "read")).Get("/api/exceptions", h.ListJSON)
	r.With(middleware.ResourcePermission(h.AuthSrv, "trips", "read")).Get("/api/exceptions/{id}", h.ShowJSON)
	r.With(middleware.ResourcePermission(h.AuthSrv, "trips", "read")).Get("/{id}", h.Show)
	r.With(middleware.ResourcePermission(h.AuthSrv, "trips", "update")).Post("/{id}/ack", h.Acknowledge)
	r.With(middleware.ResourcePermission(h.AuthSrv, "trips", "update")).Post("/{id}/resolve", h.Resolve)
	r.With(middleware.ResourcePermission(h.AuthSrv, "trips", "update")).Post("/escalate", h.Escalate)
	r.With(middleware.ResourcePermission(h.AuthSrv, "trips", "update")).Post("/{id}/assist/summarize", h.AssistSummarize)
	r.With(middleware.ResourcePermission(h.AuthSrv, "trips", "update")).Post("/{id}/assist/propose", h.AssistPropose)
}

type epodStats struct {
	Total        int
	Open         int
	Acknowledged int
	Critical     int
	Escalated    int
}

func statsForExceptions(list []epod.Exception) epodStats {
	st := epodStats{Total: len(list)}
	for _, e := range list {
		switch e.Status {
		case epod.StatusOpen:
			st.Open++
		case epod.StatusAcknowledged:
			st.Acknowledged++
		}
		if e.Severity == epod.SeverityCritical {
			st.Critical++
		}
		if e.EscalatedAt != nil {
			st.Escalated++
		}
	}
	return st
}

func epodFilterFrom(r *http.Request) epod.Filter {
	return epod.Filter{
		Status:     strings.TrimSpace(r.URL.Query().Get("status")),
		Severity:   strings.TrimSpace(r.URL.Query().Get("severity")),
		AssignedTo: strings.TrimSpace(r.URL.Query().Get("assigned_to")),
		TripID:     strings.TrimSpace(r.URL.Query().Get("trip_id")),
	}
}

func (h *EPODExceptionHandlers) tenantOrFail(w http.ResponseWriter, r *http.Request) bool {
	if _, err := shared.RequireTenantID(r.Context()); err != nil {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return false
	}
	return true
}

// GET /epod-exceptions
func (h *EPODExceptionHandlers) Index(w http.ResponseWriter, r *http.Request) {
	if !h.tenantOrFail(w, r) {
		return
	}
	session, _ := h.getUserFromContext(r)
	filter := epodFilterFrom(r)
	list, err := h.svc.List(r.Context(), filter)
	if err != nil {
		http.Error(w, "Failed to load ePOD exceptions", http.StatusInternalServerError)
		return
	}
	h.renderPage(w, r, "epod_exception_queue.html", PageData{
		Title: "ePOD exceptions",
		User:  session,
		Extra: map[string]interface{}{
			"Exceptions": list,
			"Filter":     filter,
			"Stats":      statsForExceptions(list),
			"Error":      r.URL.Query().Get("error"),
			"OK":         r.URL.Query().Get("ok"),
		},
	})
}

// GET /epod-exceptions/api/exceptions
func (h *EPODExceptionHandlers) ListJSON(w http.ResponseWriter, r *http.Request) {
	if !h.tenantOrFail(w, r) {
		return
	}
	list, err := h.svc.List(r.Context(), epodFilterFrom(r))
	if err != nil {
		writeEPODJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to list ePOD exceptions"})
		return
	}
	writeEPODJSON(w, http.StatusOK, map[string]any{"exceptions": list, "count": len(list)})
}

// GET /epod-exceptions/{id}
func (h *EPODExceptionHandlers) Show(w http.ResponseWriter, r *http.Request) {
	if !h.tenantOrFail(w, r) {
		return
	}
	session, _ := h.getUserFromContext(r)
	ex, err := h.svc.Get(r.Context(), chi.URLParam(r, "id"))
	if errors.Is(err, epod.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "Failed to load ePOD exception", http.StatusInternalServerError)
		return
	}
	actions, err := h.svc.Actions(r.Context(), ex.ID)
	if err != nil {
		http.Error(w, "Failed to load ePOD exception audit", http.StatusInternalServerError)
		return
	}
	h.renderPage(w, r, "epod_exception_detail.html", PageData{
		Title: "ePOD exception " + ex.Type,
		User:  session,
		Extra: map[string]interface{}{
			"Exception": ex,
			"Actions":   actions,
			"Evidence":  evidenceMap(ex.EvidenceJSON),
			"AIEnabled": h.assist != nil,
			"Error":     r.URL.Query().Get("error"),
			"OK":        r.URL.Query().Get("ok"),
		},
	})
}

// GET /epod-exceptions/api/exceptions/{id}
func (h *EPODExceptionHandlers) ShowJSON(w http.ResponseWriter, r *http.Request) {
	if !h.tenantOrFail(w, r) {
		return
	}
	ex, err := h.svc.Get(r.Context(), chi.URLParam(r, "id"))
	if errors.Is(err, epod.ErrNotFound) {
		writeEPODJSON(w, http.StatusNotFound, map[string]any{"error": "not found"})
		return
	}
	if err != nil {
		writeEPODJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to load exception"})
		return
	}
	actions, _ := h.svc.Actions(r.Context(), ex.ID)
	writeEPODJSON(w, http.StatusOK, map[string]any{"exception": ex, "actions": actions})
}

// POST /epod-exceptions/{id}/ack
func (h *EPODExceptionHandlers) Acknowledge(w http.ResponseWriter, r *http.Request) {
	if !h.tenantOrFail(w, r) {
		return
	}
	id := chi.URLParam(r, "id")
	_, err := h.svc.Acknowledge(r.Context(), id, h.actor(r))
	if err != nil {
		h.backToException(w, r, id, err.Error(), "")
		return
	}
	h.backToException(w, r, id, "", "Exception acknowledged")
}

// POST /epod-exceptions/{id}/resolve
func (h *EPODExceptionHandlers) Resolve(w http.ResponseWriter, r *http.Request) {
	if !h.tenantOrFail(w, r) {
		return
	}
	id := chi.URLParam(r, "id")
	action := strings.TrimSpace(r.PostFormValue("action"))
	reason := strings.TrimSpace(r.PostFormValue("reason"))
	ex, err := h.svc.Resolve(r.Context(), id, action, reason, h.actor(r))
	if err != nil {
		h.backToException(w, r, id, err.Error(), "")
		return
	}
	h.backToException(w, r, id, "", fmt.Sprintf("Recorded %s (status %s)", action, ex.Status))
}

// POST /epod-exceptions/escalate
func (h *EPODExceptionHandlers) Escalate(w http.ResponseWriter, r *http.Request) {
	if !h.tenantOrFail(w, r) {
		return
	}
	n, err := h.svc.EscalateOverdue(r.Context())
	if err != nil {
		if wantsJSON(r) {
			writeEPODJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		http.Redirect(w, r, "/epod-exceptions?error="+url.QueryEscape(err.Error()), http.StatusSeeOther)
		return
	}
	if wantsJSON(r) {
		writeEPODJSON(w, http.StatusOK, map[string]any{"escalated": n})
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/epod-exceptions?ok=%s",
		url.QueryEscape(fmt.Sprintf("%d exception(s) escalated", n))), http.StatusSeeOther)
}

// POST /epod-exceptions/{id}/assist/summarize
func (h *EPODExceptionHandlers) AssistSummarize(w http.ResponseWriter, r *http.Request) {
	if !h.tenantOrFail(w, r) {
		return
	}
	id := chi.URLParam(r, "id")
	ex, err := h.svc.Get(r.Context(), id)
	if err != nil {
		h.assistError(w, r, id, err)
		return
	}
	summary, err := h.assist.Summarize(r.Context(), *ex)
	if err != nil {
		h.assistError(w, r, id, err)
		return
	}
	if err := h.svc.AuditAIAction(r.Context(), id, epod.ActionAISummary, summary, "ai"); err != nil {
		h.assistError(w, r, id, err)
		return
	}
	if wantsJSON(r) {
		writeEPODJSON(w, http.StatusOK, map[string]any{"summary": summary})
		return
	}
	h.backToException(w, r, id, "", "AI summary: "+summary)
}

// POST /epod-exceptions/{id}/assist/propose
func (h *EPODExceptionHandlers) AssistPropose(w http.ResponseWriter, r *http.Request) {
	if !h.tenantOrFail(w, r) {
		return
	}
	id := chi.URLParam(r, "id")
	action := strings.TrimSpace(r.PostFormValue("action"))
	reason := strings.TrimSpace(r.PostFormValue("reason"))
	ex, err := h.svc.Get(r.Context(), id)
	if err != nil {
		h.assistError(w, r, id, err)
		return
	}
	proposalID, err := h.assist.Propose(r.Context(), *ex, action, reason)
	if err != nil {
		h.assistError(w, r, id, err)
		return
	}
	if err := h.svc.AuditAIAction(r.Context(), id, epod.ActionAIProposal,
		fmt.Sprintf("%s proposal %s", action, proposalID), "ai"); err != nil {
		h.assistError(w, r, id, err)
		return
	}
	if wantsJSON(r) {
		writeEPODJSON(w, http.StatusOK, map[string]any{"proposal_id": proposalID, "status": "pending_approval"})
		return
	}
	h.backToException(w, r, id, "", "AI proposal submitted for admin approval: "+proposalID)
}

func (h *EPODExceptionHandlers) assistError(w http.ResponseWriter, r *http.Request, id string, err error) {
	if errors.Is(err, epod.ErrAIUnavailable) {
		if wantsJSON(r) {
			writeEPODJSON(w, http.StatusServiceUnavailable, map[string]any{"error": err.Error()})
			return
		}
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	if errors.Is(err, epod.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	h.backToException(w, r, id, err.Error(), "")
}

func (h *EPODExceptionHandlers) actor(r *http.Request) string {
	if session, _ := h.getUserFromContext(r); session != nil && session.UserID != "" {
		return session.UserID
	}
	return "api"
}

func (h *EPODExceptionHandlers) backToException(w http.ResponseWriter, r *http.Request, id, errMsg, okMsg string) {
	q := url.Values{}
	if errMsg != "" {
		q.Set("error", errMsg)
	}
	if okMsg != "" {
		q.Set("ok", okMsg)
	}
	target := "/epod-exceptions/" + url.PathEscape(id)
	if enc := q.Encode(); enc != "" {
		target += "?" + enc
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func evidenceMap(raw string) map[string]any {
	out := map[string]any{}
	if raw == "" {
		return out
	}
	_ = json.Unmarshal([]byte(raw), &out)
	return out
}

func writeEPODJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

// PriorPOD is the pre-submission duplicate check: read BEFORE the new POD is
// saved, then handed to Observe so a second POD is recognized afterwards.
func (h *EPODExceptionHandlers) PriorPOD(ctx context.Context, tripID, stopID string) (bool, error) {
	if h == nil || h.svc == nil || stopID == "" {
		return false, nil
	}
	return h.svc.StopHasPOD(ctx, tripID, stopID)
}

// Observe runs exception detection for one POD attempt. It is best-effort by
// design: a detection failure is logged and never fails the POD response.
func (h *EPODExceptionHandlers) Observe(ctx context.Context, obs epod.Observation) {
	if h == nil || h.svc == nil {
		return
	}
	created, err := h.svc.EvaluateSubmission(ctx, obs)
	if err != nil {
		slog.WarnContext(ctx, "epod: exception detection failed",
			"trip_id", obs.TripID, "stop_id", obs.StopID, "error", err)
		return
	}
	if len(created) > 0 {
		slog.InfoContext(ctx, "epod: exceptions recorded",
			"trip_id", obs.TripID, "stop_id", obs.StopID, "count", len(created))
	}
}

// podAttachmentMeta fingerprints locally stored POD artifacts for the
// duplicate/suspicious rules. External URLs are returned bare: the detector
// must never call an unmeasurable attachment "empty".
func podAttachmentMeta(uploadBaseDir, podURL string) (epod.Attachment, bool) {
	a := epod.Attachment{URL: podURL}
	if !strings.HasPrefix(podURL, "/uploads/pod/") {
		return a, false
	}
	name := strings.TrimPrefix(podURL, "/uploads/pod/")
	data, err := os.ReadFile(filepath.Join(uploadBaseDir, "pod", filepath.Base(name)))
	if err != nil {
		return a, false
	}
	sum := sha256.Sum256(data)
	a.SHA256 = hex.EncodeToString(sum[:])
	a.SizeBytes = int64(len(data))
	head := data
	if len(head) > 512 {
		head = head[:512]
	}
	if len(head) > 0 {
		a.MIME = http.DetectContentType(head)
	}
	return a, true
}

func epodOptionalFloat(raw string) *float64 {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return nil
	}
	return &v
}

func epodFloatOrZero(raw string) float64 {
	if v := epodOptionalFloat(raw); v != nil {
		return *v
	}
	return 0
}
func saveUploadedPODFile(header *multipart.FileHeader, baseDir string) (string, error) {
	if header == nil {
		return "", nil
	}
	file, err := header.Open()
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()

	buf := make([]byte, 512)
	n, err := io.ReadFull(file, buf)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return "", err
	}
	if n == 0 {
		return "", nil
	}

	detected := http.DetectContentType(buf[:n])
	ext := safePODExtension(header.Filename, detected)

	podDir := "pod"
	uploadRoot, err := openUploadRoot(baseDir)
	if err != nil {
		return "", err
	}
	defer func() { _ = uploadRoot.Close() }()
	if err := uploadRoot.MkdirAll(podDir, 0o750); err != nil {
		return "", err
	}

	filename := uuid.NewString() + ext
	targetPath := filepath.Join(podDir, filename)

	dest, err := uploadRoot.Create(targetPath)
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(dest, io.MultiReader(bytes.NewReader(buf[:n]), file)); err != nil {
		_ = dest.Close()
		_ = uploadRoot.Remove(targetPath)
		return "", err
	}
	if err := dest.Close(); err != nil {
		_ = uploadRoot.Remove(targetPath)
		return "", err
	}

	return "/uploads/pod/" + filename, nil
}

func saveBase64PODImage(dataURI, baseDir string) (string, error) {
	parts := strings.SplitN(dataURI, ",", 2)
	if len(parts) != 2 {
		return "", errors.New("invalid data uri")
	}
	header := parts[0]
	data := parts[1]

	ext := ".png"
	if strings.Contains(header, "image/jpeg") || strings.Contains(header, "image/jpg") {
		ext = ".jpg"
	} else if strings.Contains(header, "image/webp") {
		ext = ".webp"
	}

	raw, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		return "", err
	}

	podDir := "pod"
	uploadRoot, err := openUploadRoot(baseDir)
	if err != nil {
		return "", err
	}
	defer func() { _ = uploadRoot.Close() }()
	if err := uploadRoot.MkdirAll(podDir, 0o750); err != nil {
		return "", err
	}

	filename := uuid.NewString() + ext
	targetPath := filepath.Join(podDir, filename)
	out, err := uploadRoot.OpenFile(targetPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return "", err
	}
	if _, err := out.Write(raw); err != nil {
		_ = out.Close()
		return "", err
	}
	if err := out.Close(); err != nil {
		return "", err
	}
	return "/uploads/pod/" + filename, nil
}

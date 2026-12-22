package handlers

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"transport-app/internal/masterimport"
	"transport-app/internal/shared"
	"transport-app/internal/shared/id"
)

// MasterImportHandlers serves the spreadsheet import desk. It reuses the
// existing master permissions (vehicles/drivers/customers/routes/freight_audit)
// instead of seeding new ones.
type MasterImportHandlers struct {
	*App
	svc *masterimport.Service
}

// NewMasterImportHandlers wires the import service over the app database and
// the existing master services.
func NewMasterImportHandlers(app *App) *MasterImportHandlers {
	writer := &importMasterWriter{app: app}
	return &MasterImportHandlers{
		App: app,
		svc: masterimport.NewService(masterimport.NewRepository(app.DB), writer, id.NewUUIDGenerator()),
	}
}

// Routes mounts the session-cookie web UI plus its JSON twins under /imports.
func (h *MasterImportHandlers) Routes(r chi.Router) {
	r.Use(h.importGate())
	r.Get("/", h.Index)
	r.Get("/templates", h.Index)
	r.Post("/templates", h.CreateTemplate)
	r.Post("/upload", h.Upload)
	r.Get("/jobs", h.ListJobs)
	r.Get("/jobs/{id}", h.JobDetail)
	r.Post("/jobs/{id}/mapping", h.UpdateMapping)
	r.Post("/jobs/{id}/commit", h.Commit)
	r.Post("/jobs/{id}/cancel", h.Cancel)

	r.Get("/api/templates", h.ListTemplatesJSON)
	r.Post("/api/templates", h.CreateTemplateJSON)
	r.Post("/api/upload", h.UploadJSON)
	r.Get("/api/jobs", h.ListJobsJSON)
	r.Get("/api/jobs/{id}", h.JobDetailJSON)
	r.Post("/api/jobs/{id}/mapping", h.UpdateMappingJSON)
	r.Post("/api/jobs/{id}/commit", h.CommitJSON)
	r.Post("/api/jobs/{id}/cancel", h.CancelJSON)
}

// RegisterAPIRoutes mounts the Bearer-token JSON API under /api/v1/imports.
func (h *MasterImportHandlers) RegisterAPIRoutes(r chi.Router) {
	r.Route("/api/v1/imports", func(r chi.Router) {
		r.Use(h.importGate())
		r.Get("/templates", h.ListTemplatesJSON)
		r.Post("/templates", h.CreateTemplateJSON)
		r.Post("/upload", h.UploadJSON)
		r.Get("/jobs", h.ListJobsJSON)
		r.Get("/jobs/{id}", h.JobDetailJSON)
		r.Post("/jobs/{id}/mapping", h.UpdateMappingJSON)
		r.Post("/jobs/{id}/commit", h.CommitJSON)
		r.Post("/jobs/{id}/cancel", h.CancelJSON)
	})
}

// ── RBAC ───────────────────────────────────────────────────────────────────

func importActions() []string { return []string{"read", "create", "update", "write"} }

func (h *MasterImportHandlers) hasAny(r *http.Request, actions ...string) bool {
	session, ok := h.getUserFromContext(r)
	if !ok || session == nil {
		return false
	}
	if h.AuthSrv == nil {
		return true
	}
	for _, e := range masterimport.EntityTypes {
		for _, a := range actions {
			if h.AuthSrv.Can(session.UserID, e.Resource(), a) {
				return true
			}
		}
	}
	return false
}

// importGate requires at least one permission related to a master import.
func (h *MasterImportHandlers) importGate() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if _, ok := h.getUserFromContext(r); !ok && h.AuthSrv != nil {
				h.deny(w, r, http.StatusUnauthorized, "authentication required")
				return
			}
			if !h.hasAny(r, importActions()...) {
				h.deny(w, r, http.StatusForbidden, "insufficient permissions")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func (h *MasterImportHandlers) canEntity(r *http.Request, entity masterimport.EntityType, action string) bool {
	session, ok := h.getUserFromContext(r)
	if !ok || session == nil {
		return false
	}
	if h.AuthSrv == nil {
		return true
	}
	return h.AuthSrv.Can(session.UserID, entity.Resource(), action)
}

func (h *MasterImportHandlers) requireEntity(w http.ResponseWriter, r *http.Request, entity masterimport.EntityType, action string) bool {
	if h.canEntity(r, entity, action) {
		return true
	}
	h.deny(w, r, http.StatusForbidden, "insufficient permission for "+string(entity))
	return false
}

func (h *MasterImportHandlers) tenant(w http.ResponseWriter, r *http.Request) (string, bool) {
	tid, err := shared.RequireTenantID(r.Context())
	if err != nil {
		h.deny(w, r, http.StatusUnauthorized, "tenant not resolved")
		return "", false
	}
	return string(tid), true
}

// ── JSON / HTML plumbing ───────────────────────────────────────────────────

func importWantsJSON(r *http.Request) bool {
	return strings.Contains(r.URL.Path, "/api/") ||
		strings.Contains(r.Header.Get("Accept"), "application/json") ||
		strings.HasPrefix(r.Header.Get("Content-Type"), "application/json")
}

func (h *MasterImportHandlers) deny(w http.ResponseWriter, r *http.Request, status int, msg string) {
	if importWantsJSON(r) {
		writeJSONError(w, status, msg)
		return
	}
	if status == http.StatusUnauthorized {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	if msg == "" {
		msg = http.StatusText(status)
	}
	http.Error(w, msg, status)
}

func (h *MasterImportHandlers) fail(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, masterimport.ErrNotFound):
		h.deny(w, r, http.StatusNotFound, "import record not found")
	case errors.Is(err, masterimport.ErrUnsupported), errors.Is(err, masterimport.ErrInvalid):
		h.deny(w, r, http.StatusBadRequest, err.Error())
	case errors.Is(err, masterimport.ErrState), errors.Is(err, masterimport.ErrCancelled):
		h.deny(w, r, http.StatusConflict, err.Error())
	default:
		slog.Error("master import failed", "path", r.URL.Path, "error", err)
		h.deny(w, r, http.StatusInternalServerError, "import operation failed")
	}
}

// visible reports whether the caller may see this entity at all (read or a
// write permission). Lists are filtered so one master's RBAC does not expose
// another master's import jobs inside the same tenant.
func (h *MasterImportHandlers) visible(r *http.Request, e masterimport.EntityType) bool {
	for _, a := range []string{"read", "create", "update", "write"} {
		if h.canEntity(r, e, a) {
			return true
		}
	}
	return false
}

func (h *MasterImportHandlers) visibleTemplates(r *http.Request, in []*masterimport.Template) []*masterimport.Template {
	out := make([]*masterimport.Template, 0, len(in))
	for _, t := range in {
		if h.visible(r, t.EntityType) {
			out = append(out, t)
		}
	}
	return out
}

func (h *MasterImportHandlers) visibleJobs(r *http.Request, in []*masterimport.Job) []*masterimport.Job {
	out := make([]*masterimport.Job, 0, len(in))
	for _, j := range in {
		if h.visible(r, j.EntityType) {
			out = append(out, j)
		}
	}
	return out
}

func (h *MasterImportHandlers) redirect(w http.ResponseWriter, r *http.Request, to string) {
	if importWantsJSON(r) {
		writeJSON(w, http.StatusOK, map[string]string{"redirect": to})
		return
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// ── Pages ─────────────────────────────────────────────────────────────────

// Index renders templates, recent jobs and the create/upload forms.
func (h *MasterImportHandlers) Index(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	session, _ := h.getUserFromContext(r)
	templates, err := h.svc.ListTemplates(r.Context(), tenant, "")
	if err != nil {
		h.fail(w, r, err)
		return
	}
	jobs, err := h.svc.ListJobs(r.Context(), tenant, 50, 0)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	templates = h.visibleTemplates(r, templates)
	jobs = h.visibleJobs(r, jobs)
	h.renderPage(w, r, "import_index.html", PageData{
		Title: "Master Import",
		User:  session,
		Extra: map[string]interface{}{
			"Templates":   templates,
			"Jobs":        jobs,
			"Entities":    masterimport.EntityTypes,
			"DateFormats": dateFormatOptions,
			"UpdateModes": updateModeOptions,
		},
	})
}

var dateFormatOptions = []string{"YYYY-MM-DD", "DD/MM/YYYY", "DD-MM-YYYY", "MM/DD/YYYY", "YYYY/MM/DD", "DD-MMM-YYYY"}

var updateModeOptions = []string{"skip", "update"}

// JobDetail renders one job with mapping form and row error table.
func (h *MasterImportHandlers) JobDetail(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	detail, err := h.svc.GetJobDetail(r.Context(), tenant, chi.URLParam(r, "id"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if !h.requireEntity(w, r, detail.Job.EntityType, "read") {
		return
	}
	session, _ := h.getUserFromContext(r)
	preview := detail.Rows
	if len(preview) > 100 {
		preview = preview[:100]
	}
	firstRow := map[string]string{}
	if len(detail.Rows) > 0 {
		firstRow = detail.Rows[0].Raw
	}
	h.renderPage(w, r, "import_job.html", PageData{
		Title: "Import " + detail.Job.SourceFile,
		User:  session,
		Extra: map[string]interface{}{
			"Job":          detail.Job,
			"Template":     detail.Template,
			"Rows":         detail.Rows,
			"RowsPreview":  preview,
			"RowsTotal":    len(detail.Rows),
			"FirstRow":     firstRow,
			"ErrorRows":    detail.ErrorRows,
			"Headers":      detail.Headers,
			"Mapping":      detail.Mapping,
			"Options":      detail.Options,
			"Fields":       masterimport.Fields(detail.Job.EntityType),
			"DedupeFields": masterimport.DedupeFields(detail.Job.EntityType),
			"DateFormats":  dateFormatOptions,
			"UpdateModes":  updateModeOptions,
			"NaturalKey":   masterimport.NaturalKeyLabel(detail.Job.EntityType, detail.Options),
		},
	})
}

// ListJobs renders the recent jobs page (same shell as Index).
func (h *MasterImportHandlers) ListJobs(w http.ResponseWriter, r *http.Request) {
	h.Index(w, r)
}

// ── Template create ───────────────────────────────────────────────────────

type templateRequest struct {
	Name       string               `json:"name"`
	EntityType string               `json:"entity_type"`
	FileFormat string               `json:"file_format"`
	ColumnMap  map[string]string    `json:"column_map"`
	Options    masterimport.Options `json:"options"`
}

func parseTemplateRequest(r *http.Request) (templateRequest, error) {
	var in templateRequest
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			return in, err
		}
		return in, nil
	}
	if err := r.ParseForm(); err != nil {
		return in, err
	}
	in.Name = r.PostFormValue("name")
	in.EntityType = r.PostFormValue("entity_type")
	in.FileFormat = r.PostFormValue("file_format")
	in.Options = masterimport.Options{
		DateFormat: r.PostFormValue("date_format"),
		DedupeKey:  r.PostFormValue("dedupe_key"),
		UpdateMode: r.PostFormValue("update_mode"),
	}
	return in, nil
}

func (h *MasterImportHandlers) createTemplate(w http.ResponseWriter, r *http.Request) (*masterimport.Template, bool) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return nil, false
	}
	in, err := parseTemplateRequest(r)
	if err != nil {
		h.deny(w, r, http.StatusBadRequest, "invalid request body")
		return nil, false
	}
	entity := masterimport.EntityType(strings.TrimSpace(in.EntityType))
	if !entity.Valid() {
		h.deny(w, r, http.StatusBadRequest, "unknown entity type")
		return nil, false
	}
	if !h.requireEntity(w, r, entity, "create") {
		return nil, false
	}
	session, _ := h.getUserFromContext(r)
	userID := ""
	if session != nil {
		userID = session.UserID
	}
	tpl, err := h.svc.CreateTemplate(r.Context(), tenant, userID, masterimport.TemplateInput{
		Name:       in.Name,
		EntityType: entity,
		FileFormat: in.FileFormat,
		ColumnMap:  in.ColumnMap,
		Options:    in.Options,
	})
	if err != nil {
		h.fail(w, r, err)
		return nil, false
	}
	return tpl, true
}

// CreateTemplate is the HTML form target.
func (h *MasterImportHandlers) CreateTemplate(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.createTemplate(w, r); !ok {
		return
	}
	h.redirect(w, r, "/imports")
}

// CreateTemplateJSON returns the created template.
func (h *MasterImportHandlers) CreateTemplateJSON(w http.ResponseWriter, r *http.Request) {
	tpl, ok := h.createTemplate(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusCreated, tpl)
}

// ListTemplatesJSON lists active templates.
func (h *MasterImportHandlers) ListTemplatesJSON(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	templates, err := h.svc.ListTemplates(r.Context(), tenant, r.URL.Query().Get("entity_type"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"templates": h.visibleTemplates(r, templates)})
}

// ── Upload ───────────────────────────────────────────────────────────────

func (h *MasterImportHandlers) upload(w http.ResponseWriter, r *http.Request) (*masterimport.Job, bool) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return nil, false
	}

	var (
		templateID, fileName, idemKey string
		data                          io.Reader
	)
	r.Body = http.MaxBytesReader(w, r.Body, maxMultipartBodyBytes)
	switch {
	case strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data"):
		if err := r.ParseMultipartForm(8 << 20); err != nil { //nolint:gosec // G120: request body capped by http.MaxBytesReader above
			h.deny(w, r, http.StatusBadRequest, "invalid multipart upload")
			return nil, false
		}
		file, header, err := r.FormFile("file")
		if err != nil {
			h.deny(w, r, http.StatusBadRequest, "file is required")
			return nil, false
		}
		defer func() { _ = file.Close() }()
		data = file
		fileName = header.Filename
		templateID = r.PostFormValue("template_id")
		idemKey = r.PostFormValue("idempotency_key")
	case strings.HasPrefix(r.Header.Get("Content-Type"), "application/json"):
		var in struct {
			TemplateID     string `json:"template_id"`
			FileName       string `json:"file_name"`
			Content        string `json:"content"`
			IdempotencyKey string `json:"idempotency_key"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			h.deny(w, r, http.StatusBadRequest, "invalid request body")
			return nil, false
		}
		templateID, fileName, idemKey = in.TemplateID, in.FileName, in.IdempotencyKey
		data = strings.NewReader(in.Content)
	default:
		// Raw text/csv body keeps the endpoint scriptable.
		templateID = r.URL.Query().Get("template_id")
		idemKey = r.URL.Query().Get("idempotency_key")
		fileName = r.URL.Query().Get("file_name")
		data = r.Body
	}

	tpl, err := h.svc.GetTemplate(r.Context(), tenant, templateID)
	if err != nil {
		h.fail(w, r, err)
		return nil, false
	}
	if !h.requireEntity(w, r, tpl.EntityType, "create") {
		return nil, false
	}
	session, _ := h.getUserFromContext(r)
	userID := ""
	if session != nil {
		userID = session.UserID
	}
	job, err := h.svc.Upload(r.Context(), masterimport.UploadInput{
		TenantID:       tenant,
		UserID:         userID,
		TemplateID:     templateID,
		FileName:       fileName,
		Data:           data,
		IdempotencyKey: idemKey,
	})
	if err != nil {
		h.fail(w, r, err)
		return nil, false
	}
	return job, true
}

// Upload stages a CSV file and runs validation.
func (h *MasterImportHandlers) Upload(w http.ResponseWriter, r *http.Request) {
	job, ok := h.upload(w, r)
	if !ok {
		return
	}
	h.redirect(w, r, "/imports/jobs/"+job.ID)
}

// UploadJSON stages a CSV file and returns the job.
func (h *MasterImportHandlers) UploadJSON(w http.ResponseWriter, r *http.Request) {
	job, ok := h.upload(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusCreated, job)
}

// ── Job actions ───────────────────────────────────────────────────────────

func (h *MasterImportHandlers) loadJobForAction(w http.ResponseWriter, r *http.Request, action string) (*masterimport.Job, bool) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return nil, false
	}
	job, err := h.svc.GetJob(r.Context(), tenant, chi.URLParam(r, "id"))
	if err != nil {
		h.fail(w, r, err)
		return nil, false
	}
	if !h.requireEntity(w, r, job.EntityType, action) {
		return nil, false
	}
	return job, true
}

func mappingFromRequest(r *http.Request) (map[string]string, masterimport.Options, error) {
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		var in struct {
			ColumnMap map[string]string    `json:"column_map"`
			Options   masterimport.Options `json:"options"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			return nil, in.Options, err
		}
		return in.ColumnMap, in.Options, nil
	}
	if err := r.ParseForm(); err != nil {
		return nil, masterimport.Options{}, err
	}
	mapping := map[string]string{}
	for i := 0; ; i++ {
		header := r.PostFormValue(fmt.Sprintf("hdr_%d", i))
		if header == "" {
			break
		}
		if field := strings.TrimSpace(r.PostFormValue(fmt.Sprintf("fld_%d", i))); field != "" {
			mapping[header] = field
		}
	}
	return mapping, masterimport.Options{
		DateFormat: r.PostFormValue("date_format"),
		DedupeKey:  r.PostFormValue("dedupe_key"),
		UpdateMode: r.PostFormValue("update_mode"),
	}, nil
}

func (h *MasterImportHandlers) updateMapping(w http.ResponseWriter, r *http.Request) (*masterimport.Job, bool) {
	job, ok := h.loadJobForAction(w, r, "create")
	if !ok {
		return nil, false
	}
	mapping, opts, err := mappingFromRequest(r)
	if err != nil {
		h.deny(w, r, http.StatusBadRequest, "invalid request body")
		return nil, false
	}
	tenant := job.TenantID
	updated, err := h.svc.Revalidate(r.Context(), tenant, job.ID, mapping, opts)
	if err != nil {
		h.fail(w, r, err)
		return nil, false
	}
	return updated, true
}

// UpdateMapping saves the mapping and revalidates all staged rows.
func (h *MasterImportHandlers) UpdateMapping(w http.ResponseWriter, r *http.Request) {
	job, ok := h.updateMapping(w, r)
	if !ok {
		return
	}
	h.redirect(w, r, "/imports/jobs/"+job.ID)
}

// UpdateMappingJSON saves the mapping and returns the job.
func (h *MasterImportHandlers) UpdateMappingJSON(w http.ResponseWriter, r *http.Request) {
	job, ok := h.updateMapping(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func (h *MasterImportHandlers) commit(w http.ResponseWriter, r *http.Request) (*masterimport.Job, bool) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return nil, false
	}
	job, err := h.svc.GetJob(r.Context(), tenant, chi.URLParam(r, "id"))
	if err != nil {
		h.fail(w, r, err)
		return nil, false
	}
	action := "create"
	if tpl, err := h.svc.GetTemplate(r.Context(), tenant, job.TemplateID); err == nil && tpl.Options.Normalized().UpdateMode == "update" {
		action = "update"
	}
	if !h.requireEntity(w, r, job.EntityType, action) {
		return nil, false
	}
	done, err := h.svc.Commit(r.Context(), tenant, job.ID)
	if err != nil {
		h.fail(w, r, err)
		return nil, false
	}
	return done, true
}

// Commit imports all valid rows.
func (h *MasterImportHandlers) Commit(w http.ResponseWriter, r *http.Request) {
	job, ok := h.commit(w, r)
	if !ok {
		return
	}
	h.redirect(w, r, "/imports/jobs/"+job.ID)
}

// CommitJSON imports all valid rows and returns the job.
func (h *MasterImportHandlers) CommitJSON(w http.ResponseWriter, r *http.Request) {
	job, ok := h.commit(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func (h *MasterImportHandlers) cancel(w http.ResponseWriter, r *http.Request) (*masterimport.Job, bool) {
	job, ok := h.loadJobForAction(w, r, "create")
	if !ok {
		return nil, false
	}
	cancelled, err := h.svc.Cancel(r.Context(), job.TenantID, job.ID)
	if err != nil {
		h.fail(w, r, err)
		return nil, false
	}
	return cancelled, true
}

// Cancel stops a job before it imports.
func (h *MasterImportHandlers) Cancel(w http.ResponseWriter, r *http.Request) {
	job, ok := h.cancel(w, r)
	if !ok {
		return
	}
	h.redirect(w, r, "/imports/jobs/"+job.ID)
}

// CancelJSON stops a job before it imports and returns it.
func (h *MasterImportHandlers) CancelJSON(w http.ResponseWriter, r *http.Request) {
	job, ok := h.cancel(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, job)
}

// ListJobsJSON lists recent jobs.
func (h *MasterImportHandlers) ListJobsJSON(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	jobs, err := h.svc.ListJobs(r.Context(), tenant, limit, offset)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"jobs": h.visibleJobs(r, jobs)})
}

// JobDetailJSON returns the job, template and staged rows.
func (h *MasterImportHandlers) JobDetailJSON(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	detail, err := h.svc.GetJobDetail(r.Context(), tenant, chi.URLParam(r, "id"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if !h.requireEntity(w, r, detail.Job.EntityType, "read") {
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

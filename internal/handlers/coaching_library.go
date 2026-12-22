package handlers

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"transport-app/internal/coaching"
	"transport-app/internal/middleware"
)

// Coaching module library console (00197/00199): the tenant-owned module
// catalog, the authoring editor, localized variants, risk-event mappings and
// asset registration. RBAC reuses the drivers permissions like the delivery
// console; no new permission rows.

// maxCoachingAssetBytes caps one coaching media upload (100 MB).
const maxCoachingAssetBytes = 100 << 20

// libraryRoutes mounts the module library HTML pages under /coaching/library.
func (h *CoachingHandlers) libraryRoutes(r chi.Router) {
	read := middleware.ResourcePermission(h.AuthSrv, "drivers", "read")
	write := middleware.ResourcePermission(h.AuthSrv, "drivers", "update")
	r.Route("/library", func(r chi.Router) {
		r.With(read).Get("/", h.LibraryList)
		r.With(write).Post("/seed", h.LibrarySeed)
		r.With(write).Get("/modules/new", h.ModuleEditorNew)
		r.With(write).Post("/modules", h.ModuleCreate)
		r.With(read).Get("/modules/{id}", h.ModuleEditor)
		r.With(write).Post("/modules/{id}", h.ModuleUpdate)
		r.With(write).Post("/modules/{id}/status", h.ModuleStatus)
		r.With(read).Get("/modules/{id}/localizations", h.ModuleLocalizations)
		r.With(write).Post("/modules/{id}/localizations", h.LocalizationUpsert)
		r.With(write).Post("/modules/{id}/localizations/delete", h.LocalizationDelete)
		r.With(write).Post("/modules/{id}/risk-events", h.RiskEventMap)
		r.With(write).Post("/modules/{id}/risk-events/delete", h.RiskEventUnmap)
		r.With(write).Post("/modules/{id}/assets", h.AssetUpload)
		r.With(write).Post("/modules/{id}/assets/{assetID}/delete", h.AssetDelete)
	})
}

// registerLibraryAPIRoutes mounts the JSON authoring API under
// /api/v1/coaching/library.
func (h *CoachingHandlers) registerLibraryAPIRoutes(r chi.Router) {
	r.Route("/library", func(r chi.Router) {
		read := middleware.RequirePermission(h.AuthSrv, "drivers", "read")
		write := middleware.RequirePermission(h.AuthSrv, "drivers", "update")
		r.With(read).Get("/modules", h.APIListLibraryModules)
		r.With(read).Get("/modules/{id}", h.APIGetModule)
		r.With(write).Post("/modules", h.APICreateModule)
		r.With(write).Put("/modules/{id}", h.APIUpdateModule)
		r.With(write).Post("/modules/{id}/status", h.APIUpdateModuleStatus)
		r.With(write).Post("/modules/{id}/localizations", h.APIUpsertLocalization)
		r.With(write).Post("/modules/{id}/risk-events", h.APIMapRiskEvent)
		r.With(write).Post("/modules/{id}/risk-events/delete", h.APIUnmapRiskEvent)
		r.With(write).Post("/modules/{id}/assets", h.APIRegisterAsset)
		r.With(write).Post("/seed", h.APISeedLibrary)
	})
}

// ---- HTML ----

// GET /coaching/library
func (h *CoachingHandlers) LibraryList(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, false)
	if !ok {
		return
	}
	session, _ := h.getUserFromContext(r)
	q := r.URL.Query()
	filter := coaching.ModuleFilter{
		Status: q.Get("status"), Category: q.Get("category"),
		Source: q.Get("source"), Search: q.Get("q"),
	}
	modules, err := h.service().LibraryModules(r.Context(), tenant, filter)
	if err != nil {
		h.renderError(w, http.StatusBadRequest, "Coaching Library", err.Error(), session)
		return
	}
	h.renderPage(w, r, "coaching_library.html", PageData{
		Title: "Coaching Library",
		User:  session,
		Extra: map[string]interface{}{
			"Modules": modules, "Status": filter.Status, "Category": filter.Category,
			"Source": filter.Source, "Search": filter.Search,
			"Statuses": coaching.ModuleStatuses(), "Categories": coaching.ModuleCategories(),
			"Sources": coaching.ModuleSources(), "Count": len(modules),
		},
	})
}

// POST /coaching/library/seed
func (h *CoachingHandlers) LibrarySeed(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, false)
	if !ok {
		return
	}
	created, err := h.service().SeedLibrary(r.Context(), tenant)
	if err != nil {
		http.SetCookie(w, flashCookie("flash_error", "Library seed failed: "+err.Error()))
		http.Redirect(w, r, "/coaching/library", http.StatusSeeOther)
		return
	}
	http.SetCookie(w, flashCookie("flash_success", fmt.Sprintf("Library seeded: %d new module(s)", created)))
	http.Redirect(w, r, "/coaching/library", http.StatusSeeOther)
}

// GET /coaching/library/modules/new
func (h *CoachingHandlers) ModuleEditorNew(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.tenant(w, r, false); !ok {
		return
	}
	h.renderModuleEditor(w, r, nil, nil)
}

// GET /coaching/library/modules/{id}
func (h *CoachingHandlers) ModuleEditor(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, false)
	if !ok {
		return
	}
	session, _ := h.getUserFromContext(r)
	detail, err := h.service().ModuleDetail(r.Context(), tenant, chi.URLParam(r, "id"))
	if errors.Is(err, coaching.ErrNotFound) {
		h.renderError(w, http.StatusNotFound, "Module Not Found", "The coaching module does not exist for this organisation.", session)
		return
	}
	if err != nil {
		h.renderError(w, http.StatusInternalServerError, "Coaching Library", err.Error(), session)
		return
	}
	h.renderModuleEditor(w, r, detail, nil)
}

func (h *CoachingHandlers) renderModuleEditor(w http.ResponseWriter, r *http.Request, detail *coaching.ModuleDetail, formErr error) {
	session, _ := h.getUserFromContext(r)
	extra := map[string]interface{}{
		"Categories": coaching.ModuleCategories(), "Statuses": coaching.ModuleStatuses(),
		"AssetTypes": coaching.AssetTypes(), "RiskEventSources": coaching.RiskEventSources(),
		"RiskEventTypes": coaching.RiskEventTypes(), "FormError": "",
	}
	title := "New Coaching Module"
	if formErr != nil {
		extra["FormError"] = formErr.Error()
	}
	if detail != nil {
		title = detail.Module.Title
		steps, err := coaching.ParseContentSteps(detail.Module.ContentJSON)
		if err != nil {
			steps = []coaching.ContentStep{{Type: coaching.StepPolicy}}
		}
		extra["Module"] = detail.Module
		extra["Steps"] = steps
		extra["Localizations"] = detail.Localizations
		extra["RiskEvents"] = detail.RiskEvents
		extra["Assets"] = detail.Assets
	} else {
		extra["Steps"] = []coaching.ContentStep{{Type: coaching.StepPolicy}}
	}
	h.renderPage(w, r, "coaching_module_editor.html", PageData{Title: title, User: session, Extra: extra})
}

// POST /coaching/library/modules
func (h *CoachingHandlers) ModuleCreate(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, false)
	if !ok {
		return
	}
	session, _ := h.getUserFromContext(r)
	in, err := moduleInputFromForm(r)
	if err != nil {
		h.redirectFormError(w, r, "/coaching/library/modules/new", err)
		return
	}
	m, err := h.service().CreateModule(r.Context(), tenant, session.UserID, in)
	if err != nil {
		h.redirectFormError(w, r, "/coaching/library/modules/new", err)
		return
	}
	http.SetCookie(w, flashCookie("flash_success", "Coaching module created"))
	http.Redirect(w, r, "/coaching/library/modules/"+url.PathEscape(m.ID), http.StatusSeeOther)
}

// POST /coaching/library/modules/{id}
func (h *CoachingHandlers) ModuleUpdate(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, false)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	in, err := moduleInputFromForm(r)
	if err != nil {
		h.redirectFormError(w, r, "/coaching/library/modules/"+url.PathEscape(id), err)
		return
	}
	if _, err := h.service().UpdateModule(r.Context(), tenant, id, in); err != nil {
		h.redirectFormError(w, r, "/coaching/library/modules/"+url.PathEscape(id), err)
		return
	}
	http.SetCookie(w, flashCookie("flash_success", "Coaching module saved"))
	http.Redirect(w, r, "/coaching/library/modules/"+url.PathEscape(id), http.StatusSeeOther)
}

// POST /coaching/library/modules/{id}/status
func (h *CoachingHandlers) ModuleStatus(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, false)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	if err := r.ParseForm(); err != nil {
		h.redirectFormError(w, r, "/coaching/library/modules/"+url.PathEscape(id), err)
		return
	}
	if _, err := h.service().SetModuleStatus(r.Context(), tenant, id, r.FormValue("status")); err != nil {
		h.redirectFormError(w, r, "/coaching/library/modules/"+url.PathEscape(id), err)
		return
	}
	http.SetCookie(w, flashCookie("flash_success", "Module status updated"))
	http.Redirect(w, r, "/coaching/library/modules/"+url.PathEscape(id), http.StatusSeeOther)
}

// GET /coaching/library/modules/{id}/localizations
func (h *CoachingHandlers) ModuleLocalizations(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, false)
	if !ok {
		return
	}
	session, _ := h.getUserFromContext(r)
	detail, err := h.service().ModuleDetail(r.Context(), tenant, chi.URLParam(r, "id"))
	if errors.Is(err, coaching.ErrNotFound) {
		h.renderError(w, http.StatusNotFound, "Module Not Found", "The coaching module does not exist for this organisation.", session)
		return
	}
	if err != nil {
		h.renderError(w, http.StatusInternalServerError, "Coaching Library", err.Error(), session)
		return
	}
	editLocale := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("locale")))
	var editing *coaching.Localization
	for i := range detail.Localizations {
		if detail.Localizations[i].Locale == editLocale {
			editing = &detail.Localizations[i]
		}
	}
	h.renderPage(w, r, "coaching_module_localizations.html", PageData{
		Title: detail.Module.Title + " — Localizations",
		User:  session,
		Extra: map[string]interface{}{
			"Module": detail.Module, "Localizations": detail.Localizations,
			"Editing": editing, "EditLocale": editLocale,
		},
	})
}

// POST /coaching/library/modules/{id}/localizations
func (h *CoachingHandlers) LocalizationUpsert(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, false)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	if err := r.ParseForm(); err != nil {
		h.redirectFormError(w, r, "/coaching/library/modules/"+url.PathEscape(id)+"/localizations", err)
		return
	}
	_, err := h.service().UpsertLocalization(r.Context(), tenant, id, coaching.LocalizationInput{
		Locale: r.FormValue("locale"), Title: r.FormValue("title"),
		Description: r.FormValue("description"), ContentJSON: r.FormValue("content_json"),
	})
	if err != nil {
		h.redirectFormError(w, r, "/coaching/library/modules/"+url.PathEscape(id)+"/localizations", err)
		return
	}
	http.SetCookie(w, flashCookie("flash_success", "Localization saved"))
	http.Redirect(w, r, "/coaching/library/modules/"+url.PathEscape(id)+"/localizations", http.StatusSeeOther)
}

// POST /coaching/library/modules/{id}/localizations/delete
func (h *CoachingHandlers) LocalizationDelete(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, false)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	if err := r.ParseForm(); err != nil {
		h.redirectFormError(w, r, "/coaching/library/modules/"+url.PathEscape(id)+"/localizations", err)
		return
	}
	if err := h.service().DeleteLocalization(r.Context(), tenant, id, r.FormValue("locale")); err != nil {
		h.redirectFormError(w, r, "/coaching/library/modules/"+url.PathEscape(id)+"/localizations", err)
		return
	}
	http.SetCookie(w, flashCookie("flash_success", "Localization removed"))
	http.Redirect(w, r, "/coaching/library/modules/"+url.PathEscape(id)+"/localizations", http.StatusSeeOther)
}

// POST /coaching/library/modules/{id}/risk-events
func (h *CoachingHandlers) RiskEventMap(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, false)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	if err := r.ParseForm(); err != nil {
		h.redirectFormError(w, r, "/coaching/library/modules/"+url.PathEscape(id), err)
		return
	}
	inserted, err := h.service().MapRiskEvent(r.Context(), tenant, id, r.FormValue("event_source"), r.FormValue("event_type"))
	if err != nil {
		h.redirectFormError(w, r, "/coaching/library/modules/"+url.PathEscape(id), err)
		return
	}
	msg := "Risk event mapped"
	if !inserted {
		msg = "Risk event already mapped"
	}
	http.SetCookie(w, flashCookie("flash_success", msg))
	http.Redirect(w, r, "/coaching/library/modules/"+url.PathEscape(id), http.StatusSeeOther)
}

// POST /coaching/library/modules/{id}/risk-events/delete
func (h *CoachingHandlers) RiskEventUnmap(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, false)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	if err := r.ParseForm(); err != nil {
		h.redirectFormError(w, r, "/coaching/library/modules/"+url.PathEscape(id), err)
		return
	}
	if err := h.service().UnmapRiskEvent(r.Context(), tenant, id, r.FormValue("event_source"), r.FormValue("event_type")); err != nil {
		h.redirectFormError(w, r, "/coaching/library/modules/"+url.PathEscape(id), err)
		return
	}
	http.SetCookie(w, flashCookie("flash_success", "Risk event unmapped"))
	http.Redirect(w, r, "/coaching/library/modules/"+url.PathEscape(id), http.StatusSeeOther)
}

// POST /coaching/library/modules/{id}/assets
// Multipart upload (file) and/or metadata registration (storage_key).
func (h *CoachingHandlers) AssetUpload(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, false)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	r.Body = http.MaxBytesReader(w, r.Body, maxCoachingAssetBytes+1<<20)
	if err := r.ParseMultipartForm(maxCoachingAssetBytes); err != nil && !errors.Is(err, http.ErrNotMultipart) { //nolint:gosec // G120: request body capped by http.MaxBytesReader above
		h.redirectFormError(w, r, "/coaching/library/modules/"+url.PathEscape(id), fmt.Errorf("%w: multipart form", coaching.ErrInvalidInput))
		return
	}
	in := coaching.AssetInput{
		AssetType: r.FormValue("asset_type"), StorageKey: r.FormValue("storage_key"),
		MimeType: r.FormValue("mime_type"), Checksum: r.FormValue("checksum"),
		Locale: r.FormValue("locale"),
	}
	in.DurationSeconds, _ = strconv.Atoi(r.FormValue("duration_seconds"))
	if size, err := strconv.ParseInt(r.FormValue("size_bytes"), 10, 64); err == nil {
		in.SizeBytes = size
	}
	if file, header, err := r.FormFile("file"); err == nil {
		defer func() { _ = file.Close() }()
		key, mime, size, saveErr := h.saveCoachingAsset(r, tenant, id, in.AssetType, file, header)
		if saveErr != nil {
			h.redirectFormError(w, r, "/coaching/library/modules/"+url.PathEscape(id), saveErr)
			return
		}
		in.StorageKey, in.MimeType, in.SizeBytes = key, mime, size
		if in.AssetType == "" {
			in.AssetType = assetTypeForMime(mime)
		}
	}
	if _, err := h.service().RegisterAsset(r.Context(), tenant, id, in); err != nil {
		h.redirectFormError(w, r, "/coaching/library/modules/"+url.PathEscape(id), err)
		return
	}
	http.SetCookie(w, flashCookie("flash_success", "Asset registered"))
	http.Redirect(w, r, "/coaching/library/modules/"+url.PathEscape(id), http.StatusSeeOther)
}

// POST /coaching/library/modules/{id}/assets/{assetID}/delete
func (h *CoachingHandlers) AssetDelete(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, false)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	if err := h.service().DeleteAsset(r.Context(), tenant, id, chi.URLParam(r, "assetID")); err != nil {
		h.redirectFormError(w, r, "/coaching/library/modules/"+url.PathEscape(id), err)
		return
	}
	http.SetCookie(w, flashCookie("flash_success", "Asset removed"))
	http.Redirect(w, r, "/coaching/library/modules/"+url.PathEscape(id), http.StatusSeeOther)
}

func (h *CoachingHandlers) redirectFormError(w http.ResponseWriter, r *http.Request, back string, err error) {
	http.SetCookie(w, flashCookie("flash_error", err.Error()))
	redirectLocal(w, r, back)
}

// moduleInputFromForm parses the editor form, including the ordered step rows.
func moduleInputFromForm(r *http.Request) (coaching.ModuleInput, error) {
	if err := r.ParseForm(); err != nil {
		return coaching.ModuleInput{}, fmt.Errorf("%w: %v", coaching.ErrInvalidInput, err)
	}
	steps, err := stepsFromForm(r)
	if err != nil {
		return coaching.ModuleInput{}, err
	}
	content, err := coaching.EncodeContentSteps(steps)
	if err != nil {
		return coaching.ModuleInput{}, err
	}
	duration, _ := strconv.Atoi(r.FormValue("duration_seconds"))
	pass, _ := strconv.Atoi(r.FormValue("quiz_pass_percent"))
	return coaching.ModuleInput{
		Code: r.FormValue("code"), Title: r.FormValue("title"),
		Description: r.FormValue("description"), Category: r.FormValue("category"),
		Source: r.FormValue("source"), DefaultLocale: r.FormValue("default_locale"),
		DurationSeconds: duration, ContentJSON: content, QuizPassPercent: pass,
		AcknowledgementRequired: r.FormValue("acknowledgement_required") == "1",
	}, nil
}

// stepsFromForm zips the repeated step_* inputs by row index, preserving order.
func stepsFromForm(r *http.Request) ([]coaching.ContentStep, error) {
	types := r.PostForm["step_type"]
	title := r.PostForm["step_title"]
	body := r.PostForm["step_body"]
	media := r.PostForm["step_media_url"]
	question := r.PostForm["step_question"]
	options := r.PostForm["step_options"]
	correct := r.PostForm["step_correct_index"]
	get := func(list []string, i int) string {
		if i < len(list) {
			return list[i]
		}
		return ""
	}
	var steps []coaching.ContentStep
	for i, typ := range types {
		typ = strings.ToLower(strings.TrimSpace(typ))
		if typ == "" {
			continue
		}
		step := coaching.ContentStep{
			Type: typ, Title: strings.TrimSpace(get(title, i)),
			Body: get(body, i), MediaURL: strings.TrimSpace(get(media, i)),
			Question: strings.TrimSpace(get(question, i)),
		}
		for _, opt := range strings.Split(get(options, i), ",") {
			if o := strings.TrimSpace(opt); o != "" {
				step.Options = append(step.Options, o)
			}
		}
		step.CorrectIndex, _ = strconv.Atoi(strings.TrimSpace(get(correct, i)))
		steps = append(steps, step)
	}
	if len(steps) == 0 {
		return nil, fmt.Errorf("%w: add at least one content step", coaching.ErrInvalidInput)
	}
	return steps, nil
}

// saveCoachingAsset writes bytes under uploads/coaching/<module>/ and registers
// the blob in files so the tenant-scoped /uploads ACL can serve it back.
func (h *CoachingHandlers) saveCoachingAsset(r *http.Request, tenantID, moduleID, assetType string, file multipart.File, header *multipart.FileHeader) (string, string, int64, error) {
	buf := make([]byte, 512)
	n, err := io.ReadFull(file, buf)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return "", "", 0, fmt.Errorf("%w: read upload", coaching.ErrInvalidInput)
	}
	if n == 0 {
		return "", "", 0, fmt.Errorf("%w: empty upload", coaching.ErrInvalidInput)
	}
	detected := http.DetectContentType(buf[:n])
	ext, err := coachingAssetExt(assetType, detected, header.Filename)
	if err != nil {
		return "", "", 0, err
	}
	root := "uploads"
	if h.Config != nil && h.Config.UploadDir != "" {
		root = h.Config.UploadDir
	}
	segment := safeUploadSegment(moduleID)
	uploadRoot, err := openUploadRoot(root)
	if err != nil {
		return "", "", 0, err
	}
	defer func() { _ = uploadRoot.Close() }()
	dir := filepath.Join("coaching", segment)
	if err := uploadRoot.MkdirAll(dir, 0o750); err != nil {
		return "", "", 0, err
	}
	name := uuid.NewString() + ext
	target := filepath.Join(dir, name)
	dest, err := uploadRoot.Create(target)
	if err != nil {
		return "", "", 0, err
	}
	if _, err := io.Copy(dest, io.MultiReader(bytes.NewReader(buf[:n]), file)); err != nil {
		_ = dest.Close()
		_ = uploadRoot.Remove(target)
		return "", "", 0, err
	}
	if err := dest.Close(); err != nil {
		_ = uploadRoot.Remove(target)
		return "", "", 0, err
	}
	rel := filepath.ToSlash(filepath.Join("coaching", segment, name))
	if err := h.service().RegisterUploadedFile(r.Context(), tenantID, moduleID, name, header.Filename, rel, detected, header.Size); err != nil {
		_ = uploadRoot.Remove(target)
		return "", "", 0, err
	}
	return rel, detected, header.Size, nil
}

// coachingAssetExt validates the declared asset type against the sniffed
// content and picks a safe extension.
func coachingAssetExt(assetType, detected, filename string) (string, error) {
	ext := strings.ToLower(filepath.Ext(filename))
	allowed := func(exts ...string) bool {
		for _, e := range exts {
			if ext == e {
				return true
			}
		}
		return false
	}
	switch assetType {
	case coaching.AssetVideo:
		if !allowed(".mp4", ".webm", ".mov", ".m4v") {
			return "", fmt.Errorf("%w: video must be mp4/webm/mov", coaching.ErrInvalidInput)
		}
	case coaching.AssetPolicyDocument:
		if ext != ".pdf" || detected != "application/pdf" {
			return "", fmt.Errorf("%w: policy document must be a PDF", coaching.ErrInvalidInput)
		}
	case coaching.AssetImage:
		switch detected {
		case "image/jpeg", "image/png", "image/webp", "image/gif":
		default:
			return "", fmt.Errorf("%w: image must be jpeg/png/webp/gif", coaching.ErrInvalidInput)
		}
		if ext == "" {
			ext = ".img"
		}
	case coaching.AssetSubtitle:
		if !allowed(".vtt", ".srt") {
			return "", fmt.Errorf("%w: subtitle must be vtt/srt", coaching.ErrInvalidInput)
		}
	case "":
		switch {
		case strings.HasPrefix(detected, "image/"):
			return coachingAssetExt(coaching.AssetImage, detected, filename)
		case detected == "application/pdf":
			return ".pdf", nil
		case strings.HasPrefix(detected, "video/"):
			if ext == "" {
				ext = ".mp4"
			}
			return ext, nil
		case allowed(".vtt", ".srt"):
			return ext, nil
		default:
			return "", fmt.Errorf("%w: unsupported file type %q", coaching.ErrInvalidInput, detected)
		}
	default:
		return "", fmt.Errorf("%w: unknown asset type %q", coaching.ErrInvalidInput, assetType)
	}
	return ext, nil
}

func assetTypeForMime(mime string) string {
	switch {
	case strings.HasPrefix(mime, "video/"):
		return coaching.AssetVideo
	case strings.HasPrefix(mime, "image/"):
		return coaching.AssetImage
	case mime == "application/pdf":
		return coaching.AssetPolicyDocument
	default:
		return coaching.AssetSubtitle
	}
}

// ---- JSON API ----

type coachingModuleRequest struct {
	Code                    string                 `json:"code"`
	Title                   string                 `json:"title"`
	Description             string                 `json:"description"`
	Category                string                 `json:"category"`
	Source                  string                 `json:"source"`
	DefaultLocale           string                 `json:"default_locale"`
	DurationSeconds         int                    `json:"duration_seconds"`
	ContentJSON             string                 `json:"content_json"`
	Steps                   []coaching.ContentStep `json:"steps"`
	QuizPassPercent         int                    `json:"quiz_pass_percent"`
	AcknowledgementRequired bool                   `json:"acknowledgement_required"`
}

func (req coachingModuleRequest) input() (coaching.ModuleInput, error) {
	content := req.ContentJSON
	if len(req.Steps) > 0 {
		encoded, err := coaching.EncodeContentSteps(req.Steps)
		if err != nil {
			return coaching.ModuleInput{}, err
		}
		content = encoded
	}
	return coaching.ModuleInput{
		Code: req.Code, Title: req.Title, Description: req.Description,
		Category: req.Category, Source: req.Source, DefaultLocale: req.DefaultLocale,
		DurationSeconds: req.DurationSeconds, ContentJSON: content,
		QuizPassPercent: req.QuizPassPercent, AcknowledgementRequired: req.AcknowledgementRequired,
	}, nil
}

// GET /api/v1/coaching/library/modules
func (h *CoachingHandlers) APIListLibraryModules(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, true)
	if !ok {
		return
	}
	q := r.URL.Query()
	rows, err := h.service().LibraryModules(r.Context(), tenant, coaching.ModuleFilter{
		Status: q.Get("status"), Category: q.Get("category"), Source: q.Get("source"),
		Search: q.Get("q"),
	})
	if err != nil {
		coachingAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"modules": rows, "count": len(rows)})
}

// GET /api/v1/coaching/library/modules/{id}
func (h *CoachingHandlers) APIGetModule(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, true)
	if !ok {
		return
	}
	detail, err := h.service().ModuleDetail(r.Context(), tenant, chi.URLParam(r, "id"))
	if err != nil {
		coachingAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

// POST /api/v1/coaching/library/modules
func (h *CoachingHandlers) APICreateModule(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, true)
	if !ok {
		return
	}
	session, ok := h.getUserFromContext(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	var req coachingModuleRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	in, err := req.input()
	if err != nil {
		coachingAPIError(w, err)
		return
	}
	m, err := h.service().CreateModule(r.Context(), tenant, session.UserID, in)
	if err != nil {
		coachingAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, m)
}

// PUT /api/v1/coaching/library/modules/{id}
func (h *CoachingHandlers) APIUpdateModule(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, true)
	if !ok {
		return
	}
	var req coachingModuleRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	in, err := req.input()
	if err != nil {
		coachingAPIError(w, err)
		return
	}
	m, err := h.service().UpdateModule(r.Context(), tenant, chi.URLParam(r, "id"), in)
	if err != nil {
		coachingAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

type coachingStatusRequest struct {
	Status string `json:"status"`
}

// POST /api/v1/coaching/library/modules/{id}/status
func (h *CoachingHandlers) APIUpdateModuleStatus(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, true)
	if !ok {
		return
	}
	var req coachingStatusRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	m, err := h.service().SetModuleStatus(r.Context(), tenant, chi.URLParam(r, "id"), req.Status)
	if err != nil {
		coachingAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

type coachingLocalizationRequest struct {
	Locale      string                 `json:"locale"`
	Title       string                 `json:"title"`
	Description string                 `json:"description"`
	ContentJSON string                 `json:"content_json"`
	Steps       []coaching.ContentStep `json:"steps"`
}

// POST /api/v1/coaching/library/modules/{id}/localizations
func (h *CoachingHandlers) APIUpsertLocalization(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, true)
	if !ok {
		return
	}
	var req coachingLocalizationRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	content := req.ContentJSON
	if len(req.Steps) > 0 {
		encoded, err := coaching.EncodeContentSteps(req.Steps)
		if err != nil {
			coachingAPIError(w, err)
			return
		}
		content = encoded
	}
	loc, err := h.service().UpsertLocalization(r.Context(), tenant, chi.URLParam(r, "id"), coaching.LocalizationInput{
		Locale: req.Locale, Title: req.Title, Description: req.Description, ContentJSON: content,
	})
	if err != nil {
		coachingAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, loc)
}

type coachingRiskEventRequest struct {
	EventSource string `json:"event_source"`
	EventType   string `json:"event_type"`
}

// POST /api/v1/coaching/library/modules/{id}/risk-events
func (h *CoachingHandlers) APIMapRiskEvent(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, true)
	if !ok {
		return
	}
	var req coachingRiskEventRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	inserted, err := h.service().MapRiskEvent(r.Context(), tenant, chi.URLParam(r, "id"), req.EventSource, req.EventType)
	if err != nil {
		coachingAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"mapped": inserted, "event_source": req.EventSource, "event_type": req.EventType})
}

// POST /api/v1/coaching/library/modules/{id}/risk-events/delete
func (h *CoachingHandlers) APIUnmapRiskEvent(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, true)
	if !ok {
		return
	}
	var req coachingRiskEventRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	if err := h.service().UnmapRiskEvent(r.Context(), tenant, chi.URLParam(r, "id"), req.EventSource, req.EventType); err != nil {
		coachingAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "unmapped"})
}

// POST /api/v1/coaching/library/modules/{id}/assets
func (h *CoachingHandlers) APIRegisterAsset(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, true)
	if !ok {
		return
	}
	var in coaching.AssetInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	a, err := h.service().RegisterAsset(r.Context(), tenant, chi.URLParam(r, "id"), in)
	if err != nil {
		coachingAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, a)
}

// POST /api/v1/coaching/library/seed
func (h *CoachingHandlers) APISeedLibrary(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, true)
	if !ok {
		return
	}
	created, err := h.service().SeedLibrary(r.Context(), tenant)
	if err != nil {
		coachingAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"created": created})
}

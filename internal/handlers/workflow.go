package handlers

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"transport-app/internal/auth"
	"transport-app/internal/middleware"
	"transport-app/internal/shared"
	workflowapp "transport-app/internal/workflow/application"
)

// WorkflowHandlers serves branch approval workflows: admin definition
// editor, approval inbox and instance decisions.
type WorkflowHandlers struct {
	*App
	svc *workflowapp.Service
}

// NewWorkflowHandlers constructs the workflow handler group.
func NewWorkflowHandlers(app *App, svc *workflowapp.Service) *WorkflowHandlers {
	return &WorkflowHandlers{App: app, svc: svc}
}

// Routes registers the HTML workflow console under /workflows.
func (h *WorkflowHandlers) Routes(r chi.Router) {
	r.With(middleware.ResourcePermission(h.AuthSrv, "documents", "read")).Get("/inbox", h.Inbox)
	r.With(middleware.ResourcePermission(h.AuthSrv, "documents", "read")).Get("/inbox/{id}", h.InstanceDetail)
	r.With(middleware.ResourcePermission(h.AuthSrv, "documents", "upload")).Post("/inbox/{id}/approve", h.Approve)
	r.With(middleware.ResourcePermission(h.AuthSrv, "documents", "upload")).Post("/inbox/{id}/reject", h.Reject)
	r.With(middleware.ResourcePermission(h.AuthSrv, "documents", "upload")).Post("/inbox/{id}/return", h.Return)

	r.With(middleware.ResourcePermission(h.AuthSrv, "settings", "read")).Get("/definitions", h.Definitions)
	r.With(middleware.ResourcePermission(h.AuthSrv, "settings", "read")).Get("/definitions/{id}", h.DefinitionEditor)
	r.With(middleware.ResourcePermission(h.AuthSrv, "settings", "update")).Post("/definitions", h.SaveDefinition)
	r.With(middleware.ResourcePermission(h.AuthSrv, "settings", "update")).Post("/definitions/{id}/activate", h.ActivateDefinition)
}

// RegisterAPIRoutes mounts the JSON API under /api/v1/workflows. The caller
// group already enforces RequireAPIAuth.
func (h *WorkflowHandlers) RegisterAPIRoutes(r chi.Router) {
	r.Route("/api/v1/workflows", func(r chi.Router) {
		r.With(middleware.RequirePermission(h.AuthSrv, "settings", "read")).Get("/definitions", h.APIDefinitions)
		r.With(middleware.RequirePermission(h.AuthSrv, "settings", "update")).Post("/definitions", h.APISaveDefinition)
		r.With(middleware.RequirePermission(h.AuthSrv, "settings", "update")).Post("/definitions/{id}/activate", h.APIActivateDefinition)
		r.With(middleware.RequirePermission(h.AuthSrv, "documents", "read")).Get("/inbox", h.APIInbox)
		r.With(middleware.RequirePermission(h.AuthSrv, "documents", "read")).Get("/instances/{id}", h.APIInstance)
		r.With(middleware.RequirePermission(h.AuthSrv, "documents", "upload")).Post("/instances/{id}/approve", h.APIApprove)
		r.With(middleware.RequirePermission(h.AuthSrv, "documents", "upload")).Post("/instances/{id}/reject", h.APIReject)
		r.With(middleware.RequirePermission(h.AuthSrv, "documents", "upload")).Post("/instances/{id}/return", h.APIReturn)
	})
}

func workflowTenant(r *http.Request) string {
	return string(shared.TenantIDFromContext(r.Context()))
}

func sessionUserID(user *auth.SessionData) string {
	if user == nil {
		return ""
	}
	return user.UserID
}

func apiUserID(r *http.Request) string {
	if sess, ok := r.Context().Value(auth.ContextUser).(*auth.SessionData); ok && sess != nil {
		return sess.UserID
	}
	return ""
}

// Inbox renders the approval queue.
func (h *WorkflowHandlers) Inbox(w http.ResponseWriter, r *http.Request) {
	user, _ := h.getUserFromContext(r)
	scope := r.URL.Query().Get("scope")
	if scope == "" {
		scope = "all"
	}
	items, err := h.svc.ListInbox(r.Context(), workflowTenant(r), sessionUserID(user), scope, 200)
	if err != nil {
		h.renderError(w, http.StatusInternalServerError, "Inbox unavailable", err.Error(), user)
		return
	}
	h.renderPage(w, r, "workflow_inbox.html", PageData{
		Title: "Approval Inbox",
		User:  user,
		Extra: map[string]interface{}{"Items": items, "Scope": scope},
	})
}

// InstanceDetail renders one approval with its step timeline.
func (h *WorkflowHandlers) InstanceDetail(w http.ResponseWriter, r *http.Request) {
	user, _ := h.getUserFromContext(r)
	detail, err := h.svc.GetInstance(r.Context(), workflowTenant(r), chi.URLParam(r, "id"), sessionUserID(user))
	if errors.Is(err, workflowapp.ErrNotFound) {
		h.renderError(w, http.StatusNotFound, "Approval not found", "This approval does not exist in your organisation.", user)
		return
	}
	if err != nil {
		h.renderError(w, http.StatusInternalServerError, "Approval unavailable", err.Error(), user)
		return
	}
	h.renderPage(w, r, "workflow_instance.html", PageData{
		Title: "Approval Detail",
		User:  user,
		Extra: map[string]interface{}{"Detail": detail},
	})
}

// Approve records an approval vote.
func (h *WorkflowHandlers) Approve(w http.ResponseWriter, r *http.Request) {
	h.decideForm(w, r, workflowapp.DecisionApprove)
}

// Reject records a rejection and closes the instance.
func (h *WorkflowHandlers) Reject(w http.ResponseWriter, r *http.Request) {
	h.decideForm(w, r, workflowapp.DecisionReject)
}

// Return sends the document back to its submitter.
func (h *WorkflowHandlers) Return(w http.ResponseWriter, r *http.Request) {
	h.decideForm(w, r, workflowapp.DecisionReturn)
}

func (h *WorkflowHandlers) decideForm(w http.ResponseWriter, r *http.Request, kind workflowapp.DecisionKind) {
	user, _ := h.getUserFromContext(r)
	id := chi.URLParam(r, "id")
	_, err := h.svc.Decide(r.Context(), workflowapp.DecideCommand{
		TenantID:   workflowTenant(r),
		InstanceID: id,
		UserID:     sessionUserID(user),
		Decision:   kind,
		Comments:   r.FormValue("comments"),
	})
	if err != nil {
		flash(w, "flash_error", err.Error())
	} else {
		flash(w, "flash_success", strings.ToLower(string(kind))+" recorded")
	}
	http.Redirect(w, r, "/workflows/inbox/"+url.PathEscape(id), http.StatusSeeOther)
}

func flash(w http.ResponseWriter, name, value string) {
	http.SetCookie(w, &http.Cookie{
		Name: name, Value: url.QueryEscape(value), Path: "/", HttpOnly: true,
		Secure: true, SameSite: http.SameSiteLaxMode, MaxAge: 60,
	})
}

// Definitions lists every workflow version.
func (h *WorkflowHandlers) Definitions(w http.ResponseWriter, r *http.Request) {
	user, _ := h.getUserFromContext(r)
	defs, err := h.svc.ListDefinitions(r.Context(), workflowTenant(r), "")
	if err != nil {
		h.renderError(w, http.StatusInternalServerError, "Definitions unavailable", err.Error(), user)
		return
	}
	h.renderPage(w, r, "workflow_definitions.html", PageData{
		Title: "Approval Workflows",
		User:  user,
		Extra: map[string]interface{}{"Definitions": defs, "DocumentTypes": workflowapp.DocumentTypes},
	})
}

// DefinitionEditor opens one version (or an empty editor when id is "new").
func (h *WorkflowHandlers) DefinitionEditor(w http.ResponseWriter, r *http.Request) {
	user, _ := h.getUserFromContext(r)
	id := chi.URLParam(r, "id")
	var def *workflowapp.Definition
	selectedType := string(workflowapp.DocumentTypeBooking)
	if id != "" && id != "new" {
		var err error
		def, err = h.svc.GetDefinition(r.Context(), workflowTenant(r), id)
		if errors.Is(err, workflowapp.ErrNotFound) {
			h.renderError(w, http.StatusNotFound, "Workflow not found", "This workflow does not exist in your organisation.", user)
			return
		}
		if err != nil {
			h.renderError(w, http.StatusInternalServerError, "Workflow unavailable", err.Error(), user)
			return
		}
		selectedType = string(def.DocumentType)
	}
	h.renderPage(w, r, "workflow_definition_editor.html", PageData{
		Title: "Workflow Editor",
		User:  user,
		Extra: map[string]interface{}{"Definition": def, "DocumentTypes": workflowapp.DocumentTypes, "SelectedType": selectedType},
	})
}

// SaveDefinition creates the next version from the editor form.
func (h *WorkflowHandlers) SaveDefinition(w http.ResponseWriter, r *http.Request) {
	user, _ := h.getUserFromContext(r)
	cmd := workflowapp.SaveDefinitionCommand{
		TenantID:     workflowTenant(r),
		DefinitionID: r.FormValue("definition_id"),
		Name:         r.FormValue("name"),
		DocumentType: workflowapp.DocumentType(r.FormValue("document_type")),
		Description:  r.FormValue("description"),
		CreatedBy:    sessionUserID(user),
		Activate:     r.FormValue("activate") == "1" || r.FormValue("activate") == "on",
	}
	if f := strings.TrimSpace(r.FormValue("facility_id")); f != "" {
		cmd.FacilityID = &f
	}
	names := r.Form["step_name"]
	roles := r.Form["step_role"]
	users := r.Form["step_user"]
	required := r.Form["step_required"]
	makers := r.Form["step_maker"]
	slas := r.Form["step_sla"]
	for i := range names {
		in := workflowapp.StepInput{
			Name:              formAt(names, i),
			ApproverRole:      formAt(roles, i),
			ApproverUserID:    formAt(users, i),
			RequiredApprovals: atoiDefault(formAt(required, i), 1),
			IsMakerStep:       formAt(makers, i) == "1",
		}
		if v := atoiDefault(formAt(slas, i), 0); v > 0 {
			in.SLAHours = &v
		}
		if in.Name == "" && in.ApproverRole == "" && in.ApproverUserID == "" {
			continue
		}
		cmd.Steps = append(cmd.Steps, in)
	}
	def, err := h.svc.SaveDefinition(r.Context(), cmd)
	if err != nil {
		flash(w, "flash_error", err.Error())
		http.Redirect(w, r, "/workflows/definitions", http.StatusSeeOther)
		return
	}
	flash(w, "flash_success", "workflow version saved")
	http.Redirect(w, r, "/workflows/definitions/"+def.ID, http.StatusSeeOther)
}

// ActivateDefinition makes one version active for its branch scope.
func (h *WorkflowHandlers) ActivateDefinition(w http.ResponseWriter, r *http.Request) {
	if _, err := h.svc.ActivateDefinition(r.Context(), workflowTenant(r), chi.URLParam(r, "id")); err != nil {
		flash(w, "flash_error", err.Error())
	} else {
		flash(w, "flash_success", "workflow activated")
	}
	http.Redirect(w, r, "/workflows/definitions", http.StatusSeeOther)
}

// APIDefinitions handles GET /api/v1/workflows/definitions.
func (h *WorkflowHandlers) APIDefinitions(w http.ResponseWriter, r *http.Request) {
	defs, err := h.svc.ListDefinitions(r.Context(), workflowTenant(r), r.URL.Query().Get("document_type"))
	if err != nil {
		writeWorkflowError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"definitions": defs})
}

// APISaveDefinition handles POST /api/v1/workflows/definitions.
func (h *WorkflowHandlers) APISaveDefinition(w http.ResponseWriter, r *http.Request) {
	var cmd workflowapp.SaveDefinitionCommand
	if err := json.NewDecoder(r.Body).Decode(&cmd); err != nil {
		http.Error(w, `{"error":"invalid_json"}`, http.StatusBadRequest)
		return
	}
	cmd.TenantID = workflowTenant(r)
	cmd.CreatedBy = apiUserID(r)
	def, err := h.svc.SaveDefinition(r.Context(), cmd)
	if err != nil {
		writeWorkflowError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, def)
}

// APIActivateDefinition handles POST /api/v1/workflows/definitions/{id}/activate.
func (h *WorkflowHandlers) APIActivateDefinition(w http.ResponseWriter, r *http.Request) {
	def, err := h.svc.ActivateDefinition(r.Context(), workflowTenant(r), chi.URLParam(r, "id"))
	if err != nil {
		writeWorkflowError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, def)
}

// APIInbox handles GET /api/v1/workflows/inbox.
func (h *WorkflowHandlers) APIInbox(w http.ResponseWriter, r *http.Request) {
	items, err := h.svc.ListInbox(r.Context(), workflowTenant(r), apiUserID(r), r.URL.Query().Get("scope"), 200)
	if err != nil {
		writeWorkflowError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"items": items})
}

// APIInstance handles GET /api/v1/workflows/instances/{id}.
func (h *WorkflowHandlers) APIInstance(w http.ResponseWriter, r *http.Request) {
	detail, err := h.svc.GetInstance(r.Context(), workflowTenant(r), chi.URLParam(r, "id"), apiUserID(r))
	if err != nil {
		writeWorkflowError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

// APIApprove records an approval vote over JSON.
func (h *WorkflowHandlers) APIApprove(w http.ResponseWriter, r *http.Request) {
	h.apiDecide(w, r, workflowapp.DecisionApprove)
}

// APIReject records a rejection over JSON.
func (h *WorkflowHandlers) APIReject(w http.ResponseWriter, r *http.Request) {
	h.apiDecide(w, r, workflowapp.DecisionReject)
}

// APIReturn sends a document back to its submitter over JSON.
func (h *WorkflowHandlers) APIReturn(w http.ResponseWriter, r *http.Request) {
	h.apiDecide(w, r, workflowapp.DecisionReturn)
}

func (h *WorkflowHandlers) apiDecide(w http.ResponseWriter, r *http.Request, kind workflowapp.DecisionKind) {
	var body struct {
		Comments string `json:"comments"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	detail, err := h.svc.Decide(r.Context(), workflowapp.DecideCommand{
		TenantID:   workflowTenant(r),
		InstanceID: chi.URLParam(r, "id"),
		UserID:     apiUserID(r),
		Decision:   kind,
		Comments:   body.Comments,
	})
	if err != nil {
		writeWorkflowError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

func writeWorkflowError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, workflowapp.ErrNotFound):
		status = http.StatusNotFound
	case errors.Is(err, workflowapp.ErrLiveInstance),
		errors.Is(err, workflowapp.ErrAlreadyDecide),
		errors.Is(err, workflowapp.ErrStepChanged):
		status = http.StatusConflict
	case errors.Is(err, workflowapp.ErrMakerChecker),
		errors.Is(err, workflowapp.ErrNotApprover):
		status = http.StatusForbidden
	case errors.Is(err, workflowapp.ErrInvalid),
		errors.Is(err, workflowapp.ErrNoDefinition):
		status = http.StatusBadRequest
	}
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

func formAt(values []string, i int) string {
	if i < len(values) {
		return strings.TrimSpace(values[i])
	}
	return ""
}

func atoiDefault(raw string, def int) int {
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return def
	}
	return n
}

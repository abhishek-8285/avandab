package handlers

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"

	"transport-app/internal/auth"
	"transport-app/internal/shared"
	workflowapp "transport-app/internal/workflow/application"
)

type workflowAuth struct{ allow bool }

func (a workflowAuth) Can(userID, resource, action string) bool { return a.allow }
func (a workflowAuth) Reload() error                            { return nil }
func (a workflowAuth) AddRoleForUser(userID, role string) error { return nil }
func (a workflowAuth) DeleteRolesForUser(userID string) error   { return nil }

func newWorkflowHandlerDB(t *testing.T) *sql.DB {
	t.Helper()
	name := fmt.Sprintf("test_workflow_handlers_%d", time.Now().UnixNano())
	db, err := sql.Open("sqlite", "file:"+name+"?mode=memory&cache=shared&_pragma=journal_mode(WAL)&_foreign_keys=1")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	_ = goose.SetDialect("sqlite")
	require.NoError(t, goose.Up(db, "../../db/migrations"))

	_, err = db.Exec(`INSERT OR IGNORE INTO tenants (id, name, slug) VALUES
		('t1', 'Tenant One', 't1'), ('t2', 'Tenant Two', 't2')`)
	require.NoError(t, err)
	for _, u := range []string{"u-maker", "u-checker"} {
		_, err = db.Exec(`INSERT INTO users (id, email, password_hash, name, role_id, status)
			VALUES (?, ?, 'hash', ?, 1, 'active')`, u, u+"@test.local", u)
		require.NoError(t, err)
		_, err = db.Exec(`INSERT OR IGNORE INTO user_roles (user_id, role_id)
			SELECT ?, id FROM roles WHERE name = 'admin'`, u)
		require.NoError(t, err)
	}
	return db
}

func newWorkflowTestApp(t *testing.T, db *sql.DB, allow bool) (*App, *workflowapp.Service, *WorkflowHandlers) {
	t.Helper()
	authSrv := workflowAuth{allow: allow}
	tmpl, err := parseTemplates(authSrv)
	require.NoError(t, err)
	app := &App{DB: db, Templates: tmpl, AuthSrv: authSrv}
	svc := workflowapp.NewService(db)
	return app, svc, NewWorkflowHandlers(app, svc)
}

func workflowRouter(h *WorkflowHandlers) chi.Router {
	r := chi.NewRouter()
	r.Route("/workflows", h.Routes)
	h.RegisterAPIRoutes(r)
	return r
}

func workflowRequest(method, target, tenant, user string) *http.Request {
	req := httptest.NewRequest(method, target, nil)
	ctx := context.WithValue(req.Context(), auth.ContextUser, &auth.SessionData{UserID: user, Role: "admin"})
	ctx = shared.ContextWithTenantID(ctx, shared.TenantID(tenant))
	return req.WithContext(ctx)
}

func seedWorkflowInstance(t *testing.T, svc *workflowapp.Service, tenant, docID string) (string, string) {
	t.Helper()
	def, err := svc.SaveDefinition(context.Background(), workflowapp.SaveDefinitionCommand{
		TenantID: tenant, Name: "Booking approval", DocumentType: workflowapp.DocumentTypeBooking,
		Steps:    []workflowapp.StepInput{{Name: "manager review", ApproverRole: "admin", RequiredApprovals: 1}},
		Activate: true,
	})
	require.NoError(t, err)
	inst, err := svc.SubmitDocument(context.Background(), workflowapp.SubmitDocumentCommand{
		TenantID: tenant, DocumentType: workflowapp.DocumentTypeBooking, DocumentID: docID, MakerUserID: "u-maker",
	})
	require.NoError(t, err)
	return def.ID, inst.ID
}

func TestWorkflowRoutes_RBAC(t *testing.T) {
	db := newWorkflowHandlerDB(t)

	_, _, denied := newWorkflowTestApp(t, db, false)
	r := workflowRouter(denied)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, workflowRequest(http.MethodGet, "/workflows/inbox", "t1", "u-checker"))
	assert.Equal(t, http.StatusForbidden, w.Code)

	w = httptest.NewRecorder()
	r.ServeHTTP(w, workflowRequest(http.MethodGet, "/workflows/definitions", "t1", "u-checker"))
	assert.Equal(t, http.StatusForbidden, w.Code)

	w = httptest.NewRecorder()
	r.ServeHTTP(w, workflowRequest(http.MethodGet, "/api/v1/workflows/inbox", "t1", "u-checker"))
	assert.Equal(t, http.StatusForbidden, w.Code)

	_, _, allowed := newWorkflowTestApp(t, db, true)
	w = httptest.NewRecorder()
	workflowRouter(allowed).ServeHTTP(w, workflowRequest(http.MethodGet, "/workflows/inbox", "t1", "u-checker"))
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "Approval Inbox")
}

func TestWorkflowAPI_CrossTenantIsNotFound(t *testing.T) {
	db := newWorkflowHandlerDB(t)
	_, svc, h := newWorkflowTestApp(t, db, true)
	_, instID := seedWorkflowInstance(t, svc, "t1", "bk-1")
	r := workflowRouter(h)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, workflowRequest(http.MethodGet, "/api/v1/workflows/instances/"+instID, "t2", "u-checker"))
	assert.Equal(t, http.StatusNotFound, w.Code)

	w = httptest.NewRecorder()
	r.ServeHTTP(w, workflowRequest(http.MethodGet, "/workflows/inbox/"+instID, "t2", "u-checker"))
	assert.Equal(t, http.StatusNotFound, w.Code)

	w = httptest.NewRecorder()
	r.ServeHTTP(w, workflowRequest(http.MethodPost, "/api/v1/workflows/instances/"+instID+"/approve", "t2", "u-checker"))
	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestWorkflowAPI_ApproveDecision(t *testing.T) {
	db := newWorkflowHandlerDB(t)
	_, svc, h := newWorkflowTestApp(t, db, true)
	_, instID := seedWorkflowInstance(t, svc, "t1", "bk-2")
	r := workflowRouter(h)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, workflowRequest(http.MethodPost, "/api/v1/workflows/instances/"+instID+"/approve", "t1", "u-checker"))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	detail, err := svc.GetInstance(context.Background(), "t1", instID, "u-checker")
	require.NoError(t, err)
	assert.Equal(t, workflowapp.StatusApproved, detail.Instance.Status)
}

func TestWorkflowPages_RenderInboxDefinitionsAndTimeline(t *testing.T) {
	db := newWorkflowHandlerDB(t)
	_, svc, h := newWorkflowTestApp(t, db, true)
	defID, instID := seedWorkflowInstance(t, svc, "t1", "bk-3")
	r := workflowRouter(h)

	cases := []struct {
		path string
		want string
	}{
		{"/workflows/inbox", "Approval Inbox"},
		{"/workflows/inbox/" + instID, "Step timeline"},
		{"/workflows/definitions", "Booking approval"},
		{"/workflows/definitions/" + defID, "Approval steps"},
	}
	for _, tc := range cases {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, workflowRequest(http.MethodGet, tc.path, "t1", "u-checker"))
		require.Equal(t, http.StatusOK, w.Code, tc.path+": "+w.Body.String())
		assert.Contains(t, w.Body.String(), tc.want, tc.path)
	}
}

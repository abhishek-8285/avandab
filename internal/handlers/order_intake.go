package handlers

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	bookingapp "transport-app/internal/booking/application"
	"transport-app/internal/middleware"
	"transport-app/internal/orderintake"
	"transport-app/internal/shared"
	"transport-app/internal/shared/id"
)

// OrderIntakeHandlers serves the multi-source order intake inbox and its JSON
// API. Ingested rows are staged per tenant; conversion goes through the
// booking service adapter, never a raw booking insert.
type OrderIntakeHandlers struct {
	*App
	svc          *orderintake.Service
	webhookToken string
}

// NewOrderIntakeHandlers wires the staging store and the booking adapter.
// webhookToken authenticates the public email-ingest webhook (mail providers
// cannot hold a session); empty means the webhook stays closed.
func NewOrderIntakeHandlers(app *App, createUC *bookingapp.CreateBookingUseCase, webhookToken string) *OrderIntakeHandlers {
	var creator orderintake.BookingCreator
	if createUC != nil {
		creator = bookingIntakeCreator{uc: createUC}
	}
	idGen := id.NewUUIDGenerator()
	svc := orderintake.NewService(
		orderintake.NewRepository(app.DB),
		creator,
		idGen.GenerateUUID,
		func() time.Time { return time.Now().UTC() },
	)
	return &OrderIntakeHandlers{App: app, svc: svc, webhookToken: webhookToken}
}

// bookingIntakeCreator is the only seam from intake to the booking module.
type bookingIntakeCreator struct {
	uc *bookingapp.CreateBookingUseCase
}

func (c bookingIntakeCreator) CreateBooking(ctx context.Context, req orderintake.BookingRequest) (string, error) {
	bookingID, err := c.uc.Execute(ctx, bookingapp.CreateBookingCommand{
		TenantID:       shared.TenantID(req.TenantID),
		CustomerID:     req.CustomerID,
		RouteID:        req.RouteID,
		PickupDate:     req.PickupDate,
		VehicleType:    req.VehicleType,
		Passengers:     req.Passengers,
		CargoWeight:    req.CargoWeight,
		Price:          req.Price,
		Notes:          req.Notes,
		IdempotencyKey: req.IdempotencyKey,
	})
	return string(bookingID), err
}

// Routes mounts the session-cookie inbox plus form/JSON twins under
// /order-intake.
func (h *OrderIntakeHandlers) Routes(r chi.Router) {
	r.Get("/", h.Index)
	r.Post("/ingest", h.IngestAPI)
	r.Post("/upload", h.UploadCSV)
	r.Post("/{id}/convert", h.Convert)
	r.Post("/{id}/reject", h.Reject)
}

// RegisterAPIRoutes mounts the Bearer-token JSON API under /api/v1/order-intake.
func (h *OrderIntakeHandlers) RegisterAPIRoutes(r chi.Router) {
	r.Route("/api/v1/order-intake", func(r chi.Router) {
		r.With(middleware.RequirePermission(h.AuthSrv, "order_intake", "read")).Get("/", h.ListJSON)
		r.With(middleware.RequirePermission(h.AuthSrv, "order_intake", "create")).Post("/", h.IngestAPI)
		r.With(middleware.RequirePermission(h.AuthSrv, "order_intake", "create")).Post("/csv", h.UploadCSV)
		r.With(middleware.RequirePermission(h.AuthSrv, "order_intake", "read")).Get("/{id}", h.GetJSON)
		r.With(middleware.RequirePermission(h.AuthSrv, "order_intake", "convert")).Post("/{id}/convert", h.Convert)
		r.With(middleware.RequirePermission(h.AuthSrv, "order_intake", "reject")).Post("/{id}/reject", h.Reject)
	})
}

// ── RBAC / tenant ─────────────────────────────────────────────────────────

func (h *OrderIntakeHandlers) can(r *http.Request, action string) bool {
	session, ok := h.getUserFromContext(r)
	if !ok || session == nil {
		return false
	}
	if h.AuthSrv == nil {
		return true
	}
	return h.AuthSrv.Can(session.UserID, "order_intake", action)
}

func (h *OrderIntakeHandlers) require(w http.ResponseWriter, r *http.Request, action string) bool {
	if h.can(r, action) {
		return true
	}
	h.deny(w, r, http.StatusForbidden, "insufficient permission: order_intake:"+action)
	return false
}

func (h *OrderIntakeHandlers) tenant(w http.ResponseWriter, r *http.Request) (string, bool) {
	tid, err := shared.RequireTenantID(r.Context())
	if err != nil {
		h.deny(w, r, http.StatusUnauthorized, "tenant not resolved")
		return "", false
	}
	return string(tid), true
}

// ── JSON / HTML plumbing ─────────────────────────────────────────────────

func intakeWantsJSON(r *http.Request) bool {
	return strings.Contains(r.URL.Path, "/api/") ||
		strings.HasSuffix(r.URL.Path, ".json") ||
		strings.Contains(r.Header.Get("Accept"), "application/json") ||
		strings.HasPrefix(r.Header.Get("Content-Type"), "application/json")
}

func (h *OrderIntakeHandlers) deny(w http.ResponseWriter, r *http.Request, status int, msg string) {
	if intakeWantsJSON(r) {
		writeJSONError(w, status, msg)
		return
	}
	if status == http.StatusUnauthorized {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	http.Error(w, msg, status)
}

func (h *OrderIntakeHandlers) fail(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, orderintake.ErrNotFound):
		h.deny(w, r, http.StatusNotFound, "intake order not found")
	case errors.Is(err, orderintake.ErrInvalid):
		h.deny(w, r, http.StatusBadRequest, err.Error())
	case errors.Is(err, orderintake.ErrUnresolved):
		h.deny(w, r, http.StatusUnprocessableEntity, err.Error())
	case errors.Is(err, orderintake.ErrState):
		h.deny(w, r, http.StatusConflict, err.Error())
	default:
		h.deny(w, r, http.StatusInternalServerError, "order intake failed")
	}
}

func intakeUser(r *http.Request, app *App) string {
	if s, ok := app.getUserFromContext(r); ok && s != nil {
		return s.UserID
	}
	return ""
}

// ── Pages ────────────────────────────────────────────────────────────────

// Index renders the intake inbox: staged rows, validation errors and the
// convert/reject actions.
func (h *OrderIntakeHandlers) Index(w http.ResponseWriter, r *http.Request) {
	if !h.require(w, r, "read") {
		return
	}
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	status := r.URL.Query().Get("status")
	orders, err := h.svc.List(r.Context(), tenant, status, 100, 0)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	counts, err := h.svc.Counts(r.Context(), tenant)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	session, _ := h.getUserFromContext(r)
	h.renderPage(w, r, "order_intake.html", PageData{
		Title: "Order Intake",
		User:  session,
		Extra: map[string]interface{}{
			"Orders":   orders,
			"Counts":   counts,
			"Statuses": orderintake.Statuses,
			"Status":   status,
			"Channels": orderintake.Channels,
		},
	})
}

// ── Ingest ───────────────────────────────────────────────────────────────

func decodeMapping(v any) (orderintake.Mapping, error) {
	if v == nil {
		return nil, nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var m orderintake.Mapping
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	return m, nil
}

func (h *OrderIntakeHandlers) ingest(w http.ResponseWriter, r *http.Request) ([]orderintake.IngestResult, bool) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return nil, false
	}
	if !h.require(w, r, "create") {
		return nil, false
	}
	body, err := orderintake.DecodeJSONMap(r.Body)
	if err != nil {
		h.fail(w, r, err)
		return nil, false
	}

	payload := body
	idemKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	extRef := ""
	var mapping orderintake.Mapping
	if raw, ok := body["payload"]; ok {
		if m, ok := raw.(map[string]any); ok {
			payload = m
		}
		if v, ok := body["idempotency_key"].(string); ok && idemKey == "" {
			idemKey = strings.TrimSpace(v)
		}
		if v, ok := body["external_reference"].(string); ok {
			extRef = strings.TrimSpace(v)
		}
		if mapping, err = decodeMapping(body["mapping"]); err != nil {
			h.fail(w, r, orderintake.ErrInvalid)
			return nil, false
		}
	}

	res, err := h.svc.Ingest(r.Context(), orderintake.IngestInput{
		TenantID:          tenant,
		Channel:           orderintake.ChannelAPI,
		Rows:              []map[string]any{payload},
		Mapping:           mapping,
		IdempotencyKey:    idemKey,
		ExternalReference: extRef,
		CreatedBy:         intakeUser(r, h.App),
		SourceMeta:        map[string]string{"source": "api"},
	})
	if err != nil {
		h.fail(w, r, err)
		return nil, false
	}
	return res, true
}

// IngestAPI accepts one JSON order (raw object or {payload, mapping,
// idempotency_key}) from the API channel.
func (h *OrderIntakeHandlers) IngestAPI(w http.ResponseWriter, r *http.Request) {
	res, ok := h.ingest(w, r)
	if !ok {
		return
	}
	h.writeIngest(w, r, res)
}

func (h *OrderIntakeHandlers) writeIngest(w http.ResponseWriter, r *http.Request, res []orderintake.IngestResult) {
	status := http.StatusCreated
	allExisting := true
	for _, x := range res {
		if !x.Replay && !x.Duplicate {
			allExisting = false
		}
	}
	if allExisting {
		status = http.StatusOK
	}
	if intakeWantsJSON(r) {
		writeJSON(w, status, map[string]any{"results": res})
		return
	}
	http.Redirect(w, r, "/order-intake", http.StatusSeeOther)
}

// UploadCSV accepts a CSV file (multipart `file`, raw text/csv body or
// {content, mapping, idempotency_key} JSON) and stages every row.
func (h *OrderIntakeHandlers) UploadCSV(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	if !h.require(w, r, "create") {
		return
	}

	var (
		data    io.Reader
		idem    = strings.TrimSpace(r.Header.Get("Idempotency-Key"))
		mapping orderintake.Mapping
	)
	r.Body = http.MaxBytesReader(w, r.Body, 8<<20)
	switch {
	case strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data"):
		if err := r.ParseMultipartForm(8 << 20); err != nil { //nolint:gosec // G120: request body capped by http.MaxBytesReader above
			h.deny(w, r, http.StatusBadRequest, "invalid multipart upload")
			return
		}
		file, _, err := r.FormFile("file")
		if err != nil {
			h.deny(w, r, http.StatusBadRequest, "file is required")
			return
		}
		defer func() { _ = file.Close() }()
		data = file
		if idem == "" {
			idem = strings.TrimSpace(r.PostFormValue("idempotency_key"))
		}
		if raw := strings.TrimSpace(r.PostFormValue("mapping")); raw != "" {
			var m orderintake.Mapping
			if err := json.Unmarshal([]byte(raw), &m); err != nil {
				h.deny(w, r, http.StatusBadRequest, "mapping must be canonical-field -> source-paths JSON")
				return
			}
			mapping = m
		}
	case strings.HasPrefix(r.Header.Get("Content-Type"), "application/json"):
		body, err := orderintake.DecodeJSONMap(r.Body)
		if err != nil {
			h.fail(w, r, err)
			return
		}
		content, _ := body["content"].(string)
		if strings.TrimSpace(content) == "" {
			h.deny(w, r, http.StatusBadRequest, "content is required")
			return
		}
		data = strings.NewReader(content)
		if v, ok := body["idempotency_key"].(string); ok && idem == "" {
			idem = strings.TrimSpace(v)
		}
		m, err := decodeMapping(body["mapping"])
		if err != nil {
			h.fail(w, r, orderintake.ErrInvalid)
			return
		}
		mapping = m
	default:
		data = r.Body
	}

	rows, err := orderintake.ParseCSV(data)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	res, err := h.svc.Ingest(r.Context(), orderintake.IngestInput{
		TenantID:       tenant,
		Channel:        orderintake.ChannelCSV,
		Rows:           rows,
		Mapping:        mapping,
		IdempotencyKey: idem,
		CreatedBy:      intakeUser(r, h.App),
		SourceMeta:     map[string]string{"source": "csv"},
	})
	if err != nil {
		h.fail(w, r, err)
		return
	}
	h.writeIngest(w, r, res)
}

// EmailWebhook is the public inbound-mail endpoint. A mail provider (or any
// SMTP-to-HTTP bridge) posts the raw email JSON here; no IMAP connection is
// made. Authentication is the shared X-Intake-Token / Bearer token, and the
// tenant is the X-Tenant-ID header (or the payload's tenant_id). Attachment
// contents are recorded by name only; CSV bodies should use the CSV channel.
func (h *OrderIntakeHandlers) EmailWebhook(w http.ResponseWriter, r *http.Request) {
	if h.webhookToken == "" {
		writeJSONError(w, http.StatusServiceUnavailable, "email intake webhook is not configured")
		return
	}
	token := strings.TrimSpace(r.Header.Get("X-Intake-Token"))
	if token == "" {
		token = strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	}
	if subtle.ConstantTimeCompare([]byte(token), []byte(h.webhookToken)) != 1 {
		writeJSONError(w, http.StatusUnauthorized, "invalid intake token")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 8<<20)
	in, payload, err := orderintake.ParseEmail(r.Body)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	tenant := strings.TrimSpace(r.Header.Get("X-Tenant-ID"))
	if tenant == "" {
		tenant = strings.TrimSpace(in.TenantID)
	}
	if tenant == "" {
		writeJSONError(w, http.StatusBadRequest, "tenant_id is required (X-Tenant-ID header or payload)")
		return
	}
	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if key == "" {
		key = in.IdempotencyKey
	}
	if key == "" {
		key = in.MessageID
	}

	res, err := h.svc.Ingest(r.Context(), orderintake.IngestInput{
		TenantID:       tenant,
		Channel:        orderintake.ChannelEmail,
		Rows:           []map[string]any{payload},
		Mapping:        in.Mapping,
		IdempotencyKey: key,
		CreatedBy:      "email-webhook",
		SourceMeta: map[string]string{
			"from":       in.From,
			"subject":    in.Subject,
			"message_id": in.MessageID,
		},
	})
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": res})
}

// ── Read / act JSON ──────────────────────────────────────────────────────

// ListJSON lists staged orders, newest first.
func (h *OrderIntakeHandlers) ListJSON(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	orders, err := h.svc.List(r.Context(), tenant, r.URL.Query().Get("status"), limit, offset)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"orders": orders})
}

// GetJSON returns one staged order; a foreign tenant's id is a 404.
func (h *OrderIntakeHandlers) GetJSON(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	order, err := h.svc.Get(r.Context(), tenant, chi.URLParam(r, "id"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, order)
}

// Convert turns a validated order into a booking.
func (h *OrderIntakeHandlers) Convert(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	if !h.require(w, r, "convert") {
		return
	}
	order, err := h.svc.Convert(r.Context(), tenant, chi.URLParam(r, "id"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if intakeWantsJSON(r) {
		writeJSON(w, http.StatusOK, order)
		return
	}
	http.Redirect(w, r, "/order-intake", http.StatusSeeOther)
}

// Reject closes a staged order with a reason.
func (h *OrderIntakeHandlers) Reject(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	if !h.require(w, r, "reject") {
		return
	}
	reason := strings.TrimSpace(r.URL.Query().Get("reason"))
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		var body struct {
			Reason string `json:"reason"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Reason != "" {
			reason = strings.TrimSpace(body.Reason)
		}
	} else if v := strings.TrimSpace(r.PostFormValue("reason")); v != "" {
		reason = v
	}
	order, err := h.svc.Reject(r.Context(), tenant, chi.URLParam(r, "id"), reason)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if intakeWantsJSON(r) {
		writeJSON(w, http.StatusOK, order)
		return
	}
	http.Redirect(w, r, "/order-intake", http.StatusSeeOther)
}

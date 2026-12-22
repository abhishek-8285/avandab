package handlers

import (
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"transport-app/internal/apperr"
	"transport-app/internal/auth"
	bookingapp "transport-app/internal/booking/application"
	bookingagg "transport-app/internal/booking/domain/aggregate"
	clientapp "transport-app/internal/client"
	"transport-app/internal/domain"
	entitlementApp "transport-app/internal/entitlement/application"
	"transport-app/internal/httpx"
	invoiceapp "transport-app/internal/invoice/application"
	"transport-app/internal/logging"
	"transport-app/internal/middleware"
	"transport-app/internal/repository"
	"transport-app/internal/shared"
	clock "transport-app/internal/shared/clock"
	id "transport-app/internal/shared/id"
	uow "transport-app/internal/shared/uow"
	tripapp "transport-app/internal/trip/application"
	workflowapp "transport-app/internal/workflow/application"
)

func bookingActionFailed(h *BookingHandlers, w http.ResponseWriter, r *http.Request, err error, title string) {
	msg := "Something went wrong while processing this booking. Please try again."
	if ae, ok := apperr.From(err); ok {
		msg = ae.UserMsg
	}
	slog.ErrorContext(r.Context(), "booking action failed",
		slog.String("path", r.URL.Path),
		slog.String("error", logging.Redact(err.Error())),
	)
	session, _ := h.getUserFromContext(r)
	h.renderError(w, http.StatusBadRequest, title, msg, session)
}

// BookingHandlers handles booking management.
type BookingHandlers struct {
	*App
	createUC      *bookingapp.CreateBookingUseCase
	confirmUC     *bookingapp.ConfirmBookingUseCase
	confirmTripUC *workflowapp.ConfirmBookingAndCreateTrip
	cancelUC      *bookingapp.CancelBookingUseCase
	getUC         *bookingapp.GetBookingUseCase
	listUC        *bookingapp.ListBookingsUseCase
	updateUC      *bookingapp.UpdateBookingUseCase
	deleteUC      *bookingapp.DeleteBookingUseCase
	completeUC    *bookingapp.CompleteBookingUseCase
}

func (h *BookingHandlers) init() {
	if h.createUC == nil {
		uowImpl := uow.NewSQLUnitOfWork(h.DB)
		clockImpl := clock.NewRealClock()
		idGenImpl := id.NewUUIDGenerator()

		metering := entitlementApp.NewService(h.DB)
		h.createUC = bookingapp.NewCreateBookingUseCase(uowImpl, idGenImpl, clockImpl).
			WithOperationGate(metering).
			WithUsageMeter(metering).
			WithClientContractGate(clientapp.NewService(h.DB))
		h.confirmUC = bookingapp.NewConfirmBookingUseCase(uowImpl, clockImpl)
		h.cancelUC = bookingapp.NewCancelBookingUseCase(uowImpl, clockImpl).
			WithUsageMeter(metering)
		h.getUC = bookingapp.NewGetBookingUseCase(uowImpl)
		h.listUC = bookingapp.NewListBookingsUseCase(uowImpl)
		h.updateUC = bookingapp.NewUpdateBookingUseCase(uowImpl)
		h.deleteUC = bookingapp.NewDeleteBookingUseCase(uowImpl)
		h.completeUC = bookingapp.NewCompleteBookingUseCase(uowImpl, clockImpl)
		h.confirmTripUC = workflowapp.NewConfirmBookingAndCreateTrip(
			uowImpl, h.confirmUC, h.cancelUC, tripapp.NewCreateTripUseCase(uowImpl, idGenImpl, clockImpl), invoiceapp.NewGenerateInvoiceUseCase(uowImpl, idGenImpl, clockImpl),
		)
	}
}

func (h *BookingHandlers) Routes(r chi.Router) {
	r.With(middleware.ResourcePermission(h.AuthSrv, "bookings", "read")).Get("/", h.List)
	r.With(middleware.ResourcePermission(h.AuthSrv, "bookings", "create")).Get("/new", h.New)
	r.With(middleware.ResourcePermission(h.AuthSrv, "bookings", "create")).Post("/new", h.Create)
	r.With(middleware.ResourcePermission(h.AuthSrv, "bookings", "read")).Get("/{id}", h.View)
	r.With(middleware.ResourcePermission(h.AuthSrv, "bookings", "update")).Get("/{id}/edit", h.Edit)
	r.With(middleware.ResourcePermission(h.AuthSrv, "bookings", "update")).Post("/{id}/edit", h.Update)
	r.With(middleware.ResourcePermission(h.AuthSrv, "bookings", "delete")).Post("/{id}/delete", h.Delete)
	r.With(middleware.ResourcePermission(h.AuthSrv, "bookings", "approve")).Post("/{id}/confirm", h.Confirm)
	r.With(middleware.ResourcePermission(h.AuthSrv, "bookings", "cancel")).Post("/{id}/cancel", h.Cancel)
	r.With(middleware.ResourcePermission(h.AuthSrv, "bookings", "update")).Post("/{id}/complete", h.Complete)
}

func (h *BookingHandlers) List(w http.ResponseWriter, r *http.Request) {
	h.init()
	session, _ := h.getUserFromContext(r)
	pp := parsePaginationParams(r)

	tenantID := shared.TenantIDFromContext(r.Context())

	res, err := h.listUC.Execute(r.Context(), bookingapp.ListBookingsQuery{
		TenantID: tenantID,
		Page:     pp.Page,
		Limit:    pp.Limit,
		Search:   pp.Query,
		Status:   pp.Status,
		DateFrom: pp.DateFrom,
		DateTo:   pp.DateTo,
	})
	if err != nil {
		httpx.Error(w, r, err)
		return
	}

	pd := newPaginationData(pp, res.Total, "/bookings")
	pd.From = pp.DateFrom
	pd.To = pp.DateTo

	if isDatastarRequest(r) {
		h.renderFragment(w, r, "booking_list_table.html", map[string]interface{}{
			"Bookings":     res.Bookings,
			"Pagination":   pd,
			"Query":        pp.Query,
			"StatusFilter": pp.Status,
			"DateFrom":     pp.DateFrom,
			"DateTo":       pp.DateTo,
		})
		return
	}

	h.renderPage(w, r, "booking_list.html", PageData{
		Title: "Bookings",
		User:  session,
		Extra: map[string]interface{}{"Bookings": res.Bookings, "Pagination": pd, "Query": pp.Query, "StatusFilter": pp.Status, "DateFilterError": pp.DateFilterError, "DateFrom": pp.DateFrom, "DateTo": pp.DateTo, "KPIs": h.bookingKPIs(r.Context())},
	})
}

func (h *BookingHandlers) New(w http.ResponseWriter, r *http.Request) {
	session, _ := h.getUserFromContext(r)
	customers, _, _ := h.Services.Customers.ListCustomers(r.Context(), "", 1000, 0)
	routes, _, _ := h.Services.Routes.ListRoutes(r.Context(), "", 1000, 0)
	clients, _, _ := clientapp.NewService(h.DB).List(r.Context(), string(shared.TenantIDFromContext(r.Context())), clientapp.Filter{Limit: 1000})
	h.renderForm(w, r, "booking_edit.html", PageData{
		Title: "New Booking",
		User:  session,
		Extra: map[string]interface{}{"Customers": customers, "Routes": routes, "Clients": clients, "IdempotencyKey": uuid.NewString()},
	})
}

// parseBookingPrice rejects missing/non-numeric/NaN/Inf/negative prices and
// values that would overflow int64 minor units (paise).
func parseBookingPrice(raw string) (float64, error) {
	s := strings.TrimSpace(raw)
	v, err := strconv.ParseFloat(s, 64)
	if s == "" || err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > float64(math.MaxInt64)/100.0 {
		return 0, errors.New("price must be a non-negative number")
	}
	return v, nil
}

// renderBookingCreateError re-renders the new-booking form with the data it
// needs to stay usable (customers/routes) and keeps the idempotency key
// stable so a retry after a validation error cannot double-create.
func (h *BookingHandlers) renderBookingCreateError(w http.ResponseWriter, r *http.Request, flash, idemKey string) {
	session, _ := h.getUserFromContext(r)
	customers, _, _ := h.Services.Customers.ListCustomers(r.Context(), "", 1000, 0)
	routes, _, _ := h.Services.Routes.ListRoutes(r.Context(), "", 1000, 0)
	clients, _, _ := clientapp.NewService(h.DB).List(r.Context(), string(shared.TenantIDFromContext(r.Context())), clientapp.Filter{Limit: 1000})
	h.renderForm(w, r, "booking_edit.html", PageData{
		Title:      "New Booking",
		User:       session,
		FlashError: flash,
		Extra:      map[string]interface{}{"Customers": customers, "Routes": routes, "Clients": clients, "IdempotencyKey": idemKey},
	})
}

func (h *BookingHandlers) Create(w http.ResponseWriter, r *http.Request) {
	h.init()
	if err := r.ParseForm(); err != nil {
		httpx.Error(w, r, apperr.New(apperr.CodeValidation).WithCause(err))
		return
	}

	customerID := r.PostFormValue("customer_id")
	routeID := r.PostFormValue("route_id")
	passengers, _ := strconv.ParseInt(r.PostFormValue("passengers"), 10, 64)
	cargoWeight, _ := strconv.ParseFloat(r.PostFormValue("cargo_weight"), 64)
	// Idempotency: the web form carries a hidden per-render key; API clients
	// may still send the header.
	idemKey := strings.TrimSpace(r.PostFormValue("idempotency_key"))
	if idemKey == "" {
		idemKey = strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	}
	price, priceErr := parseBookingPrice(r.PostFormValue("price"))
	if priceErr != nil {
		h.renderBookingCreateError(w, r, "Enter a valid price.", idemKey)
		return
	}
	tenantID := shared.TenantIDFromContext(r.Context())

	_, err := h.createUC.Execute(r.Context(), bookingapp.CreateBookingCommand{
		TenantID:       tenantID,
		CustomerID:     customerID,
		ClientID:       r.PostFormValue("client_id"),
		RouteID:        routeID,
		PickupDate:     r.PostFormValue("pickup_date"),
		VehicleType:    r.PostFormValue("vehicle_type"),
		Passengers:     passengers,
		CargoWeight:    &cargoWeight,
		Price:          price,
		Notes:          r.PostFormValue("notes"),
		IdempotencyKey: idemKey,
	})
	if err != nil {
		flash := "We couldn't save this booking. Please review the details and try again."
		if ae, ok := apperr.From(err); ok {
			flash = ae.UserMsg
		}
		slog.ErrorContext(r.Context(), "booking create failed",
			slog.String("error", logging.Redact(err.Error())))
		h.renderBookingCreateError(w, r, flash, idemKey)
		return
	}

	http.Redirect(w, r, "/bookings", http.StatusSeeOther)
}

func (h *BookingHandlers) View(w http.ResponseWriter, r *http.Request) {
	h.init()
	session, _ := h.getUserFromContext(r)
	bookingID := chi.URLParam(r, "id")
	tenantID := shared.TenantIDFromContext(r.Context())

	booking, err := h.getUC.Execute(r.Context(), bookingapp.GetBookingQuery{
		BookingID: bookingagg.BookingID(bookingID),
		TenantID:  tenantID,
	})
	if err != nil {
		h.renderError(w, http.StatusNotFound, "Booking Not Found", fmt.Sprintf("No booking found with ID %q.", bookingID), session)
		return
	}

	var (
		relatedTrip    *domain.Trip
		relatedInvoice *repository.InvoiceWithJoins
		history        []repository.AuditLogWithUser
	)
	if t, err := h.Services.Trips.GetTripByBooking(r.Context(), domain.BookingID(bookingID)); err == nil {
		relatedTrip = t
	} else if !errors.Is(err, sql.ErrNoRows) {
		slog.ErrorContext(r.Context(), "booking view: trip lookup failed",
			slog.String("booking_id", bookingID),
			slog.String("error", logging.Redact(err.Error())))
	}
	if inv, err := h.Services.Invoices.GetInvoiceByBooking(r.Context(), domain.BookingID(bookingID)); err == nil {
		relatedInvoice = &inv
	} else if !errors.Is(err, sql.ErrNoRows) {
		slog.ErrorContext(r.Context(), "booking view: invoice lookup failed",
			slog.String("booking_id", bookingID),
			slog.String("error", logging.Redact(err.Error())))
	}

	if entries, err := h.Services.Audit.ListAuditLogsByRecord(r.Context(), "bookings", bookingID, 10); err == nil {
		history = entries
	} else {
		slog.ErrorContext(r.Context(), "booking view: history lookup failed",
			slog.String("booking_id", bookingID),
			slog.String("error", logging.Redact(err.Error())))
	}

	h.renderPage(w, r, "booking_view.html", PageData{
		Title: "View Booking",
		User:  session,
		Extra: map[string]interface{}{"Booking": booking, "RelatedTrip": relatedTrip, "RelatedInvoice": relatedInvoice, "History": history},
	})
}

func (h *BookingHandlers) Edit(w http.ResponseWriter, r *http.Request) {
	h.init()
	bookingID := chi.URLParam(r, "id")
	session, _ := h.getUserFromContext(r)
	tenantID := shared.TenantIDFromContext(r.Context())

	booking, err := h.getUC.Execute(r.Context(), bookingapp.GetBookingQuery{
		BookingID: bookingagg.BookingID(bookingID),
		TenantID:  tenantID,
	})
	if err != nil {
		h.renderError(w, http.StatusNotFound, "Booking Not Found", fmt.Sprintf("No booking found with ID %q.", bookingID), session)
		return
	}
	customers, _, _ := h.Services.Customers.ListCustomers(r.Context(), "", 1000, 0)
	routes, _, _ := h.Services.Routes.ListRoutes(r.Context(), "", 1000, 0)
	h.renderForm(w, r, "booking_edit.html", PageData{
		Title: "Edit Booking",
		User:  session,
		Extra: map[string]interface{}{"Booking": booking, "Customers": customers, "Routes": routes},
	})
}

func (h *BookingHandlers) Update(w http.ResponseWriter, r *http.Request) {
	h.init()
	if err := r.ParseForm(); err != nil {
		httpx.Error(w, r, apperr.New(apperr.CodeValidation).WithCause(err))
		return
	}

	bookingID := chi.URLParam(r, "id")
	customerID := r.PostFormValue("customer_id")
	routeID := r.PostFormValue("route_id")
	passengers, _ := strconv.ParseInt(r.PostFormValue("passengers"), 10, 64)
	cargoWeight, _ := strconv.ParseFloat(r.PostFormValue("cargo_weight"), 64)
	tenantID := shared.TenantIDFromContext(r.Context())

	renderEditError := func(flash string) {
		booking, _ := h.getUC.Execute(r.Context(), bookingapp.GetBookingQuery{
			BookingID: bookingagg.BookingID(bookingID),
			TenantID:  tenantID,
		})
		customers, _, _ := h.Services.Customers.ListCustomers(r.Context(), "", 1000, 0)
		routes, _, _ := h.Services.Routes.ListRoutes(r.Context(), "", 1000, 0)
		session, _ := h.getUserFromContext(r)
		h.renderForm(w, r, "booking_edit.html", PageData{
			Title:      "Edit Booking",
			User:       session,
			FlashError: flash,
			Extra:      map[string]interface{}{"Booking": booking, "Customers": customers, "Routes": routes},
		})
	}

	price, priceErr := parseBookingPrice(r.PostFormValue("price"))
	if priceErr != nil {
		renderEditError("Enter a valid price.")
		return
	}

	err := h.updateUC.Execute(r.Context(), bookingapp.UpdateBookingCommand{
		BookingID:   bookingagg.BookingID(bookingID),
		TenantID:    tenantID,
		CustomerID:  customerID,
		RouteID:     routeID,
		PickupDate:  r.PostFormValue("pickup_date"),
		VehicleType: r.PostFormValue("vehicle_type"),
		Passengers:  passengers,
		CargoWeight: &cargoWeight,
		Price:       price,
		Notes:       r.PostFormValue("notes"),
	})
	if err != nil {
		flash := "We couldn't save your changes. Please review the details and try again."
		if ae, ok := apperr.From(err); ok {
			flash = ae.UserMsg
		}
		slog.ErrorContext(r.Context(), "booking update failed",
			slog.String("booking_id", bookingID),
			slog.String("error", logging.Redact(err.Error())))
		renderEditError(flash)
		return
	}
	redirectLocal(w, r, "/bookings/"+bookingID)
}

func (h *BookingHandlers) Complete(w http.ResponseWriter, r *http.Request) {
	h.init()
	bookingID := chi.URLParam(r, "id")
	tenantID := shared.TenantIDFromContext(r.Context())

	err := h.completeUC.Execute(r.Context(), bookingapp.CompleteBookingCommand{
		BookingID: bookingagg.BookingID(bookingID),
		TenantID:  tenantID,
	})
	if err != nil {
		bookingActionFailed(h, w, r, err, "Could Not Complete Booking")
		return
	}
	redirectLocal(w, r, "/bookings/"+bookingID)
}

func (h *BookingHandlers) Delete(w http.ResponseWriter, r *http.Request) {
	h.init()
	bookingID := chi.URLParam(r, "id")
	tenantID := shared.TenantIDFromContext(r.Context())

	if err := h.deleteUC.Execute(r.Context(), bookingapp.DeleteBookingCommand{
		BookingID: bookingagg.BookingID(bookingID),
		TenantID:  tenantID,
	}); err != nil {
		bookingActionFailed(h, w, r, err, "Could Not Delete Booking")
		return
	}
	http.Redirect(w, r, "/bookings", http.StatusSeeOther)
}

func (h *BookingHandlers) Confirm(w http.ResponseWriter, r *http.Request) {
	h.init()
	bookingID := chi.URLParam(r, "id")
	tenantID := shared.TenantIDFromContext(r.Context())

	booking, err := h.getUC.Execute(r.Context(), bookingapp.GetBookingQuery{BookingID: bookingagg.BookingID(bookingID), TenantID: tenantID})
	if err == nil {
		_, err = h.confirmTripUC.Execute(r.Context(), workflowapp.ConfirmBookingAndCreateTripCommand{
			BookingID: bookingagg.BookingID(bookingID), TenantID: tenantID,
			RouteID: booking.RouteID, DepartureTime: booking.PickupDate,
			IdempotencyKey: "confirm-trip-" + bookingID,
			CustomerID:     booking.CustomerID,
		})
	}
	if err != nil {
		bookingActionFailed(h, w, r, err, "Could Not Confirm Booking")
		return
	}
	redirectLocal(w, r, "/bookings/"+bookingID)
}

func (h *BookingHandlers) Cancel(w http.ResponseWriter, r *http.Request) {
	h.init()
	bookingID := chi.URLParam(r, "id")
	tenantID := shared.TenantIDFromContext(r.Context())

	err := h.cancelUC.Execute(r.Context(), bookingapp.CancelBookingCommand{
		BookingID: bookingagg.BookingID(bookingID),
		TenantID:  tenantID,
	})
	if err != nil {
		bookingActionFailed(h, w, r, err, "Could Not Cancel Booking")
		return
	}
	redirectLocal(w, r, "/bookings/"+bookingID)
}

// ── S5: Bookings kanban board (Spec 22 §2.4, §4.2) ──────────────────────

// boardCard is one kanban card (Spec 22 §2.4 shape, real status machine).
type boardCard struct {
	ID       string  `json:"id"`
	Number   string  `json:"number,omitempty"`
	Customer string  `json:"customer,omitempty"`
	Vehicle  string  `json:"vehicle,omitempty"`
	Driver   string  `json:"driver,omitempty"`
	Freight  float64 `json:"freight"`
	Deadline string  `json:"deadline,omitempty"`
}

type boardColumn struct {
	Status string      `json:"status"`
	Cards  []boardCard `json:"cards"`
}

// boardColumns maps the real booking state machine onto board lanes.
// Spec 22's new/assigned/en_route/delivered/settled lanes correspond to
// the existing pending/confirmed/completed lifecycle (+ cancelled side
// lane); transitions always go through the EXISTING confirm/complete/
// cancel endpoints — no new mutation endpoint (Spec 22 §2.4).
var boardColumns = []string{"pending", "confirmed", "completed", "cancelled"}

func (h *BookingHandlers) Board(w http.ResponseWriter, r *http.Request) {
	h.init()
	tenantID := shared.TenantIDFromContext(r.Context())

	boardRows, err := bookingapp.NewBoardQueries(h.DB).Rows(r.Context(), string(tenantID))
	if err != nil {
		httpx.Error(w, r, err)
		return
	}

	cardsByStatus := make(map[string][]boardCard, len(boardColumns))
	for _, s := range boardColumns {
		cardsByStatus[s] = []boardCard{}
	}
	for _, row := range boardRows {
		card := boardCard{
			ID: row.ID, Number: row.Number, Customer: row.Customer,
			Freight: row.Freight, Vehicle: row.Vehicle, Driver: row.Driver,
		}
		if row.Pickup.Valid {
			card.Deadline = row.Pickup.Time.Format("2006-01-02")
		}
		status := row.Status
		if _, known := cardsByStatus[status]; !known {
			status = "pending"
		}
		cardsByStatus[status] = append(cardsByStatus[status], card)
	}

	columns := make([]boardColumn, 0, len(boardColumns))
	for _, s := range boardColumns {
		columns = append(columns, boardColumn{Status: s, Cards: cardsByStatus[s]})
	}

	if r.URL.Query().Get("format") == "json" {
		httpx.JSON(w, http.StatusOK, map[string]any{"columns": columns})
		return
	}

	session, _ := r.Context().Value(auth.ContextUser).(*auth.SessionData)
	h.renderPage(w, r, "bookings_board.html", PageData{
		Title: "Bookings Board",
		User:  session,
		Extra: map[string]interface{}{"Columns": columns},
	})
}

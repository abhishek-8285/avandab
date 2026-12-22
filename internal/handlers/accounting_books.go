package handlers

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"transport-app/internal/accounting"
	"transport-app/internal/middleware"
	"transport-app/internal/service"
)

// errBooksUnavailable is returned when the app has no database handle.
var errBooksUnavailable = errors.New("accounting unavailable")

// BooksHandlers exposes the real-time balance sheet: statements, chart of
// accounts admin, manual vouchers and period closing.
type BooksHandlers struct {
	*App
	svc *accounting.Service
}

// NewBooksHandlers wires the accounting service over the app database.
func NewBooksHandlers(app *App) *BooksHandlers {
	var svc *accounting.Service
	if app != nil && app.DB != nil {
		svc = accounting.NewService(app.DB, slog.Default())
	}
	return &BooksHandlers{App: app, svc: svc}
}

// Routes mounts the HTML pages. RBAC reuses seeded permissions:
// accounting:read for statements, accounting:sync for writes (admins).
func (h *BooksHandlers) Routes(r chi.Router) {
	read := middleware.ResourcePermission(h.AuthSrv, "accounting", "read")
	write := middleware.ResourcePermission(h.AuthSrv, "accounting", "sync")

	r.With(read).Get("/", h.BalanceSheetPage)
	r.With(read).Get("/balance-sheet", h.BalanceSheetPage)
	r.With(read).Get("/trial-balance", h.TrialBalancePage)
	r.With(read).Get("/accounts", h.ChartPage)
	r.With(read).Get("/accounts/{id}/ledger", h.AccountLedgerPage)

	r.With(write).Post("/accounts", h.CreateAccountForm)
	r.With(write).Post("/vouchers", h.PostVoucherForm)
	r.With(write).Post("/periods", h.CreatePeriodForm)
	r.With(write).Post("/periods/{id}/close", h.ClosePeriodForm)
}

// APIRoutes mounts the JSON surface.
func (h *BooksHandlers) APIRoutes(r chi.Router) {
	read := middleware.RequirePermission(h.AuthSrv, "accounting", "read")
	write := middleware.RequirePermission(h.AuthSrv, "accounting", "sync")

	r.With(read).Get("/balance-sheet", h.APIBalanceSheet)
	r.With(read).Get("/trial-balance", h.APITrialBalance)
	r.With(read).Get("/accounts", h.APIListAccounts)
	r.With(write).Post("/accounts", h.APICreateAccount)
	r.With(write).Put("/accounts/{id}", h.APIUpdateAccount)
	r.With(write).Delete("/accounts/{id}", h.APIDeleteAccount)
	r.With(read).Get("/accounts/{id}/ledger", h.APIAccountLedger)
	r.With(read).Get("/vouchers", h.APIListVouchers)
	r.With(write).Post("/vouchers", h.APIPostVoucher)
	r.With(read).Get("/periods", h.APIListPeriods)
	r.With(write).Post("/periods", h.APICreatePeriod)
	r.With(write).Post("/periods/{id}/close", h.APIClosePeriod)
	r.With(write).Post("/posting-outbox/process", h.APIProcessPostingOutbox)
}

func (h *BooksHandlers) service() (*accounting.Service, bool) {
	if h == nil || h.svc == nil {
		return nil, false
	}
	return h.svc, true
}

// writeBooksError maps domain errors to HTTP status codes. Cross-tenant
// lookups collapse to 404 so ids never leak between tenants.
func writeBooksError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, errBooksUnavailable):
		status = http.StatusServiceUnavailable
	case errors.Is(err, accounting.ErrNotFound):
		status = http.StatusNotFound
	case errors.Is(err, accounting.ErrTenantRequired):
		status = http.StatusUnauthorized
	case errors.Is(err, accounting.ErrUnbalanced), errors.Is(err, accounting.ErrInvalid):
		status = http.StatusBadRequest
	case errors.Is(err, accounting.ErrPeriodClosed), errors.Is(err, accounting.ErrConflict):
		status = http.StatusConflict
	case errors.Is(err, accounting.ErrNotPostable), errors.Is(err, accounting.ErrInactive), errors.Is(err, accounting.ErrInUse):
		status = http.StatusUnprocessableEntity
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
}

func writeBooksJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func booksRedirect(w http.ResponseWriter, r *http.Request, base, okMsg, errMsg string) {
	target := base
	switch {
	case errMsg != "":
		target += "?error=" + url.QueryEscape(errMsg)
	case okMsg != "":
		target += "?ok=" + url.QueryEscape(okMsg)
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// ---- HTML pages ----

// BalanceSheetPage renders the statement as of a date.
func (h *BooksHandlers) BalanceSheetPage(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.service()
	if !ok {
		h.renderError(w, http.StatusServiceUnavailable, "Accounting unavailable", "The accounting service is not configured.", nil)
		return
	}
	user, _ := h.getUserFromContext(r)
	asOf := r.URL.Query().Get("as_of")
	sheet, err := svc.BalanceSheet(r.Context(), asOf)
	if err != nil {
		h.renderError(w, booksStatus(err), "Balance sheet unavailable", err.Error(), user)
		return
	}
	h.renderPage(w, r, "accounting_balance_sheet.html", PageData{
		Title: "Balance Sheet",
		User:  user,
		Extra: map[string]interface{}{
			"Sheet":       sheet,
			"AsOf":        sheet.AsOf,
			"Error":       r.URL.Query().Get("error"),
			"OK":          r.URL.Query().Get("ok"),
			"CurrentPath": "/accounting/balance-sheet",
		},
	})
}

// TrialBalancePage renders one period's trial balance.
func (h *BooksHandlers) TrialBalancePage(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.service()
	if !ok {
		h.renderError(w, http.StatusServiceUnavailable, "Accounting unavailable", "The accounting service is not configured.", nil)
		return
	}
	user, _ := h.getUserFromContext(r)
	periodID := r.URL.Query().Get("period_id")
	tb, err := svc.TrialBalance(r.Context(), periodID)
	if err != nil && !errors.Is(err, accounting.ErrNotFound) {
		h.renderError(w, booksStatus(err), "Trial balance unavailable", err.Error(), user)
		return
	}
	periods, _ := svc.ListPeriods(r.Context())
	h.renderPage(w, r, "accounting_trial_balance.html", PageData{
		Title: "Trial Balance",
		User:  user,
		Extra: map[string]interface{}{
			"TB":          tb,
			"Periods":     periods,
			"PeriodID":    periodID,
			"Error":       r.URL.Query().Get("error"),
			"OK":          r.URL.Query().Get("ok"),
			"CurrentPath": "/accounting/trial-balance",
		},
	})
}

// ChartPage renders chart-of-accounts admin plus the manual voucher form.
func (h *BooksHandlers) ChartPage(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.service()
	if !ok {
		h.renderError(w, http.StatusServiceUnavailable, "Accounting unavailable", "The accounting service is not configured.", nil)
		return
	}
	user, _ := h.getUserFromContext(r)
	tree, err := svc.AccountTree(r.Context())
	if err != nil {
		h.renderError(w, booksStatus(err), "Chart of accounts unavailable", err.Error(), user)
		return
	}
	accounts, _ := svc.ListAccounts(r.Context())
	vouchers, _ := svc.ListVouchers(r.Context(), 20)
	h.renderPage(w, r, "accounting_coa.html", PageData{
		Title: "Chart of Accounts",
		User:  user,
		Extra: map[string]interface{}{
			"Tree":        tree,
			"Accounts":    accounts,
			"Vouchers":    vouchers,
			"LineRows":    []int{1, 2, 3},
			"Error":       r.URL.Query().Get("error"),
			"OK":          r.URL.Query().Get("ok"),
			"CurrentPath": "/accounting/accounts",
		},
	})
}

// AccountLedgerPage renders one account's statement.
func (h *BooksHandlers) AccountLedgerPage(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.service()
	if !ok {
		h.renderError(w, http.StatusServiceUnavailable, "Accounting unavailable", "The accounting service is not configured.", nil)
		return
	}
	user, _ := h.getUserFromContext(r)
	from, to := r.URL.Query().Get("from"), r.URL.Query().Get("to")
	led, err := svc.AccountLedger(r.Context(), chi.URLParam(r, "id"), from, to)
	if err != nil {
		h.renderError(w, booksStatus(err), "Account ledger unavailable", err.Error(), user)
		return
	}
	h.renderPage(w, r, "accounting_account_ledger.html", PageData{
		Title: "Account Ledger",
		User:  user,
		Extra: map[string]interface{}{
			"Ledger":      led,
			"From":        from,
			"To":          to,
			"CurrentPath": "/accounting/accounts",
		},
	})
}

// ---- HTML form actions ----

// CreateAccountForm handles the CoA admin create form.
func (h *BooksHandlers) CreateAccountForm(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.service()
	if !ok {
		booksRedirect(w, r, "/accounting/accounts", "", "accounting unavailable")
		return
	}
	postable := r.PostFormValue("is_postable") != ""
	_, err := svc.CreateAccount(r.Context(), accounting.CreateAccountInput{
		Code:          r.PostFormValue("code"),
		Name:          r.PostFormValue("name"),
		AccountType:   accounting.AccountType(r.PostFormValue("account_type")),
		NormalBalance: r.PostFormValue("normal_balance"),
		ParentID:      r.PostFormValue("parent_id"),
		IsPostable:    &postable,
	})
	if err != nil {
		booksRedirect(w, r, "/accounting/accounts", "", err.Error())
		return
	}
	booksRedirect(w, r, "/accounting/accounts", "account created", "")
}

// PostVoucherForm handles the manual voucher form (amounts in rupees).
func (h *BooksHandlers) PostVoucherForm(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.service()
	if !ok {
		booksRedirect(w, r, "/accounting/accounts", "", "accounting unavailable")
		return
	}
	if err := r.ParseForm(); err != nil {
		booksRedirect(w, r, "/accounting/accounts", "", "invalid form")
		return
	}
	accounts := r.PostForm["account_id"]
	debits := r.PostForm["debit"]
	credits := r.PostForm["credit"]
	var lines []accounting.VoucherLine
	for i, account := range accounts {
		if strings.TrimSpace(account) == "" {
			continue
		}
		line := accounting.VoucherLine{AccountID: account}
		if i < len(debits) {
			line.DebitMinor = service.ToMinor(parseRupees(debits[i]))
		}
		if i < len(credits) {
			line.CreditMinor = service.ToMinor(parseRupees(credits[i]))
		}
		if line.DebitMinor == 0 && line.CreditMinor == 0 {
			continue
		}
		lines = append(lines, line)
	}
	user, _ := h.getUserFromContext(r)
	postedBy := ""
	if user != nil {
		postedBy = user.UserID
	}
	_, err := svc.PostVoucher(r.Context(), accounting.PostVoucherInput{
		VoucherType: r.PostFormValue("voucher_type"),
		EntryDate:   r.PostFormValue("entry_date"),
		PostedBy:    postedBy,
		Memo:        r.PostFormValue("memo"),
		Lines:       lines,
	})
	if err != nil {
		booksRedirect(w, r, "/accounting/accounts", "", err.Error())
		return
	}
	booksRedirect(w, r, "/accounting/accounts", "voucher posted", "")
}

// CreatePeriodForm opens a period.
func (h *BooksHandlers) CreatePeriodForm(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.service()
	if !ok {
		booksRedirect(w, r, "/accounting/trial-balance", "", "accounting unavailable")
		return
	}
	_, err := svc.CreatePeriod(r.Context(), r.PostFormValue("start_date"), r.PostFormValue("end_date"))
	if err != nil {
		booksRedirect(w, r, "/accounting/trial-balance", "", err.Error())
		return
	}
	booksRedirect(w, r, "/accounting/trial-balance", "period created", "")
}

// ClosePeriodForm closes a period (admin-level accounting:sync permission).
func (h *BooksHandlers) ClosePeriodForm(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.service()
	if !ok {
		booksRedirect(w, r, "/accounting/trial-balance", "", "accounting unavailable")
		return
	}
	user, _ := h.getUserFromContext(r)
	closedBy := ""
	if user != nil {
		closedBy = user.UserID
	}
	res, err := svc.ClosePeriod(r.Context(), chi.URLParam(r, "id"), closedBy)
	if err != nil {
		booksRedirect(w, r, "/accounting/trial-balance", "", err.Error())
		return
	}
	booksRedirect(w, r, "/accounting/trial-balance",
		"period closed; net profit "+strconv.FormatInt(res.NetProfitMinor, 10)+" paise", "")
}

// ---- JSON API ----

func (h *BooksHandlers) APIBalanceSheet(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.service()
	if !ok {
		writeBooksError(w, errBooksUnavailable)
		return
	}
	sheet, err := svc.BalanceSheet(r.Context(), r.URL.Query().Get("as_of"))
	if err != nil {
		writeBooksError(w, err)
		return
	}
	writeBooksJSON(w, sheet)
}

func (h *BooksHandlers) APITrialBalance(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.service()
	if !ok {
		writeBooksError(w, errBooksUnavailable)
		return
	}
	tb, err := svc.TrialBalance(r.Context(), r.URL.Query().Get("period_id"))
	if err != nil {
		writeBooksError(w, err)
		return
	}
	writeBooksJSON(w, tb)
}

func (h *BooksHandlers) APIListAccounts(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.service()
	if !ok {
		writeBooksError(w, errBooksUnavailable)
		return
	}
	if r.URL.Query().Get("tree") == "1" {
		tree, err := svc.AccountTree(r.Context())
		if err != nil {
			writeBooksError(w, err)
			return
		}
		writeBooksJSON(w, tree)
		return
	}
	accounts, err := svc.ListAccounts(r.Context())
	if err != nil {
		writeBooksError(w, err)
		return
	}
	writeBooksJSON(w, accounts)
}

func (h *BooksHandlers) APICreateAccount(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.service()
	if !ok {
		writeBooksError(w, errBooksUnavailable)
		return
	}
	var in accounting.CreateAccountInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeBooksError(w, accounting.ErrInvalid)
		return
	}
	a, err := svc.CreateAccount(r.Context(), in)
	if err != nil {
		writeBooksError(w, err)
		return
	}
	w.WriteHeader(http.StatusCreated)
	writeBooksJSON(w, a)
}

func (h *BooksHandlers) APIUpdateAccount(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.service()
	if !ok {
		writeBooksError(w, errBooksUnavailable)
		return
	}
	var in accounting.UpdateAccountInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeBooksError(w, accounting.ErrInvalid)
		return
	}
	a, err := svc.UpdateAccount(r.Context(), chi.URLParam(r, "id"), in)
	if err != nil {
		writeBooksError(w, err)
		return
	}
	writeBooksJSON(w, a)
}

func (h *BooksHandlers) APIDeleteAccount(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.service()
	if !ok {
		writeBooksError(w, errBooksUnavailable)
		return
	}
	if err := svc.DeleteAccount(r.Context(), chi.URLParam(r, "id")); err != nil {
		writeBooksError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *BooksHandlers) APIAccountLedger(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.service()
	if !ok {
		writeBooksError(w, errBooksUnavailable)
		return
	}
	led, err := svc.AccountLedger(r.Context(), chi.URLParam(r, "id"),
		r.URL.Query().Get("from"), r.URL.Query().Get("to"))
	if err != nil {
		writeBooksError(w, err)
		return
	}
	writeBooksJSON(w, led)
}

func (h *BooksHandlers) APIListVouchers(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.service()
	if !ok {
		writeBooksError(w, errBooksUnavailable)
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	vouchers, err := svc.ListVouchers(r.Context(), limit)
	if err != nil {
		writeBooksError(w, err)
		return
	}
	writeBooksJSON(w, vouchers)
}

func (h *BooksHandlers) APIPostVoucher(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.service()
	if !ok {
		writeBooksError(w, errBooksUnavailable)
		return
	}
	var in accounting.PostVoucherInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeBooksError(w, accounting.ErrInvalid)
		return
	}
	// Identity and source document are server-owned: a client must not be
	// able to claim another user posted the voucher or forge idempotency.
	in.PostedBy = ""
	in.SourceTable, in.SourceID = "", ""
	if user, _ := h.getUserFromContext(r); user != nil {
		in.PostedBy = user.UserID
	}
	v, err := svc.PostVoucher(r.Context(), in)
	if err != nil {
		writeBooksError(w, err)
		return
	}
	w.WriteHeader(http.StatusCreated)
	writeBooksJSON(w, v)
}

func (h *BooksHandlers) APIListPeriods(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.service()
	if !ok {
		writeBooksError(w, errBooksUnavailable)
		return
	}
	periods, err := svc.ListPeriods(r.Context())
	if err != nil {
		writeBooksError(w, err)
		return
	}
	writeBooksJSON(w, periods)
}

func (h *BooksHandlers) APICreatePeriod(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.service()
	if !ok {
		writeBooksError(w, errBooksUnavailable)
		return
	}
	var in struct {
		StartDate string `json:"start_date"`
		EndDate   string `json:"end_date"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeBooksError(w, accounting.ErrInvalid)
		return
	}
	p, err := svc.CreatePeriod(r.Context(), in.StartDate, in.EndDate)
	if err != nil {
		writeBooksError(w, err)
		return
	}
	w.WriteHeader(http.StatusCreated)
	writeBooksJSON(w, p)
}

func (h *BooksHandlers) APIClosePeriod(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.service()
	if !ok {
		writeBooksError(w, errBooksUnavailable)
		return
	}
	user, _ := h.getUserFromContext(r)
	closedBy := ""
	if user != nil {
		closedBy = user.UserID
	}
	res, err := svc.ClosePeriod(r.Context(), chi.URLParam(r, "id"), closedBy)
	if err != nil {
		writeBooksError(w, err)
		return
	}
	writeBooksJSON(w, res)
}

// APIProcessPostingOutbox drains due ledger posting outbox rows now (manual
// retry). Tenant-scoped: ProcessDue only touches the caller's tenant rows when
// the request carries one.
func (h *BooksHandlers) APIProcessPostingOutbox(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.service()
	if !ok {
		writeBooksError(w, errBooksUnavailable)
		return
	}
	n, err := svc.ProcessDue(r.Context(), accounting.DefaultPostingBatchSize)
	if err != nil {
		writeBooksError(w, err)
		return
	}
	writeBooksJSON(w, map[string]int{"processed": n})
}

func booksStatus(err error) int {
	switch {
	case errors.Is(err, accounting.ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, accounting.ErrTenantRequired):
		return http.StatusUnauthorized
	case errors.Is(err, accounting.ErrUnbalanced), errors.Is(err, accounting.ErrInvalid):
		return http.StatusBadRequest
	case errors.Is(err, accounting.ErrPeriodClosed), errors.Is(err, accounting.ErrConflict):
		return http.StatusConflict
	default:
		return http.StatusInternalServerError
	}
}

func parseRupees(raw string) float64 {
	raw = strings.TrimSpace(strings.ReplaceAll(raw, ",", ""))
	if raw == "" {
		return 0
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return 0
	}
	return v
}

package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"transport-app/internal/lrdoc"
	"transport-app/internal/middleware"
	"transport-app/internal/pdf"
	"transport-app/internal/shared"
)

// LRDocHandlers serves the transport document chain (LR, hire slip, loading
// challan, lorry arrival) over HTML and JSON. It reuses the existing
// documents:read / documents:upload permissions instead of adding new ones.
type LRDocHandlers struct {
	*App
	svc *lrdoc.Service
}

// NewLRDocHandlers builds the handler set.
func NewLRDocHandlers(app *App) *LRDocHandlers { return &LRDocHandlers{App: app} }

func (h *LRDocHandlers) service() *lrdoc.Service {
	if h.svc == nil {
		h.svc = lrdoc.NewService(lrdoc.NewSQLRepository(h.DB))
	}
	return h.svc
}

func (h *LRDocHandlers) actor(r *http.Request) string {
	if u, ok := h.getUserFromContext(r); ok && u != nil {
		return u.UserID
	}
	return ""
}

func docKindSlug(k lrdoc.Kind) string {
	switch k {
	case lrdoc.KindLR:
		return "lr"
	case lrdoc.KindHireSlip:
		return "hire-slips"
	case lrdoc.KindLoadingChallan:
		return "challans"
	case lrdoc.KindArrival:
		return "arrivals"
	}
	return strings.ToLower(string(k))
}

func docKindLabel(k lrdoc.Kind) string {
	switch k {
	case lrdoc.KindLR:
		return "Lorry Receipt / Consignment Note"
	case lrdoc.KindHireSlip:
		return "Hire Slip"
	case lrdoc.KindLoadingChallan:
		return "Loading Challan"
	case lrdoc.KindArrival:
		return "Lorry Arrival Report"
	}
	return string(k)
}

// transportDocField is one label/value pair rendered by the shared templates.
type transportDocField struct {
	Label string
	Value string
}

// docRow is the type-independent list row.
type docRow struct {
	ID     string
	Number string
	Status string
	Date   string
	Party  string
	Detail string
	Amount string
}

func money(v float64) string {
	if v == 0 {
		return ""
	}
	return fmt.Sprintf("Rs. %.2f", v)
}

func (h *LRDocHandlers) rows(kind lrdoc.Kind, docs any) []docRow {
	date := func(t time.Time) string {
		if t.IsZero() {
			return ""
		}
		return t.Format("02 Jan 2006 15:04")
	}
	out := []docRow{}
	switch kind {
	case lrdoc.KindLR:
		for _, d := range docs.([]lrdoc.LR) {
			out = append(out, docRow{ID: d.ID, Number: d.LRNumber, Status: d.Status, Date: date(d.CreatedAt),
				Party: d.ConsigneeName, Detail: d.MaterialDescription, Amount: money(d.FreightAmount)})
		}
	case lrdoc.KindHireSlip:
		for _, d := range docs.([]lrdoc.HireSlip) {
			out = append(out, docRow{ID: d.ID, Number: d.HireSlipNumber, Status: d.Status, Date: date(d.CreatedAt),
				Party: d.BrokerName, Detail: "Hire", Amount: money(d.HireRate)})
		}
	case lrdoc.KindLoadingChallan:
		for _, d := range docs.([]lrdoc.LoadingChallan) {
			out = append(out, docRow{ID: d.ID, Number: d.ChallanNumber, Status: d.Status, Date: date(d.CreatedAt),
				Party: derefDocStr(d.VehicleID), Detail: fmt.Sprintf("%d pkgs / %.2f kg", d.TotalPackages, d.TotalWeightKg)})
		}
	case lrdoc.KindArrival:
		for _, d := range docs.([]lrdoc.LorryArrival) {
			detail := fmt.Sprintf("%d/%d pkgs", d.ReceivedPackages, d.ExpectedPackages)
			if d.HasShortage() {
				detail += fmt.Sprintf(" (short %d)", d.ShortagePackages)
			}
			if d.HasDamage() {
				detail += fmt.Sprintf(" (damaged %d)", d.DamagedPackages)
			}
			out = append(out, docRow{ID: d.ID, Number: d.ArrivalNumber, Status: d.Status,
				Date: date(d.ReportedAt), Party: derefDocStr(d.VehicleID), Detail: detail})
		}
	}
	return out
}

func derefDocStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// docFields is the shared detail/print/PDF field builder per document kind.
func docFields(kind lrdoc.Kind, doc any) []transportDocField {
	f := func(label, value string) transportDocField { return transportDocField{Label: label, Value: value} }
	out := []transportDocField{}
	switch kind {
	case lrdoc.KindLR:
		d := doc.(*lrdoc.LR)
		out = append(out,
			f("LR Number", d.LRNumber), f("Status", d.Status),
			f("Booking", derefDocStr(d.BookingID)), f("Challan", derefDocStr(d.LoadingChallanID)),
			f("Consignor", d.ConsignorName), f("Consignor GSTIN", d.ConsignorGSTIN),
			f("Consignor Address", d.ConsignorAddress),
			f("Consignee", d.ConsigneeName), f("Consignee GSTIN", d.ConsigneeGSTIN),
			f("Consignee Address", d.ConsigneeAddress),
			f("Material", d.MaterialDescription), f("Material Code", d.MaterialCode),
			f("Packages", strconv.Itoa(d.Packages)), f("Weight (kg)", fmt.Sprintf("%.2f", d.WeightKg)),
			f("Declared Value", money(d.DeclaredValue)), f("Freight", money(d.FreightAmount)),
			f("Freight Paid By", d.FreightPaidBy), f("E-Way Bill", d.EWayBillNumber),
			f("Invoice", d.InvoiceNumber), f("Vehicle", derefDocStr(d.VehicleID)),
			f("Driver", derefDocStr(d.DriverID)), f("Trips", strings.Join(d.TripIDs, ", ")),
		)
	case lrdoc.KindHireSlip:
		d := doc.(*lrdoc.HireSlip)
		out = append(out,
			f("Hire Slip", d.HireSlipNumber), f("Status", d.Status),
			f("Trip", derefDocStr(d.TripID)), f("Vehicle", derefDocStr(d.VehicleID)),
			f("Broker", d.BrokerName), f("Broker GSTIN", d.BrokerGSTIN), f("Broker Contact", d.BrokerContact),
			f("Hire Rate", money(d.HireRate)), f("Advance", money(d.AdvanceAmount)),
			f("TDS Rate", fmt.Sprintf("%.2f%%", d.TDSRate)), f("TDS Amount", money(d.TDSAmount)),
			f("Balance Payable", money(d.BalanceAmount)),
		)
	case lrdoc.KindLoadingChallan:
		d := doc.(*lrdoc.LoadingChallan)
		loaded := ""
		if d.LoadedAt != nil {
			loaded = d.LoadedAt.Format("02 Jan 2006 15:04")
		}
		out = append(out,
			f("Challan", d.ChallanNumber), f("Status", d.Status),
			f("Trip", derefDocStr(d.TripID)), f("Vehicle", derefDocStr(d.VehicleID)),
			f("Driver", derefDocStr(d.DriverID)), f("Facility", derefDocStr(d.FacilityID)),
			f("Loaded At", loaded), f("Handed Over To", d.HandedOverTo), f("Received By", d.ReceivedBy),
			f("Total Packages", strconv.Itoa(d.TotalPackages)),
			f("Total Weight (kg)", fmt.Sprintf("%.2f", d.TotalWeightKg)),
			f("LRs", strconv.Itoa(len(d.LRs))),
		)
	case lrdoc.KindArrival:
		d := doc.(*lrdoc.LorryArrival)
		detention := ""
		if d.DetentionStartAt != nil {
			detention = d.DetentionStartAt.Format("02 Jan 2006 15:04")
		}
		flags := []string{}
		if d.HasShortage() {
			flags = append(flags, "SHORTAGE")
		}
		if d.HasDamage() {
			flags = append(flags, "DAMAGE")
		}
		out = append(out,
			f("Arrival", d.ArrivalNumber), f("Status", d.Status),
			f("Trip", derefDocStr(d.TripID)), f("Vehicle", derefDocStr(d.VehicleID)),
			f("Facility", derefDocStr(d.FacilityID)), f("Gate Pass", d.GatePassNumber),
			f("Yard Visit", derefDocStr(d.YardVisitID)),
			f("Reported At", d.ReportedAt.Format("02 Jan 2006 15:04")),
			f("Detention Start", detention),
			f("Expected Packages", strconv.Itoa(d.ExpectedPackages)),
			f("Received Packages", strconv.Itoa(d.ReceivedPackages)),
			f("Shortage", strconv.Itoa(d.ShortagePackages)),
			f("Damaged", strconv.Itoa(d.DamagedPackages)),
			f("Flags", strings.Join(flags, ", ")),
		)
	}
	return out
}

func nextStatuses(kind lrdoc.Kind, current string) []string {
	all := map[lrdoc.Kind][]string{
		lrdoc.KindLR:             {lrdoc.LRStatusIssued, lrdoc.LRStatusInTransit, lrdoc.LRStatusDelivered, lrdoc.LRStatusCancelled},
		lrdoc.KindHireSlip:       {lrdoc.HireStatusIssued, lrdoc.HireStatusSettled, lrdoc.HireStatusCancelled},
		lrdoc.KindLoadingChallan: {lrdoc.ChallanStatusCancelled},
		lrdoc.KindArrival:        {lrdoc.ArrivalStatusDetained, lrdoc.ArrivalStatusClosed, lrdoc.ArrivalStatusCancelled},
	}
	var out []string
	for _, s := range all[kind] {
		if lrdoc.CanTransition(kind, current, s) {
			out = append(out, s)
		}
	}
	return out
}

// ── routes ────────────────────────────────────────────────────────────────

// Routes mounts the document UI under /documents.
func (h *LRDocHandlers) Routes(r chi.Router) {
	read := middleware.ResourcePermission(h.AuthSrv, "documents", "read")
	write := middleware.ResourcePermission(h.AuthSrv, "documents", "upload")

	r.With(read).Get("/", func(w http.ResponseWriter, req *http.Request) {
		http.Redirect(w, req, "/documents/lr", http.StatusSeeOther)
	})
	r.With(read).Get("/{type}", h.WebList)
	r.With(read).Get("/{type}/new", h.WebNew)
	r.With(write).Post("/{type}", h.WebCreate)
	r.With(read).Get("/{type}/{id}", h.WebView)
	r.With(read).Get("/{type}/{id}/print", h.WebPrint)
	r.With(read).Get("/{type}/{id}/pdf", h.WebPDF)
	r.With(write).Post("/{type}/{id}/status", h.WebTransition)
	r.With(write).Post("/{type}/{id}/link-trip", h.WebLinkTrip)
	r.With(write).Post("/{type}/{id}/handover", h.WebHandover)
}

// RegisterAPIRoutes mounts /api/v1/transport-documents/*.
func (h *LRDocHandlers) RegisterAPIRoutes(r chi.Router) {
	r.Route("/api/v1/transport-documents", func(r chi.Router) {
		read := middleware.RequirePermission(h.AuthSrv, "documents", "read")
		write := middleware.RequirePermission(h.AuthSrv, "documents", "upload")
		r.With(read).Get("/{type}", h.APIList)
		r.With(write).Post("/{type}", h.APICreate)
		r.With(read).Get("/{type}/{id}", h.APIGet)
		r.With(read).Get("/{type}/{id}/pdf", h.APIPDF)
		r.With(write).Post("/{type}/{id}/status", h.APITransition)
		r.With(write).Post("/{type}/{id}/link-trip", h.APILinkTrip)
		r.With(write).Post("/{type}/{id}/handover", h.APIHandover)
	})
}

func (h *LRDocHandlers) parseKind(w http.ResponseWriter, r *http.Request) (lrdoc.Kind, bool) {
	kind, err := lrdoc.ParseKind(chi.URLParam(r, "type"))
	if err != nil {
		if isDocAPIRequest(r) {
			docError(w, http.StatusBadRequest, err.Error())
		} else {
			http.NotFound(w, r)
		}
		return "", false
	}
	return kind, true
}

func isDocAPIRequest(r *http.Request) bool {
	return strings.HasPrefix(r.URL.Path, "/api/")
}

// ── web ──────────────────────────────────────────────────────────────────

func (h *LRDocHandlers) webListData(ctx context.Context, tenantID string, kind lrdoc.Kind, f lrdoc.Filter) (map[string]interface{}, error) {
	f.Limit = 100
	extra := map[string]interface{}{
		"Kind": kind, "KindStr": string(kind), "KindSlug": docKindSlug(kind), "TypeLabel": docKindLabel(kind),
		"StatusFilter": f.Status, "BookingFilter": f.BookingID, "TripFilter": f.TripID, "CanWrite": true,
	}
	switch kind {
	case lrdoc.KindLR:
		docs, total, err := h.service().ListLRs(ctx, tenantID, f)
		if err != nil {
			return nil, err
		}
		extra["Docs"], extra["Total"], extra["Rows"] = docs, total, h.rows(kind, docs)
		extra["IssuedLRs"], _, _ = h.service().ListLRs(ctx, tenantID, lrdoc.Filter{Status: lrdoc.LRStatusIssued, Limit: 100})
	case lrdoc.KindHireSlip:
		docs, total, err := h.service().ListHireSlips(ctx, tenantID, f)
		if err != nil {
			return nil, err
		}
		extra["Docs"], extra["Total"], extra["Rows"] = docs, total, h.rows(kind, docs)
	case lrdoc.KindLoadingChallan:
		docs, total, err := h.service().ListLoadingChallans(ctx, tenantID, f)
		if err != nil {
			return nil, err
		}
		extra["Docs"], extra["Total"], extra["Rows"] = docs, total, h.rows(kind, docs)
		extra["IssuedLRs"], _, _ = h.service().ListLRs(ctx, tenantID, lrdoc.Filter{Status: lrdoc.LRStatusIssued, Limit: 100})
	case lrdoc.KindArrival:
		docs, total, err := h.service().ListArrivals(ctx, tenantID, f)
		if err != nil {
			return nil, err
		}
		extra["Docs"], extra["Total"], extra["Rows"] = docs, total, h.rows(kind, docs)
	}
	return extra, nil
}

// WebList renders the per-type list + create form.
func (h *LRDocHandlers) WebList(w http.ResponseWriter, r *http.Request) {
	kind, ok := h.parseKind(w, r)
	if !ok {
		return
	}
	user, _ := h.getUserFromContext(r)
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	q := r.URL.Query()
	extra, err := h.webListData(r.Context(), tenantID, kind, lrdoc.Filter{
		Status:    strings.ToUpper(strings.TrimSpace(q.Get("status"))),
		BookingID: q.Get("booking_id"), TripID: q.Get("trip_id"), VehicleID: q.Get("vehicle_id"),
	})
	if err != nil {
		h.renderError(w, http.StatusInternalServerError, "Failed to load documents", err.Error(), user)
		return
	}
	extra["Error"] = r.URL.Query().Get("error")
	extra["Success"] = r.URL.Query().Get("ok")
	h.renderPage(w, r, "transport_documents.html", PageData{Title: docKindLabel(kind), User: user, Extra: extra})
}

// WebNew renders the list page with the create form in view.
func (h *LRDocHandlers) WebNew(w http.ResponseWriter, r *http.Request) {
	h.WebList(w, r)
}

func (h *LRDocHandlers) redirectDoc(w http.ResponseWriter, r *http.Request, kind lrdoc.Kind, id, key, msg string) {
	path := "/documents/" + url.PathEscape(docKindSlug(kind))
	if id != "" {
		path += "/" + url.PathEscape(id)
	}
	if msg != "" {
		path += "?" + url.QueryEscape(key) + "=" + url.QueryEscape(msg)
	}
	http.Redirect(w, r, path, http.StatusSeeOther)
}

func parseTimeField(r *http.Request, name string) *time.Time {
	raw := strings.TrimSpace(r.PostFormValue(name))
	if raw == "" {
		return nil
	}
	for _, layout := range []string{"2006-01-02T15:04", "2006-01-02 15:04", "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, raw, time.Local); err == nil {
			return &t
		}
	}
	return nil
}

// WebCreate dispatches the type-specific form to the service.
func (h *LRDocHandlers) WebCreate(w http.ResponseWriter, r *http.Request) {
	kind, ok := h.parseKind(w, r)
	if !ok {
		return
	}
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	var id string
	var err error
	switch kind {
	case lrdoc.KindLR:
		in := lrdoc.CreateLRInput{
			BookingID: r.PostFormValue("booking_id"), ConsignorName: r.PostFormValue("consignor_name"),
			ConsignorGSTIN: r.PostFormValue("consignor_gstin"), ConsignorAddress: r.PostFormValue("consignor_address"),
			ConsigneeName: r.PostFormValue("consignee_name"), ConsigneeGSTIN: r.PostFormValue("consignee_gstin"),
			ConsigneeAddress: r.PostFormValue("consignee_address"), MaterialCode: r.PostFormValue("material_code"),
			MaterialDescription: r.PostFormValue("material_description"), FreightPaidBy: r.PostFormValue("freight_paid_by"),
			EWayBillNumber: r.PostFormValue("eway_bill_number"), InvoiceNumber: r.PostFormValue("invoice_number"),
			VehicleID: r.PostFormValue("vehicle_id"), DriverID: r.PostFormValue("driver_id"), Remarks: r.PostFormValue("remarks"),
		}
		in.Packages, _ = strconv.Atoi(r.PostFormValue("packages"))
		if v, e := parseFloatField(r, "weight_kg"); e == nil && v != nil {
			in.WeightKg = *v
		}
		if v, e := parseFloatField(r, "declared_value"); e == nil && v != nil {
			in.DeclaredValue = *v
		}
		if v, e := parseFloatField(r, "freight_amount"); e == nil && v != nil {
			in.FreightAmount = *v
		}
		var doc *lrdoc.LR
		doc, err = h.service().CreateLR(r.Context(), tenantID, in, h.actor(r))
		if doc != nil {
			id = doc.ID
		}
	case lrdoc.KindHireSlip:
		in := lrdoc.CreateHireSlipInput{
			TripID: r.PostFormValue("trip_id"), VehicleID: r.PostFormValue("vehicle_id"),
			BrokerName: r.PostFormValue("broker_name"), BrokerGSTIN: r.PostFormValue("broker_gstin"),
			BrokerContact: r.PostFormValue("broker_contact"), Remarks: r.PostFormValue("remarks"),
		}
		if v, e := parseFloatField(r, "hire_rate"); e == nil && v != nil {
			in.HireRate = *v
		}
		if v, e := parseFloatField(r, "advance_amount"); e == nil && v != nil {
			in.AdvanceAmount = *v
		}
		if v, e := parseFloatField(r, "tds_rate"); e == nil && v != nil {
			in.TDSRate = *v
		}
		var doc *lrdoc.HireSlip
		doc, err = h.service().CreateHireSlip(r.Context(), tenantID, in, h.actor(r))
		if doc != nil {
			id = doc.ID
		}
	case lrdoc.KindLoadingChallan:
		_ = r.ParseForm()
		in := lrdoc.CreateLoadingChallanInput{
			TripID: r.PostFormValue("trip_id"), VehicleID: r.PostFormValue("vehicle_id"),
			DriverID: r.PostFormValue("driver_id"), FacilityID: r.PostFormValue("facility_id"),
			LRIDs: r.Form["lr_ids"], HandedOverTo: r.PostFormValue("handed_over_to"),
			ReceivedBy: r.PostFormValue("received_by"), Remarks: r.PostFormValue("remarks"),
		}
		var doc *lrdoc.LoadingChallan
		doc, err = h.service().CreateLoadingChallan(r.Context(), tenantID, in, h.actor(r))
		if doc != nil {
			id = doc.ID
		}
	case lrdoc.KindArrival:
		in := lrdoc.CreateArrivalInput{
			TripID: r.PostFormValue("trip_id"), VehicleID: r.PostFormValue("vehicle_id"),
			FacilityID: r.PostFormValue("facility_id"), GatePassNumber: r.PostFormValue("gate_pass_number"),
			YardVisitID: r.PostFormValue("yard_visit_id"), ReportedAt: parseTimeField(r, "reported_at"),
			DetentionStartAt: parseTimeField(r, "detention_start_at"), Remarks: r.PostFormValue("remarks"),
		}
		in.ExpectedPackages, _ = strconv.Atoi(r.PostFormValue("expected_packages"))
		in.ReceivedPackages, _ = strconv.Atoi(r.PostFormValue("received_packages"))
		in.DamagedPackages, _ = strconv.Atoi(r.PostFormValue("damaged_packages"))
		var doc *lrdoc.LorryArrival
		doc, err = h.service().CreateArrival(r.Context(), tenantID, in, h.actor(r))
		if doc != nil {
			id = doc.ID
		}
	}
	if err != nil {
		h.redirectDoc(w, r, kind, "", "error", err.Error())
		return
	}
	h.redirectDoc(w, r, kind, id, "ok", "Document created")
}

func (h *LRDocHandlers) getDoc(ctx context.Context, tenantID string, kind lrdoc.Kind, id string) (any, error) {
	switch kind {
	case lrdoc.KindLR:
		return h.service().GetLR(ctx, tenantID, id)
	case lrdoc.KindHireSlip:
		return h.service().GetHireSlip(ctx, tenantID, id)
	case lrdoc.KindLoadingChallan:
		return h.service().GetLoadingChallan(ctx, tenantID, id)
	case lrdoc.KindArrival:
		return h.service().GetArrival(ctx, tenantID, id)
	}
	return nil, lrdoc.ErrInvalid
}

func docStatus(kind lrdoc.Kind, doc any) string {
	switch d := doc.(type) {
	case *lrdoc.LR:
		return d.Status
	case *lrdoc.HireSlip:
		return d.Status
	case *lrdoc.LoadingChallan:
		return d.Status
	case *lrdoc.LorryArrival:
		return d.Status
	}
	return ""
}

func docNumber(doc any) string {
	switch d := doc.(type) {
	case *lrdoc.LR:
		return d.LRNumber
	case *lrdoc.HireSlip:
		return d.HireSlipNumber
	case *lrdoc.LoadingChallan:
		return d.ChallanNumber
	case *lrdoc.LorryArrival:
		return d.ArrivalNumber
	}
	return ""
}

func docCreatedAt(doc any) time.Time {
	switch d := doc.(type) {
	case *lrdoc.LR:
		return d.CreatedAt
	case *lrdoc.HireSlip:
		return d.CreatedAt
	case *lrdoc.LoadingChallan:
		return d.CreatedAt
	case *lrdoc.LorryArrival:
		return d.ReportedAt
	}
	return time.Time{}
}

// WebView renders one document with its actions.
func (h *LRDocHandlers) WebView(w http.ResponseWriter, r *http.Request) {
	kind, ok := h.parseKind(w, r)
	if !ok {
		return
	}
	user, _ := h.getUserFromContext(r)
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	doc, err := h.getDoc(r.Context(), tenantID, kind, chi.URLParam(r, "id"))
	if err != nil {
		h.renderError(w, httpStatusFor(err), "Document not found", err.Error(), user)
		return
	}
	status := docStatus(kind, doc)
	extra := map[string]interface{}{
		"Kind": kind, "KindStr": string(kind), "KindSlug": docKindSlug(kind), "TypeLabel": docKindLabel(kind),
		"Doc": doc, "Number": docNumber(doc), "Status": status,
		"Fields": docFields(kind, doc), "Next": nextStatuses(kind, status),
		"CanLinkTrip": kind == lrdoc.KindLR,
		"CanHandover": kind == lrdoc.KindLoadingChallan && status == lrdoc.ChallanStatusLoaded,
		"Error":       r.URL.Query().Get("error"), "Success": r.URL.Query().Get("ok"),
	}
	if c, isChallan := doc.(*lrdoc.LoadingChallan); isChallan {
		extra["ChallanLRs"] = c.LRs
	}
	h.renderPage(w, r, "transport_document_view.html", PageData{Title: docNumber(doc), User: user, Extra: extra})
}

// WebPrint renders the print view (browser print / save as PDF).
func (h *LRDocHandlers) WebPrint(w http.ResponseWriter, r *http.Request) {
	kind, ok := h.parseKind(w, r)
	if !ok {
		return
	}
	user, _ := h.getUserFromContext(r)
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	doc, err := h.getDoc(r.Context(), tenantID, kind, chi.URLParam(r, "id"))
	if err != nil {
		h.renderError(w, httpStatusFor(err), "Document not found", err.Error(), user)
		return
	}
	h.renderPage(w, r, "transport_document_print.html", PageData{
		Title: "Print " + docNumber(doc), User: user, NoIndex: true,
		Extra: map[string]interface{}{
			"Kind": kind, "KindStr": string(kind), "TypeLabel": docKindLabel(kind), "Doc": doc,
			"Number": docNumber(doc), "Status": docStatus(kind, doc),
			"Fields": docFields(kind, doc), "Date": docCreatedAt(doc).Format("02 Jan 2006 15:04"),
		},
	})
}

func (h *LRDocHandlers) pdfData(kind lrdoc.Kind, doc any, company string) pdf.TransportDocPDFData {
	d := pdf.TransportDocPDFData{
		Title: docKindLabel(kind), CompanyName: company, DocumentNumber: docNumber(doc),
		DocumentDate: docCreatedAt(doc), Status: docStatus(kind, doc),
	}
	for _, f := range docFields(kind, doc) {
		if strings.TrimSpace(f.Value) != "" {
			d.Fields = append(d.Fields, pdf.TransportDocPDFField{Label: f.Label + ":", Value: f.Value})
		}
	}
	switch x := doc.(type) {
	case *lrdoc.LR:
		d.Items = []pdf.TransportDocPDFItem{{Description: x.MaterialDescription, Packages: x.Packages, WeightKg: x.WeightKg, Amount: x.FreightAmount}}
		d.Totals = []pdf.TransportDocPDFField{{Label: "Freight:", Value: money(x.FreightAmount)}}
		d.Notes = []string{x.Remarks}
		d.Signatures = []string{"Consignor", "Driver", "Consignee"}
	case *lrdoc.HireSlip:
		d.Totals = []pdf.TransportDocPDFField{
			{Label: "Hire Rate:", Value: money(x.HireRate)},
			{Label: "Advance:", Value: money(x.AdvanceAmount)},
			{Label: "TDS:", Value: money(x.TDSAmount)},
			{Label: "Balance:", Value: money(x.BalanceAmount)},
		}
		d.Notes = []string{x.Remarks}
		d.Signatures = []string{"Broker", "Authorised Signatory"}
	case *lrdoc.LoadingChallan:
		for _, lr := range x.LRs {
			d.Items = append(d.Items, pdf.TransportDocPDFItem{Description: lr.LRNumber + " " + lr.MaterialDescription, Packages: lr.Packages, WeightKg: lr.WeightKg, Amount: lr.FreightAmount})
		}
		d.Totals = []pdf.TransportDocPDFField{
			{Label: "Packages:", Value: strconv.Itoa(x.TotalPackages)},
			{Label: "Weight kg:", Value: fmt.Sprintf("%.2f", x.TotalWeightKg)},
		}
		d.Notes = []string{x.Remarks}
		d.Signatures = []string{"Loader", "Driver", "Receiver"}
	case *lrdoc.LorryArrival:
		d.Totals = []pdf.TransportDocPDFField{
			{Label: "Expected:", Value: strconv.Itoa(x.ExpectedPackages)},
			{Label: "Received:", Value: strconv.Itoa(x.ReceivedPackages)},
			{Label: "Shortage:", Value: strconv.Itoa(x.ShortagePackages)},
			{Label: "Damaged:", Value: strconv.Itoa(x.DamagedPackages)},
		}
		d.Notes = []string{x.Remarks}
		d.Signatures = []string{"Driver", "Gate Officer", "Warehouse"}
	}
	return d
}

func (h *LRDocHandlers) companyName(r *http.Request) string {
	return "Avandab Logistics"
}

func (h *LRDocHandlers) writePDF(w http.ResponseWriter, r *http.Request, kind lrdoc.Kind, doc any) {
	data := h.pdfData(kind, doc, h.companyName(r))
	raw, err := pdf.GenerateTransportDocPDF(data)
	if err != nil {
		docError(w, http.StatusInternalServerError, "Failed to generate PDF: "+err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.pdf"`, safeDocFilename(docNumber(doc))))
	w.Header().Set("Content-Length", strconv.Itoa(len(raw)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw) //nolint:gosec // G705: PDF served as application/pdf, never HTML
}

func safeDocFilename(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "document"
	}
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	return b.String()
}

// WebPDF streams the PDF for one document.
func (h *LRDocHandlers) WebPDF(w http.ResponseWriter, r *http.Request) {
	kind, ok := h.parseKind(w, r)
	if !ok {
		return
	}
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	doc, err := h.getDoc(r.Context(), tenantID, kind, chi.URLParam(r, "id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	h.writePDF(w, r, kind, doc)
}

// WebTransition applies a lifecycle move from the detail page.
func (h *LRDocHandlers) WebTransition(w http.ResponseWriter, r *http.Request) {
	kind, ok := h.parseKind(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	to := r.PostFormValue("status")
	if _, err := h.service().Transition(r.Context(), tenantID, kind, id, to); err != nil {
		h.redirectDoc(w, r, kind, id, "error", err.Error())
		return
	}
	h.redirectDoc(w, r, kind, id, "ok", "Status updated to "+strings.ToUpper(to))
}

// WebLinkTrip attaches an LR to a trip.
func (h *LRDocHandlers) WebLinkTrip(w http.ResponseWriter, r *http.Request) {
	kind, ok := h.parseKind(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	if err := h.service().LinkLRTrip(r.Context(), tenantID, id, r.PostFormValue("trip_id"), h.actor(r)); err != nil {
		h.redirectDoc(w, r, kind, id, "error", err.Error())
		return
	}
	h.redirectDoc(w, r, kind, id, "ok", "LR linked to trip")
}

// WebHandover records the challan handover.
func (h *LRDocHandlers) WebHandover(w http.ResponseWriter, r *http.Request) {
	kind, ok := h.parseKind(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	if _, err := h.service().HandoverChallan(r.Context(), tenantID, id, r.PostFormValue("handed_over_to"), r.PostFormValue("received_by")); err != nil {
		h.redirectDoc(w, r, kind, id, "error", err.Error())
		return
	}
	h.redirectDoc(w, r, kind, id, "ok", "Challan handed over")
}

// ── JSON API ─────────────────────────────────────────────────────────────

func docJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func docError(w http.ResponseWriter, code int, msg string) {
	docJSON(w, code, map[string]string{"error": msg})
}

func httpStatusFor(err error) int {
	switch {
	case errors.Is(err, lrdoc.ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, lrdoc.ErrInvalid):
		return http.StatusBadRequest
	case errors.Is(err, lrdoc.ErrLifecycle), errors.Is(err, lrdoc.ErrConflict):
		return http.StatusConflict
	default:
		return http.StatusInternalServerError
	}
}

func docFail(w http.ResponseWriter, err error) { docError(w, httpStatusFor(err), err.Error()) }

func (h *LRDocHandlers) apiTenant(w http.ResponseWriter, r *http.Request) (string, bool) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	if strings.TrimSpace(tenantID) == "" {
		docError(w, http.StatusUnauthorized, "missing tenant context")
		return "", false
	}
	return tenantID, true
}

// APIList lists one document type with status/booking/trip/vehicle filters.
func (h *LRDocHandlers) APIList(w http.ResponseWriter, r *http.Request) {
	kind, ok := h.parseKind(w, r)
	if !ok {
		return
	}
	tenantID, ok := h.apiTenant(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	f := lrdoc.Filter{
		Status:    strings.ToUpper(strings.TrimSpace(q.Get("status"))),
		BookingID: q.Get("booking_id"), TripID: q.Get("trip_id"), VehicleID: q.Get("vehicle_id"),
	}
	f.Limit, _ = strconv.Atoi(q.Get("limit"))
	f.Offset, _ = strconv.Atoi(q.Get("offset"))
	switch kind {
	case lrdoc.KindLR:
		list, total, err := h.service().ListLRs(r.Context(), tenantID, f)
		if err != nil {
			docFail(w, err)
			return
		}
		docJSON(w, http.StatusOK, map[string]any{"lrs": list, "total": total})
	case lrdoc.KindHireSlip:
		list, total, err := h.service().ListHireSlips(r.Context(), tenantID, f)
		if err != nil {
			docFail(w, err)
			return
		}
		docJSON(w, http.StatusOK, map[string]any{"hire_slips": list, "total": total})
	case lrdoc.KindLoadingChallan:
		list, total, err := h.service().ListLoadingChallans(r.Context(), tenantID, f)
		if err != nil {
			docFail(w, err)
			return
		}
		docJSON(w, http.StatusOK, map[string]any{"loading_challans": list, "total": total})
	case lrdoc.KindArrival:
		list, total, err := h.service().ListArrivals(r.Context(), tenantID, f)
		if err != nil {
			docFail(w, err)
			return
		}
		docJSON(w, http.StatusOK, map[string]any{"arrivals": list, "total": total})
	}
}

// APICreate decodes the type-specific payload and creates the document.
func (h *LRDocHandlers) APICreate(w http.ResponseWriter, r *http.Request) {
	kind, ok := h.parseKind(w, r)
	if !ok {
		return
	}
	tenantID, ok := h.apiTenant(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	switch kind {
	case lrdoc.KindLR:
		var in lrdoc.CreateLRInput
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			docError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
			return
		}
		doc, err := h.service().CreateLR(ctx, tenantID, in, h.actor(r))
		if err != nil {
			docFail(w, err)
			return
		}
		docJSON(w, http.StatusCreated, map[string]any{"lr": doc})
	case lrdoc.KindHireSlip:
		var in lrdoc.CreateHireSlipInput
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			docError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
			return
		}
		doc, err := h.service().CreateHireSlip(ctx, tenantID, in, h.actor(r))
		if err != nil {
			docFail(w, err)
			return
		}
		docJSON(w, http.StatusCreated, map[string]any{"hire_slip": doc})
	case lrdoc.KindLoadingChallan:
		var in lrdoc.CreateLoadingChallanInput
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			docError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
			return
		}
		doc, err := h.service().CreateLoadingChallan(ctx, tenantID, in, h.actor(r))
		if err != nil {
			docFail(w, err)
			return
		}
		docJSON(w, http.StatusCreated, map[string]any{"loading_challan": doc})
	case lrdoc.KindArrival:
		var in lrdoc.CreateArrivalInput
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			docError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
			return
		}
		doc, err := h.service().CreateArrival(ctx, tenantID, in, h.actor(r))
		if err != nil {
			docFail(w, err)
			return
		}
		docJSON(w, http.StatusCreated, map[string]any{"arrival": doc})
	}
}

// APIGet fetches one tenant-scoped document (cross-tenant ids are 404).
func (h *LRDocHandlers) APIGet(w http.ResponseWriter, r *http.Request) {
	kind, ok := h.parseKind(w, r)
	if !ok {
		return
	}
	tenantID, ok := h.apiTenant(w, r)
	if !ok {
		return
	}
	doc, err := h.getDoc(r.Context(), tenantID, kind, chi.URLParam(r, "id"))
	if err != nil {
		docFail(w, err)
		return
	}
	docJSON(w, http.StatusOK, map[string]any{"document": doc})
}

// APIPDF streams the document PDF.
func (h *LRDocHandlers) APIPDF(w http.ResponseWriter, r *http.Request) {
	kind, ok := h.parseKind(w, r)
	if !ok {
		return
	}
	tenantID, ok := h.apiTenant(w, r)
	if !ok {
		return
	}
	doc, err := h.getDoc(r.Context(), tenantID, kind, chi.URLParam(r, "id"))
	if err != nil {
		docFail(w, err)
		return
	}
	h.writePDF(w, r, kind, doc)
}

// APITransition applies the lifecycle guard.
func (h *LRDocHandlers) APITransition(w http.ResponseWriter, r *http.Request) {
	kind, ok := h.parseKind(w, r)
	if !ok {
		return
	}
	tenantID, ok := h.apiTenant(w, r)
	if !ok {
		return
	}
	var in struct {
		Status string `json:"status"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		docError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return
	}
	status, err := h.service().Transition(r.Context(), tenantID, kind, chi.URLParam(r, "id"), in.Status)
	if err != nil {
		docFail(w, err)
		return
	}
	docJSON(w, http.StatusOK, map[string]any{"status": status})
}

// APILinkTrip attaches an LR to a trip.
func (h *LRDocHandlers) APILinkTrip(w http.ResponseWriter, r *http.Request) {
	kind, ok := h.parseKind(w, r)
	if !ok {
		return
	}
	if kind != lrdoc.KindLR {
		docError(w, http.StatusBadRequest, "only LR documents link to trips")
		return
	}
	tenantID, ok := h.apiTenant(w, r)
	if !ok {
		return
	}
	var in struct {
		TripID string `json:"trip_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		docError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return
	}
	if err := h.service().LinkLRTrip(r.Context(), tenantID, chi.URLParam(r, "id"), in.TripID, h.actor(r)); err != nil {
		docFail(w, err)
		return
	}
	docJSON(w, http.StatusOK, map[string]any{"linked": true})
}

// APIHandover closes the loading challan's physical handover.
func (h *LRDocHandlers) APIHandover(w http.ResponseWriter, r *http.Request) {
	kind, ok := h.parseKind(w, r)
	if !ok {
		return
	}
	if kind != lrdoc.KindLoadingChallan {
		docError(w, http.StatusBadRequest, "only loading challans support handover")
		return
	}
	tenantID, ok := h.apiTenant(w, r)
	if !ok {
		return
	}
	var in struct {
		HandedOverTo string `json:"handed_over_to"`
		ReceivedBy   string `json:"received_by"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		docError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return
	}
	doc, err := h.service().HandoverChallan(r.Context(), tenantID, chi.URLParam(r, "id"), in.HandedOverTo, in.ReceivedBy)
	if err != nil {
		docFail(w, err)
		return
	}
	docJSON(w, http.StatusOK, map[string]any{"loading_challan": doc})
}

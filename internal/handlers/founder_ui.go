package handlers

import (
	"net/http"
	"time"

	experimentapp "transport-app/internal/experiments"
	founderapp "transport-app/internal/founder"
	pnlapp "transport-app/internal/pnl"
	"transport-app/internal/service"
)

// DashboardPage renders the founder dashboard web page (Spec 16 §8).
func (h *FounderHandlers) DashboardPage(w http.ResponseWriter, r *http.Request) {
	tenantID := h.tenantID(r)
	session, _ := h.getUserFromContext(r)

	unackCount, _ := founderapp.NewSignalQueries(h.DB).CountUnacknowledged(r.Context(), tenantID)
	recentSignals, _, _ := founderapp.NewSignalQueries(h.DB).ListSignals(r.Context(), tenantID, founderapp.SignalFilters{
		UnacknowledgedOnly: true,
		Limit:              5,
	})
	activeExperiments, _ := experimentapp.NewQueries(h.DB).CountByStatus(r.Context(), tenantID, experimentapp.ExperimentStatusRunning)
	openAlerts, _ := h.App.Services.OpsAlerts.CountByStatus(r.Context(), tenantID, service.OpsAlertStatusOpen)
	latestPNL, _ := pnlapp.NewSnapshotQueries(h.DB).Latest(r.Context(), tenantID)

	h.renderPage(w, r, "founder_dashboard.html", PageData{
		Title: "Founder Dashboard",
		User:  session,
		Extra: map[string]interface{}{
			"UnacknowledgedSignals": unackCount,
			"RecentSignals":         recentSignals,
			"ActiveExperiments":     activeExperiments,
			"OpenOpsAlerts":         openAlerts,
			"LatestPNL":             latestPNL,
		},
	})
}

// OpsAlertsPage renders the ops alerts list web page (Spec 16 §4).
func (h *FounderHandlers) OpsAlertsPage(w http.ResponseWriter, r *http.Request) {
	tenantID := h.tenantID(r)
	session, _ := h.getUserFromContext(r)

	// ?status= drives the filter_bar status chips ("" = all).
	status := r.URL.Query().Get("status")
	alerts, _, _ := h.App.Services.OpsAlerts.ListAlerts(r.Context(), tenantID, service.OpsAlertFilters{Status: status, Limit: 50})

	h.renderPage(w, r, "ops_alerts_list.html", PageData{
		Title: "Ops Alerts",
		User:  session,
		Extra: map[string]interface{}{
			"Alerts":       alerts,
			"StatusFilter": status,
		},
	})
}

// PNLDashboardPage renders the PNL dashboard web page (Spec 16 §2).
func (h *FounderHandlers) PNLDashboardPage(w http.ResponseWriter, r *http.Request) {
	tenantID := h.tenantID(r)
	session, _ := h.getUserFromContext(r)

	from := r.URL.Query().Get("from")
	to := r.URL.Query().Get("to")
	if from == "" {
		from = time.Now().AddDate(0, 0, -30).Format("2006-01-02")
	}
	if to == "" {
		to = time.Now().Format("2006-01-02")
	}

	fromTime, _ := time.Parse("2006-01-02", from)
	toTime, _ := time.Parse("2006-01-02", to)
	snapshots, _ := pnlapp.NewSnapshotQueries(h.DB).Range(r.Context(), tenantID, fromTime, toTime)

	// ?tab= switches the P&L view between daily snapshots, route rollups and
	// vehicle rollups. Rollups are read from the materialized table (indexed)
	// and refreshed through POST /api/v1/pnl/rollups/refresh.
	tab := r.URL.Query().Get("tab")
	if tab != "route" && tab != "vehicle" {
		tab = "daily"
	}
	rollups := pnlapp.NewRollupService(h.DB)
	routeRollups, _ := rollups.Totals(r.Context(), tenantID, pnlapp.DimensionRoute, fromTime, toTime)
	vehicleRollups, _ := rollups.Totals(r.Context(), tenantID, pnlapp.DimensionVehicle, fromTime, toTime)
	summary, _ := rollups.Summary(r.Context(), tenantID, fromTime, toTime)
	savedReports, _ := pnlapp.NewAIService(h.DB, rollups).List(r.Context(), tenantID, "", 10, 0)

	h.renderPage(w, r, "pnl_dashboard.html", PageData{
		Title: "Profit & Loss",
		User:  session,
		Extra: map[string]interface{}{
			"Snapshots":      snapshots,
			"From":           from,
			"To":             to,
			"Tab":            tab,
			"RouteRollups":   routeRollups,
			"VehicleRollups": vehicleRollups,
			"Summary":        summary,
			"AIReports":      savedReports,
		},
	})
}

// ExperimentsPage renders the experiments list web page (Spec 16 §5).
func (h *FounderHandlers) ExperimentsPage(w http.ResponseWriter, r *http.Request) {
	tenantID := h.tenantID(r)
	session, _ := h.getUserFromContext(r)

	// ?status= drives the filter_bar status chips ("" = all).
	status := r.URL.Query().Get("status")
	experiments, _ := experimentapp.NewQueries(h.DB).ListExperiments(r.Context(), tenantID, status)

	h.renderPage(w, r, "experiments_list.html", PageData{
		Title: "A/B Experiments",
		User:  session,
		Extra: map[string]interface{}{
			"Experiments":  experiments,
			"StatusFilter": status,
		},
	})
}

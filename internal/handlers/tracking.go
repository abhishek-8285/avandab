package handlers

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"transport-app/internal/config"
	"transport-app/internal/middleware"
	"transport-app/internal/shared"
	"transport-app/internal/simtracking"
)

// TrackingHandlers powers the live fleet map page (Spec 04 §1.3, §7).
// Any authenticated user may view it; no permission gate (per spec).
type TrackingHandlers struct {
	*App
}

// Page renders the Leaflet tracking page. Map configuration is injected so
// the template can pick the tile provider / fallback / poll cadence without
// another round trip.
func (h *TrackingHandlers) Page(w http.ResponseWriter, r *http.Request) {
	session, _ := h.getUserFromContext(r)
	cfg := h.Config
	if cfg == nil {
		cfg = &config.Config{LiveMap: config.LiveMapConfig{
			MapTileProvider: "google",
			MapGoogleStyle:  "m",
			MapGL:           "IN",
			MapOSMURL:       "https://{s}.tile.openstreetmap.org/{z}/{x}/{y}.png",
			MapPollSec:      10,
		}}
	}
	h.renderPage(w, r, "tracking.html", PageData{
		Title: "Live Tracking",
		User:  session,
		Extra: func() map[string]interface{} {
			extra := map[string]interface{}{
				"MapAssets": true,
				// SIM fallback markers carry a low-accuracy badge; count them so
				// the badge only appears when the tenant actually has LBS data.
				"SimFallbackCount": h.simFallbackCount(r),
				"MapConfig": map[string]interface{}{
					"Provider":    cfg.LiveMap.MapTileProvider,
					"GoogleStyle": cfg.LiveMap.MapGoogleStyle,
					"GL":          cfg.LiveMap.MapGL,
					"OSMUrl":      cfg.LiveMap.MapOSMURL,
					"PollSec":     cfg.LiveMap.MapPollSec,
				},
				"LiveEndpoint": "/api/v1/telemetry/live",
			}
			// Auto-geofence review + unknown-POI dwell, gated by geofences:read.
			h.addInsightData(r, extra)
			return extra
		}(),
	})
}

// simFallbackCount counts vehicles with a SIM fallback position. Best effort:
// a database hiccup must not take the live map down.
func (h *TrackingHandlers) simFallbackCount(r *http.Request) int {
	tid := string(shared.TenantIDFromContext(r.Context()))
	if tid == "" || h.DB == nil {
		return 0
	}
	n, err := simtracking.NewSQLRepository(h.DB).CountLatestByTenant(r.Context(), tid)
	if err != nil {
		return 0
	}
	return n
}

// Routes mounts the tracking page inside the protected web group. The insight
// actions reuse the geofence permissions of the CRUD UI.
func (h *TrackingHandlers) Routes(r chi.Router) {
	r.Get("/", h.Page)
	r.With(middleware.ResourcePermission(h.AuthSrv, "geofences", "create")).Post("/suggestions/generate", h.GenerateSuggestions)
	r.With(middleware.ResourcePermission(h.AuthSrv, "geofences", "update")).Post("/suggestions/{id}/approve", h.ApproveSuggestion)
	r.With(middleware.ResourcePermission(h.AuthSrv, "geofences", "update")).Post("/suggestions/{id}/reject", h.RejectSuggestion)
}

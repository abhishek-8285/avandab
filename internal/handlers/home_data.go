package handlers

// homeData builds the data map for home.html so the cached and fallback
// render paths can never drift apart.
func (a *App) homeData(lang string) map[string]interface{} {
	return map[string]interface{}{
		"Version":        AppVersion,
		"Title":          "Modern Fleet & Logistics Operations",
		"SEODescription": "Avandab replaces WhatsApp, spreadsheets and calls with one live cockpit — dispatch, track, e-POD, GST invoice and payments for Indian fleets.",
		"CanonicalPath":  "/",
		"Lang":           lang,
		"NoIndex":        false,
		"OGType":         "website",
		"PWAEnabled":     a.Config != nil && a.Config.PWAEnabled,
		"Testimonials":   landingTestimonials(),
	}
}

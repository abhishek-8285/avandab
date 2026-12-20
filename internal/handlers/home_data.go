package handlers

import "transport-app/internal/i18n"

// homeData builds the data map for home.html so the cached and fallback
// render paths can never drift apart.
func (a *App) homeData(lang string) map[string]interface{} {
	return map[string]interface{}{
		"Version":        AppVersion,
		"Title":          i18n.T(lang, "home.title"),
		"SEODescription": i18n.T(lang, "home.meta_desc"),
		"CanonicalPath":  "/",
		"Lang":           lang,
		"NoIndex":        false,
		"OGType":         "website",
		"PWAEnabled":     a.Config != nil && a.Config.PWAEnabled,
		"Testimonials":   landingTestimonials(),
	}
}

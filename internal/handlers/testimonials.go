package handlers

import (
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Testimonial is a real customer statement shown on the landing page.
// Only verified quotes belong here — no invented social proof. When the file
// is missing or empty the section is not rendered at all, so the page can
// never show a blank or fabricated testimonial.
type Testimonial struct {
	Quote   string `json:"quote"`
	Name    string `json:"name"`
	Role    string `json:"role"`
	Company string `json:"company"`
	// Sample marks entries in config/testimonials.example.json. They are never
	// rendered, so copying the example file cannot publish invented quotes.
	Sample bool `json:"sample,omitempty"`
}

// testimonialsCacheTTL matches the deployment runbook: the file is re-read at
// most every 15 minutes, so publishing a quote needs no process restart.
const testimonialsCacheTTL = 15 * time.Minute

var (
	testimonialsMu   sync.Mutex
	testimonialsList []Testimonial
	testimonialsAt   time.Time
)

// landingTestimonials loads config/testimonials.json with a 15-minute TTL.
func landingTestimonials() []Testimonial {
	testimonialsMu.Lock()
	defer testimonialsMu.Unlock()

	if !testimonialsAt.IsZero() && time.Since(testimonialsAt) < testimonialsCacheTTL {
		return testimonialsList
	}
	testimonialsAt = time.Now()
	testimonialsList = nil

	path := os.Getenv("TESTIMONIALS_PATH")
	if path == "" {
		path = "config/testimonials.json"
	}
	// Operator configuration, not request input: clean it so a misconfigured
	// value cannot wander, and keep the read outside any user-controlled path.
	path = filepath.Clean(path)
	raw, err := os.ReadFile(path) // #nosec G703 -- path is operator config (env/default), never user input
	if err != nil {
		return nil // absent file is the normal "no testimonials yet" case
	}
	testimonialsList = parseTestimonials(raw)
	if len(testimonialsList) == 0 && len(raw) > 0 {
		slog.Warn("testimonials: file present but no complete entries", "path", path)
	}
	return testimonialsList
}

// parseTestimonials drops entries missing a quote or a name so a half-filled
// JSON file cannot render an anonymous card.
func parseTestimonials(raw []byte) []Testimonial {
	var all []Testimonial
	if err := json.Unmarshal(raw, &all); err != nil {
		slog.Error("testimonials: invalid JSON", "error", err)
		return nil
	}
	kept := make([]Testimonial, 0, len(all))
	for _, t := range all {
		if t.Sample {
			continue
		}
		if t.Quote != "" && t.Name != "" {
			kept = append(kept, t)
		}
	}
	return kept
}

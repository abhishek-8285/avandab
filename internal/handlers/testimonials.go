package handlers

import (
	"encoding/json"
	"log/slog"
	"os"
	"sync"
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

var (
	testimonialsOnce sync.Once
	testimonialsList []Testimonial
)

// landingTestimonials loads config/testimonials.json once per process.
func landingTestimonials() []Testimonial {
	testimonialsOnce.Do(func() {
		path := os.Getenv("TESTIMONIALS_PATH")
		if path == "" {
			path = "config/testimonials.json"
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return // absent file is the normal "no testimonials yet" case
		}
		testimonialsList = parseTestimonials(raw)
		if len(testimonialsList) == 0 && len(raw) > 0 {
			slog.Warn("testimonials: file present but no complete entries", "path", path)
		}
	})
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

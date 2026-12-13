package handlers

import (
	"bytes"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParseTestimonials(t *testing.T) {
	t.Run("incomplete entries dropped", func(t *testing.T) {
		got := parseTestimonials([]byte(`[
			{"quote":"Saved 3 hours a day.","name":"Ravi","role":"Owner","company":"Shree Logistics"},
			{"quote":"","name":"No Quote"},
			{"quote":"Missing name","name":""}
		]`))
		require.Len(t, got, 1)
		require.Equal(t, "Ravi", got[0].Name)
		require.Equal(t, "Shree Logistics", got[0].Company)
	})

	t.Run("invalid json yields nothing", func(t *testing.T) {
		require.Nil(t, parseTestimonials([]byte(`{not json`)))
	})

	t.Run("empty array yields nothing", func(t *testing.T) {
		require.Empty(t, parseTestimonials([]byte(`[]`)))
	})

	// Ratchet: the shipped example must stay unrenderable, so a copy-paste of
	// config/testimonials.example.json can never publish invented quotes.
	t.Run("shipped example yields nothing", func(t *testing.T) {
		raw, err := os.ReadFile("../../config/testimonials.example.json")
		require.NoError(t, err)
		require.Empty(t, parseTestimonials(raw))
	})
}

func TestLandingTestimonialsLoadsConfiguredFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "testimonials.json")
	require.NoError(t, os.WriteFile(path, []byte(
		`[{"quote":"Dispatch done before chai.","name":"Ravi","company":"Shree Logistics"}]`), 0o600))

	testimonialsOnce = sync.Once{}
	testimonialsList = nil
	t.Setenv("TESTIMONIALS_PATH", path)
	t.Cleanup(func() {
		testimonialsOnce = sync.Once{}
		testimonialsList = nil
	})

	got := landingTestimonials()
	require.Len(t, got, 1)
	require.Equal(t, "Ravi", got[0].Name)
	require.Equal(t, "Dispatch done before chai.", got[0].Quote)
}

// The landing page must never render the section without real data.
func TestHomeHidesTestimonialsWithoutData(t *testing.T) {
	app, _ := setupZMOTMReportsTestApp(t)
	tmpl := app.Templates.Lookup("home.html")
	require.NotNil(t, tmpl)

	data := app.homeData("en")
	require.Empty(t, data["Testimonials"])

	var buf bytes.Buffer
	require.NoError(t, tmpl.Execute(&buf, data))
	require.NotContains(t, buf.String(), `id="stories"`)
}

// The other half of the ratchet: real data must reach the rendered page.
func TestHomeRendersTestimonialsWithData(t *testing.T) {
	app, _ := setupZMOTMReportsTestApp(t)
	tmpl := app.Templates.Lookup("home.html")
	require.NotNil(t, tmpl)

	data := app.homeData("en")
	data["Testimonials"] = []Testimonial{{
		Quote:   "Dispatch done before chai.",
		Name:    "Ravi Kumar",
		Role:    "Fleet owner",
		Company: "Shree Logistics",
	}}

	var buf bytes.Buffer
	require.NoError(t, tmpl.Execute(&buf, data))
	out := buf.String()
	require.Contains(t, out, `id="stories"`)
	require.Contains(t, out, "Dispatch done before chai.")
	require.Contains(t, out, "Ravi Kumar")
	require.Contains(t, out, "Shree Logistics")
}

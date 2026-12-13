package handlers

import (
	"bytes"
	"os"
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

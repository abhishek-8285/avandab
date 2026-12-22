package handlers

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/calljobs"
)

func TestCallJobs_CreateFromAlertRoute(t *testing.T) {
	app, r := setupCallJobsTestApp(t)
	_, err := app.DB.Exec(`INSERT INTO alerts (id, source, alert_type, severity, status, dedup_key,
		title, message, tenant_id, ack_status, metadata, created_at, updated_at, first_seen_at, last_seen_at)
		VALUES ('al-route', 'telemetry', 'cargo_lock_tamper', 'critical', 'open', 'dk-al-route',
		'Tamper', 'Cargo lock tamper', 'tenant-a', 'open', '{"phone":"+919800000009"}',
		datetime('now'), datetime('now'), datetime('now'), datetime('now'))`)
	require.NoError(t, err)

	form := url.Values{"alert_id": {"al-route"}}
	// reader lacks dispatch:create.
	rec := callJobRequest(r, http.MethodPost, "/call-jobs/from-alert", "tenant-a", "reader-user", form, nil)
	assert.Equal(t, http.StatusForbidden, rec.Code)

	rec = callJobRequest(r, http.MethodPost, "/call-jobs/from-alert", "tenant-a", "writer-user", form, nil)
	assert.Equal(t, http.StatusSeeOther, rec.Code)

	var purpose, phone string
	require.NoError(t, app.DB.QueryRow(`SELECT purpose, recipient_phone FROM call_jobs WHERE alert_id = 'al-route'`).
		Scan(&purpose, &phone))
	assert.Equal(t, "alert_ivr", purpose)
	assert.Equal(t, "+919800000009", phone)

	// Foreign tenant cannot open the alert.
	rec = callJobRequest(r, http.MethodPost, "/call-jobs/from-alert", "tenant-b", "writer-user", form, nil)
	assert.Equal(t, http.StatusNotFound, rec.Code)
}

func TestTwimlResponse_AlertPrompt(t *testing.T) {
	xml := twimlResponse("https://example.test/cb", false, calljobs.PurposeAlertIVR)
	assert.Contains(t, xml, "acknowledge")
	assert.Contains(t, xml, "escalate")
	assert.NotContains(t, xml, "dispatch offer")

	dispatch := twimlResponse("https://example.test/cb", false, calljobs.PurposeDispatchAI)
	assert.Contains(t, dispatch, "dispatch offer")
}

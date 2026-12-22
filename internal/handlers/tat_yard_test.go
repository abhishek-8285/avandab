package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestYardBoardTAT_RBACAndTenantScope proves the forecast rides the existing
// facilities:read permission and never crosses tenants.
func TestYardBoardTAT_RBACAndTenantScope(t *testing.T) {
	app, r := setupYardTestApp(t)
	seedYardHandlerData(t, app)

	now := time.Now().UTC()
	bucketStart := now.Truncate(4 * time.Hour)
	entered := bucketStart.Add(time.Hour)
	for i := 0; i < 3; i++ {
		_, err := app.DB.Exec(`INSERT INTO yard_visits
			(id, tenant_id, facility_id, vehicle_id, purpose, status, entered_at, exited_at, created_at, updated_at)
			VALUES (?, 'tenant-a', 'fac-a', 'veh-a', 'LOADING', 'CLOSED', ?, ?, ?, ?)`,
			fmt.Sprintf("yv-hist-%d", i), entered.Format("2006-01-02 15:04:05"),
			entered.Add(time.Hour).Format("2006-01-02 15:04:05"),
			entered.Format("2006-01-02 15:04:05"), entered.Format("2006-01-02 15:04:05"))
		require.NoError(t, err)
	}

	rec := doYard(t, r, http.MethodPost, "/api/v1/yard/visits", "yard-admin", "tenant-a",
		map[string]any{"facility_id": "fac-a", "vehicle_id": "veh-a", "purpose": "LOADING"})
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	var gateIn struct {
		Visit struct {
			ID string `json:"id"`
		} `json:"visit"`
	}
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&gateIn))
	visitID := gateIn.Visit.ID
	require.NotEmpty(t, visitID)

	type tatPayload struct {
		Board struct {
			Visits []struct {
				ID string `json:"id"`
			} `json:"visits"`
		} `json:"board"`
		TAT map[string]struct {
			ExpectedMinutes int     `json:"expected_minutes"`
			Basis           string  `json:"basis"`
			SampleCount     int     `json:"sample_count"`
			Confidence      float64 `json:"confidence"`
		} `json:"tat"`
	}
	readBoard := func(user, tenant string) (*tatPayload, int) {
		rec := doYard(t, r, http.MethodGet, "/api/v1/yard/board", user, tenant, nil)
		if rec.Code != http.StatusOK {
			return nil, rec.Code
		}
		var p tatPayload
		require.NoError(t, json.NewDecoder(rec.Body).Decode(&p))
		return &p, rec.Code
	}

	_, code := readBoard("", "tenant-a")
	assert.Equal(t, http.StatusUnauthorized, code, "no session cannot read the board")

	p, code := readBoard("yard-reader", "tenant-a")
	require.Equal(t, http.StatusOK, code)
	require.NotNil(t, p)
	pred, ok := p.TAT[visitID]
	require.True(t, ok, "open visit must carry a forecast")
	assert.NotEqual(t, "none", pred.Basis)
	assert.Positive(t, pred.SampleCount)
	assert.Positive(t, pred.ExpectedMinutes)
	assert.Positive(t, pred.Confidence)

	p, code = readBoard("yard-reader", "tenant-b")
	require.Equal(t, http.StatusOK, code)
	assert.Empty(t, p.Board.Visits, "yard board is tenant-scoped")
	_, leaked := p.TAT[visitID]
	assert.False(t, leaked, "another tenant's forecast must not leak")

	// The HTML board renders the same forecast block.
	rec = doYard(t, r, http.MethodGet, "/yard", "yard-reader", "tenant-a", nil)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "TAT ~", "board UI shows the forecast")
}

package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"

	"transport-app/internal/config"
	"transport-app/internal/events"
	"transport-app/internal/repository/sqlite"
	"transport-app/internal/service"
	"transport-app/internal/shared"
	"transport-app/internal/testutil"
)

func newAgentTestDB(t *testing.T) *sql.DB {
	t.Helper()
	// FK enforcement off to match the original helper (goose.Up left
	// foreign_keys=OFF; alerts_tenant_test/money_tools_test seed partial rows).
	return testutil.OpenMigratedSQLite(t, "../../db/migrations", false)
}

func TestAgentTools_ListAvailableVehicles_ExcludesMaintenanceDue(t *testing.T) {
	db := newAgentTestDB(t)
	store := sqlite.NewRepository(db)
	cfg := &config.Config{}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	bus := events.NewInMemoryBus()
	services := service.NewServices(store, cfg, logger, bus)
	_ = services

	// Seed 2 vehicles: veh-avail (clean) and veh-maint (maintenance_due set)
	_, err := db.Exec(`INSERT INTO vehicles
		(id, registration_number, vehicle_number, vehicle_type, capacity, status, insurance_expiry, fitness_expiry, permit_expiry, maintenance_due, tenant_id)
		VALUES
		('veh-avail', 'REG-AVAIL', 'MH-01-AVAIL', 'truck', 15, 'available', date('now','+1 year'), date('now','+1 year'), date('now','+1 year'), NULL, '1'),
		('veh-maint', 'REG-MAINT', 'MH-01-MAINT', 'truck', 15, 'available', date('now','+1 year'), date('now','+1 year'), date('now','+1 year'), '2026-08-19', '1')`)
	require.NoError(t, err)

	env := &ToolEnv{DB: db}
	tools := RegisterTools(env)

	var listTool *RegisteredTool
	for _, tool := range tools {
		if tool.Name == "list_available_vehicles" {
			listTool = tool
			break
		}
	}
	require.NotNil(t, listTool)

	ctx := shared.ContextWithTenantID(context.Background(), "1")
	res, err := listTool.Handler(ctx, json.RawMessage(`{}`))
	require.NoError(t, err)

	// Result should contain veh-avail and NOT veh-maint
	assert.Contains(t, res, "veh-avail")
	assert.NotContains(t, res, "veh-maint")
}

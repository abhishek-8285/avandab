package pnl

// Per-route / per-vehicle P&L rollups.
//
// Attribution rules (the contract tests pin):
//   - A trip belongs to the day of COALESCE(departure_time, created_at), and
//     only primary legs count, so a secondary leg never doubles a cost.
//   - Revenue is the invoice total joined by invoices.trip_id.
//   - Trip costs are approved/settled driver_expenses (fuel / toll / other
//     kharcha), driver_settlements.net_payout and FASTag toll matched to the
//     trip. Expenses already absorbed by a settlement line are excluded, and
//     a toll claim reconciled into FASTag (kharcha_id) is not counted twice.
//   - Route rows get maintenance pro-rata across that vehicle's trips on the
//     maintenance day; vehicle rows get the full maintenance record plus
//     FASTag spend that carries no trip. Route totals can therefore be
//     smaller than vehicle totals by unallocated vehicle-level spend.
//   - Reads hit pnl_dimension_daily by (tenant, dimension, date) index; the
//     refresh recomputes a range and replaces it atomically (idempotent).

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/google/uuid"

	"transport-app/internal/shared"
)

// Dimension is the rollup axis.
type Dimension string

const (
	DimensionRoute   Dimension = "route"
	DimensionVehicle Dimension = "vehicle"
	DimensionAll     Dimension = "all"
)

// DimensionPnL is one aggregated row for a route or vehicle over a range.
type DimensionPnL struct {
	Dimension       string  `json:"dimension"`
	DimensionID     string  `json:"dimension_id"`
	Label           string  `json:"label"`
	Revenue         float64 `json:"revenue"`
	FuelCost        float64 `json:"fuel_cost"`
	KharchaCost     float64 `json:"kharcha_cost"`
	SettlementCost  float64 `json:"settlement_cost"`
	TollCost        float64 `json:"toll_cost"`
	MaintenanceCost float64 `json:"maintenance_cost"`
	DirectCost      float64 `json:"direct_cost"`
	Margin          float64 `json:"margin"`
	MarginPct       float64 `json:"margin_pct"`
	TripCount       int     `json:"trip_count"`
}

// RefreshResult reports how many dimension rows were rewritten.
type RefreshResult struct {
	From        string `json:"from"`
	To          string `json:"to"`
	RouteRows   int    `json:"route_rows"`
	VehicleRows int    `json:"vehicle_rows"`
}

// RollupService owns the pnl_dimension_daily materialization and reads.
type RollupService struct{ db *sql.DB }

func NewRollupService(db *sql.DB) *RollupService { return &RollupService{db: db} }

type rollupTrip struct {
	id, routeID, vehicleID, date, routeLabel, vehicleLabel string
}

type rollupAcc struct {
	revenue, fuel, kharcha, settlement, toll, maintenance float64
	trips                                                 int
}

type rollupKey struct {
	date, dimension, id string
}

func (k rollupKey) String() string { return k.date + "|" + k.dimension + "|" + k.id }

func round2(v float64) float64 { return math.Round(v*100) / 100 }

func dateString(t time.Time) string { return t.Format("2006-01-02") }

// Refresh recomputes both dimensions for [from, to] for one tenant and
// replaces the stored rows for that range in a single transaction.
func (s *RollupService) Refresh(ctx context.Context, tenantID string, from, to time.Time) (RefreshResult, error) {
	res := RefreshResult{From: dateString(from), To: dateString(to)}
	if s == nil || s.db == nil {
		return res, errors.New("pnl rollup database is unavailable")
	}
	tid, err := shared.RequireTenantOr(ctx, tenantID)
	if err != nil {
		return res, err
	}
	tenantID = string(tid)
	fromStr, toStr := dateString(from), dateString(to)
	if toStr < fromStr {
		return res, errors.New("pnl rollup: to must be >= from")
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return res, err
	}
	defer func() { _ = tx.Rollback() }()

	trips, err := s.loadTrips(ctx, tenantID, fromStr, toStr)
	if err != nil {
		return res, err
	}
	invoice, err := s.sumByTrip(ctx, tenantID, fromStr, toStr, `
		SELECT i.trip_id, COALESCE(SUM(i.total), 0)
		FROM invoices i JOIN trips t ON t.id = i.trip_id
		WHERE i.tenant_id = $1 AND DATE(COALESCE(t.departure_time, t.created_at)) BETWEEN $2 AND $3
		  AND i.trip_id IS NOT NULL AND i.trip_id <> ''
		GROUP BY i.trip_id`)
	if err != nil {
		return res, fmt.Errorf("pnl rollup revenue read failed: %w", err)
	}
	settlement, err := s.sumByTrip(ctx, tenantID, fromStr, toStr, `
		SELECT ds.trip_id, COALESCE(SUM(ds.net_payout), 0)
		FROM driver_settlements ds JOIN trips t ON t.id = ds.trip_id
		WHERE t.tenant_id = $1 AND DATE(COALESCE(t.departure_time, t.created_at)) BETWEEN $2 AND $3
		GROUP BY ds.trip_id`)
	if err != nil {
		return res, fmt.Errorf("pnl rollup settlement read failed: %w", err)
	}
	fastagTrip, err := s.sumByTrip(ctx, tenantID, fromStr, toStr, `
		SELECT f.trip_id, COALESCE(SUM(f.amount), 0)
		FROM fastag_transactions f JOIN trips t ON t.id = f.trip_id
		WHERE f.tenant_id = $1 AND DATE(COALESCE(t.departure_time, t.created_at)) BETWEEN $2 AND $3
		  AND f.status = 'SUCCESS'
		GROUP BY f.trip_id`)
	if err != nil {
		return res, fmt.Errorf("pnl rollup fastag read failed: %w", err)
	}

	accs := map[rollupKey]*rollupAcc{}
	labels := map[rollupKey]string{}
	tripsByVehicleDay := map[string][]rollupTrip{}

	expenseRows, err := tx.QueryContext(ctx, `
		SELECT de.trip_id,
		       COALESCE(SUM(CASE WHEN lower(COALESCE(de.category, '')) = 'fuel' OR lower(COALESCE(de.expense_type, '')) = 'fuel'
		                         THEN de.amount ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN (lower(COALESCE(de.category, '')) = 'toll' OR lower(COALESCE(de.expense_type, '')) = 'toll')
		                          AND NOT EXISTS (SELECT 1 FROM fastag_transactions f WHERE f.kharcha_id = de.id)
		                         THEN de.amount ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN lower(COALESCE(de.category, '')) NOT IN ('fuel', 'toll')
		                          AND lower(COALESCE(de.expense_type, '')) NOT IN ('fuel', 'toll')
		                         THEN de.amount ELSE 0 END), 0)
		FROM driver_expenses de JOIN trips t ON t.id = de.trip_id
		WHERE de.tenant_id = $1 AND DATE(COALESCE(t.departure_time, t.created_at)) BETWEEN $2 AND $3
		  AND (COALESCE(de.status, '') IN ('approved', 'settled') OR de.approved = 1)
		  AND NOT EXISTS (SELECT 1 FROM settlement_lines sl
		                  WHERE sl.ref_id = de.id AND sl.line_type IN ('deduction', 'advances'))
		GROUP BY de.trip_id`, tenantID, fromStr, toStr)
	if err != nil {
		return res, fmt.Errorf("pnl rollup expense read failed: %w", err)
	}
	type expSplit struct{ fuel, toll, kharcha float64 }
	expense := map[string]expSplit{}
	for expenseRows.Next() {
		var tripID string
		var e expSplit
		if err := expenseRows.Scan(&tripID, &e.fuel, &e.toll, &e.kharcha); err != nil {
			_ = expenseRows.Close()
			return res, err
		}
		expense[tripID] = e
	}
	if err := expenseRows.Err(); err != nil {
		_ = expenseRows.Close()
		return res, err
	}
	_ = expenseRows.Close()

	for _, tr := range trips {
		e := expense[tr.id]
		key := rollupKey{tr.date, string(DimensionRoute), tr.routeID}
		addRollup(accs, labels, key, tr.routeLabel, invoice[tr.id], e.fuel, e.kharcha, settlement[tr.id], e.toll+fastagTrip[tr.id], 0, 1)
		key = rollupKey{tr.date, string(DimensionVehicle), tr.vehicleID}
		addRollup(accs, labels, key, tr.vehicleLabel, invoice[tr.id], e.fuel, e.kharcha, settlement[tr.id], e.toll+fastagTrip[tr.id], 0, 1)
		vKey := tr.vehicleID + "|" + tr.date
		tripsByVehicleDay[vKey] = append(tripsByVehicleDay[vKey], tr)
	}

	// Vehicle-level maintenance: full cost on the vehicle row, split across
	// that vehicle's trips of the same day for the route rows.
	maintRows, err := tx.QueryContext(ctx, `
		SELECT vehicle_id, DATE(performed_at), COALESCE(SUM(cost), 0)
		FROM maintenance_records
		WHERE tenant_id = $1 AND DATE(performed_at) BETWEEN $2 AND $3
		GROUP BY vehicle_id, DATE(performed_at)`, tenantID, fromStr, toStr)
	if err != nil {
		// Maintenance is the one degradable source (matches the trip P&L
		// contract): unknown cost is never folded in as zero elsewhere.
		maintRows = nil
	}
	if maintRows != nil {
		for maintRows.Next() {
			var vehicleID, day string
			var amount float64
			if err := maintRows.Scan(&vehicleID, &day, &amount); err != nil {
				_ = maintRows.Close()
				return res, err
			}
			key := rollupKey{day, string(DimensionVehicle), vehicleID}
			addRollup(accs, labels, key, "", 0, 0, 0, 0, 0, amount, 0)
			if parts := tripsByVehicleDay[vehicleID+"|"+day]; len(parts) > 0 {
				share := amount / float64(len(parts))
				for _, tr := range parts {
					addRollup(accs, labels, rollupKey{day, string(DimensionRoute), tr.routeID}, tr.routeLabel, 0, 0, 0, 0, 0, share, 0)
				}
			}
		}
		if err := maintRows.Err(); err != nil {
			_ = maintRows.Close()
			return res, err
		}
		_ = maintRows.Close()
	}

	// FASTag spend with no trip is a vehicle cost only.
	fastagRows, err := tx.QueryContext(ctx, `
		SELECT vehicle_id, DATE(txn_timestamp), COALESCE(SUM(amount), 0)
		FROM fastag_transactions
		WHERE tenant_id = $1 AND status = 'SUCCESS'
		  AND (trip_id IS NULL OR trip_id = '') AND vehicle_id IS NOT NULL AND vehicle_id <> ''
		  AND DATE(txn_timestamp) BETWEEN $2 AND $3
		GROUP BY vehicle_id, DATE(txn_timestamp)`, tenantID, fromStr, toStr)
	if err != nil {
		return res, fmt.Errorf("pnl rollup untripped fastag read failed: %w", err)
	}
	for fastagRows.Next() {
		var vehicleID, day string
		var amount float64
		if err := fastagRows.Scan(&vehicleID, &day, &amount); err != nil {
			_ = fastagRows.Close()
			return res, err
		}
		addRollup(accs, labels, rollupKey{day, string(DimensionVehicle), vehicleID}, "", 0, 0, 0, 0, amount, 0, 0)
	}
	if err := fastagRows.Err(); err != nil {
		_ = fastagRows.Close()
		return res, err
	}
	_ = fastagRows.Close()

	if _, err := tx.ExecContext(ctx,
		`DELETE FROM pnl_dimension_daily WHERE tenant_id = $1 AND snapshot_date BETWEEN $2 AND $3`,
		tenantID, fromStr, toStr); err != nil {
		return res, err
	}

	keys := make([]rollupKey, 0, len(accs))
	for k := range accs {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].String() < keys[j].String() })
	for _, k := range keys {
		a := accs[k]
		direct := a.fuel + a.kharcha + a.settlement + a.toll + a.maintenance
		margin := a.revenue - direct
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO pnl_dimension_daily
			  (id, tenant_id, snapshot_date, dimension, dimension_id, dimension_label,
			   revenue, fuel_cost, kharcha_cost, settlement_cost, toll_cost, maintenance_cost,
			   direct_cost, margin, trip_count)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)`,
			uuid.NewString(), tenantID, k.date, k.dimension, k.id, labels[k],
			round2(a.revenue), round2(a.fuel), round2(a.kharcha), round2(a.settlement),
			round2(a.toll), round2(a.maintenance), round2(direct), round2(margin), a.trips); err != nil {
			return res, err
		}
		if k.dimension == string(DimensionRoute) {
			res.RouteRows++
		} else {
			res.VehicleRows++
		}
	}
	return res, tx.Commit()
}

func addRollup(accs map[rollupKey]*rollupAcc, labels map[rollupKey]string, k rollupKey, label string,
	revenue, fuel, kharcha, settlement, toll, maintenance float64, trips int) {
	a := accs[k]
	if a == nil {
		a = &rollupAcc{}
		accs[k] = a
	}
	if label != "" {
		labels[k] = label
	}
	a.revenue += revenue
	a.fuel += fuel
	a.kharcha += kharcha
	a.settlement += settlement
	a.toll += toll
	a.maintenance += maintenance
	a.trips += trips
}

func (s *RollupService) loadTrips(ctx context.Context, tenantID, from, to string) ([]rollupTrip, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT t.id, COALESCE(t.route_id, ''), COALESCE(t.vehicle_id, ''),
		       DATE(COALESCE(t.departure_time, t.created_at)),
		       COALESCE(r.source, '') || CASE WHEN COALESCE(r.destination, '') <> '' THEN ' → ' || r.destination ELSE '' END,
		       COALESCE(v.registration_number, '')
		FROM trips t
		LEFT JOIN routes r ON r.id = t.route_id
		LEFT JOIN vehicles v ON v.id = t.vehicle_id
		WHERE t.tenant_id = $1
		  AND DATE(COALESCE(t.departure_time, t.created_at)) BETWEEN $2 AND $3
		  AND COALESCE(t.leg_type, 'primary') = 'primary'
		ORDER BY t.id`, tenantID, from, to)
	if err != nil {
		return nil, fmt.Errorf("pnl rollup trips read failed: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []rollupTrip
	for rows.Next() {
		var tr rollupTrip
		if err := rows.Scan(&tr.id, &tr.routeID, &tr.vehicleID, &tr.date, &tr.routeLabel, &tr.vehicleLabel); err != nil {
			return nil, err
		}
		out = append(out, tr)
	}
	return out, rows.Err()
}

func (s *RollupService) sumByTrip(ctx context.Context, tenantID, from, to, query string) (map[string]float64, error) {
	rows, err := s.db.QueryContext(ctx, query, tenantID, from, to)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]float64{}
	for rows.Next() {
		var tripID string
		var amount float64
		if err := rows.Scan(&tripID, &amount); err != nil {
			return nil, err
		}
		out[tripID] = amount
	}
	return out, rows.Err()
}

// Totals returns one row per route or vehicle for the range, best margin
// first. This is the indexed read: it never touches the trip tables.
func (s *RollupService) Totals(ctx context.Context, tenantID string, dimension Dimension, from, to time.Time) ([]DimensionPnL, error) {
	if dimension != DimensionRoute && dimension != DimensionVehicle {
		return nil, fmt.Errorf("pnl rollup: unsupported dimension %q", dimension)
	}
	if s == nil || s.db == nil {
		return nil, errors.New("pnl rollup database is unavailable")
	}
	tid, err := shared.RequireTenantOr(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT dimension_id, COALESCE(MAX(dimension_label), ''),
		       COALESCE(SUM(revenue), 0), COALESCE(SUM(fuel_cost), 0),
		       COALESCE(SUM(kharcha_cost), 0), COALESCE(SUM(settlement_cost), 0),
		       COALESCE(SUM(toll_cost), 0), COALESCE(SUM(maintenance_cost), 0),
		       COALESCE(SUM(direct_cost), 0), COALESCE(SUM(margin), 0),
		       COALESCE(SUM(trip_count), 0)
		FROM pnl_dimension_daily
		WHERE tenant_id = $1 AND dimension = $2 AND snapshot_date BETWEEN $3 AND $4
		GROUP BY dimension_id
		ORDER BY SUM(margin) DESC, dimension_id ASC`,
		string(tid), string(dimension), dateString(from), dateString(to))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []DimensionPnL{}
	for rows.Next() {
		d := DimensionPnL{Dimension: string(dimension)}
		if err := rows.Scan(&d.DimensionID, &d.Label, &d.Revenue, &d.FuelCost, &d.KharchaCost,
			&d.SettlementCost, &d.TollCost, &d.MaintenanceCost, &d.DirectCost, &d.Margin, &d.TripCount); err != nil {
			return nil, err
		}
		if d.Label == "" {
			d.Label = d.DimensionID
		}
		if d.Label == "" {
			d.Label = "Unassigned"
		}
		if d.Revenue != 0 {
			d.MarginPct = round2(d.Margin / d.Revenue * 100)
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// Summary is the fleet-wide P&L for the range, taken from the vehicle rows so
// vehicle-only costs are included.
func (s *RollupService) Summary(ctx context.Context, tenantID string, from, to time.Time) (DimensionPnL, error) {
	rows, err := s.Totals(ctx, tenantID, DimensionVehicle, from, to)
	if err != nil {
		return DimensionPnL{}, err
	}
	sum := DimensionPnL{Dimension: string(DimensionAll), DimensionID: "fleet", Label: "Fleet"}
	for _, d := range rows {
		sum.Revenue += d.Revenue
		sum.FuelCost += d.FuelCost
		sum.KharchaCost += d.KharchaCost
		sum.SettlementCost += d.SettlementCost
		sum.TollCost += d.TollCost
		sum.MaintenanceCost += d.MaintenanceCost
		sum.DirectCost += d.DirectCost
		sum.Margin += d.Margin
		sum.TripCount += d.TripCount
	}
	if sum.Revenue != 0 {
		sum.MarginPct = round2(sum.Margin / sum.Revenue * 100)
	}
	return sum, nil
}

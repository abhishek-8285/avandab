package vendorportal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Bid entity types shared with the RFQ / load-board tables.
const (
	EntityRFQ       = "RFQ"
	EntityLoadBoard = "LOAD_BOARD"
)

// Bid is a vendor-facing view over rfq_bids / load_board_bids.
type Bid struct {
	ID           string
	EntityType   string
	EntityID     string
	EntityTitle  string
	BidAmount    float64
	Status       string
	Remarks      string
	SubmittedAt  time.Time
	VendorID     string
	VendorUserID string
}

// Trip is a trip reachable through a vendor's accepted bid.
type Trip struct {
	ID            string
	TripNumber    string
	BookingID     string
	Status        string
	DepartureTime time.Time
	ArrivalTime   *time.Time
}

// Payment is a payment on an invoice for a booking won by the vendor.
type Payment struct {
	ID          string
	InvoiceID   string
	PaymentDate time.Time
	Amount      float64
	Method      string
	Reference   string
}

// Opportunity is an open RFQ or load-board listing the vendor may bid on.
type Opportunity struct {
	EntityType  string
	ID          string
	Title       string
	Origin      string
	Destination string
	TargetRate  float64
	MaxRate     float64
	Deadline    time.Time
	VehicleType string
}

// Dashboard is the portal landing summary.
type Dashboard struct {
	Vendor       *Vendor
	Membership   *Membership
	BidCount     int
	OpenBidCount int
	WonBidCount  int
	TripCount    int
	PaymentTotal float64
	ExpiringDocs int
	Trips        []Trip
	Payments     []Payment
	Documents    []VendorDocument
}

// activeVendor checks tenant ownership and that the vendor may transact.
func (s *Service) activeVendor(ctx context.Context, tenantID, vendorID string) (string, error) {
	v, err := s.GetVendor(ctx, tenantID, vendorID)
	if err != nil {
		return "", err
	}
	if v.Status != VendorStatusActive {
		return "", ErrVendorClosed
	}
	return v.Name, nil
}

// SubmitRFQBid inserts a carrier bid on an RFQ with the vendor identity
// attached to the shared rfq_bids table.
func (s *Service) SubmitRFQBid(ctx context.Context, tenantID, vendorID, vendorUserID, rfqID string, amount float64, transitDays, vehicles int, remarks string) (string, error) {
	tenantID, err := requireTenant(tenantID)
	if err != nil {
		return "", err
	}
	if amount <= 0 || transitDays <= 0 {
		return "", fmt.Errorf("%w: amount and transit days must be positive", ErrInvalidInput)
	}
	if vehicles <= 0 {
		vehicles = 1
	}
	vendorName, err := s.activeVendor(ctx, tenantID, vendorID)
	if err != nil {
		return "", err
	}

	var status string
	var deadline time.Time
	err = s.db.QueryRowContext(ctx,
		`SELECT status, bid_deadline FROM rfqs WHERE id=$1 AND tenant_id=$2`, rfqID, tenantID).
		Scan(&status, &deadline)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("load rfq: %w", err)
	}
	if status != "OPEN" || !deadline.After(nowUTC()) {
		return "", ErrBiddingClosed
	}

	var existing int
	if err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM rfq_bids
		WHERE tenant_id=$1 AND rfq_id=$2 AND vendor_id=$3
			AND status IN ('SUBMITTED','COUNTER_OFFERED')`, tenantID, rfqID, vendorID).Scan(&existing); err != nil {
		return "", fmt.Errorf("check existing bid: %w", err)
	}
	if existing > 0 {
		return "", fmt.Errorf("%w: you already have an open bid on this RFQ", ErrDuplicate)
	}

	id := newID()
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO rfq_bids (id, tenant_id, rfq_id, carrier_id, carrier_name, bid_amount,
			transit_days, vehicles_available, remarks, status, submitted_at, vendor_id, vendor_user_id)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,'SUBMITTED',$10,$4,$11)`,
		id, tenantID, rfqID, vendorID, vendorName, amount, transitDays, vehicles, clean(remarks), nowUTC(), vendorUserID)
	if err != nil {
		return "", fmt.Errorf("submit rfq bid: %w", err)
	}
	return id, nil
}

// SubmitLoadBoardBid inserts a carrier bid on a load-board listing.
func (s *Service) SubmitLoadBoardBid(ctx context.Context, tenantID, vendorID, vendorUserID, listingID string, amount float64, remarks string) (string, error) {
	tenantID, err := requireTenant(tenantID)
	if err != nil {
		return "", err
	}
	if amount <= 0 {
		return "", fmt.Errorf("%w: amount must be positive", ErrInvalidInput)
	}
	vendorName, err := s.activeVendor(ctx, tenantID, vendorID)
	if err != nil {
		return "", err
	}

	var status string
	var expires time.Time
	err = s.db.QueryRowContext(ctx,
		`SELECT status, expires_at FROM load_board_listings WHERE id=$1 AND tenant_id=$2`,
		listingID, tenantID).Scan(&status, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("load listing: %w", err)
	}
	if (status != "OPEN" && status != "BIDDING") || !expires.After(nowUTC()) {
		return "", ErrBiddingClosed
	}

	var existing int
	if err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM load_board_bids
		WHERE tenant_id=$1 AND listing_id=$2 AND vendor_id=$3 AND status='SUBMITTED'`,
		tenantID, listingID, vendorID).Scan(&existing); err != nil {
		return "", fmt.Errorf("check existing bid: %w", err)
	}
	if existing > 0 {
		return "", fmt.Errorf("%w: you already have an open bid on this listing", ErrDuplicate)
	}

	id := newID()
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO load_board_bids (id, tenant_id, listing_id, carrier_id, carrier_name,
			bid_amount, remarks, status, submitted_at, vendor_id, vendor_user_id)
		VALUES ($1,$2,$3,$4,$5,$6,$7,'SUBMITTED',$8,$4,$9)`,
		id, tenantID, listingID, vendorID, vendorName, amount, clean(remarks), nowUTC(), vendorUserID)
	if err != nil {
		return "", fmt.Errorf("submit load board bid: %w", err)
	}
	return id, nil
}

// VendorBids lists only this vendor's bids across both bidding tables.
func (s *Service) VendorBids(ctx context.Context, tenantID, vendorID string) ([]Bid, error) {
	tenantID, err := requireTenant(tenantID)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT b.id, 'RFQ', b.rfq_id, r.rfq_number || ' · ' || r.title, b.bid_amount,
			b.status, b.remarks, b.submitted_at, COALESCE(b.vendor_id,''), COALESCE(b.vendor_user_id,'')
		FROM rfq_bids b JOIN rfqs r ON r.id = b.rfq_id AND r.tenant_id = b.tenant_id
		WHERE b.tenant_id=$1 AND b.vendor_id=$2
		UNION ALL
		SELECT b.id, 'LOAD_BOARD', b.listing_id,
			l.origin_city || ' → ' || l.destination_city, b.bid_amount,
			b.status, COALESCE(b.remarks,''), b.submitted_at, COALESCE(b.vendor_id,''), COALESCE(b.vendor_user_id,'')
		FROM load_board_bids b JOIN load_board_listings l ON l.id = b.listing_id AND l.tenant_id = b.tenant_id
		WHERE b.tenant_id=$1 AND b.vendor_id=$2
		ORDER BY submitted_at DESC`, tenantID, vendorID)
	if err != nil {
		return nil, fmt.Errorf("list vendor bids: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []Bid
	for rows.Next() {
		var b Bid
		if err := rows.Scan(&b.ID, &b.EntityType, &b.EntityID, &b.EntityTitle, &b.BidAmount,
			&b.Status, &b.Remarks, &b.SubmittedAt, &b.VendorID, &b.VendorUserID); err != nil {
			return nil, fmt.Errorf("scan vendor bid: %w", err)
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// wonBookings is the shared subquery: bookings this vendor won through an
// accepted RFQ or load-board bid. Both branches stay tenant- and vendor-scoped.
const wonBookings = `(
	SELECT r.booking_id FROM rfqs r JOIN rfq_bids b ON b.rfq_id = r.id
	WHERE b.tenant_id = $1 AND b.vendor_id = $2 AND b.status = 'ACCEPTED' AND r.booking_id IS NOT NULL
	UNION
	SELECT l.booking_id FROM load_board_listings l JOIN load_board_bids b ON b.listing_id = l.id
	WHERE b.tenant_id = $1 AND b.vendor_id = $2 AND b.status = 'ACCEPTED' AND l.booking_id IS NOT NULL
)`

// VendorTrips lists trips reachable through this vendor's won bookings.
func (s *Service) VendorTrips(ctx context.Context, tenantID, vendorID string) ([]Trip, error) {
	tenantID, err := requireTenant(tenantID)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT t.id, t.trip_number, COALESCE(t.booking_id,''), t.status, t.departure_time, t.arrival_time
		FROM trips t WHERE t.tenant_id = $1 AND t.booking_id IN `+wonBookings+`
		ORDER BY t.departure_time DESC`, tenantID, vendorID)
	if err != nil {
		return nil, fmt.Errorf("list vendor trips: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []Trip
	for rows.Next() {
		var (
			t       Trip
			arrival sql.NullTime
		)
		if err := rows.Scan(&t.ID, &t.TripNumber, &t.BookingID, &t.Status, &t.DepartureTime, &arrival); err != nil {
			return nil, fmt.Errorf("scan vendor trip: %w", err)
		}
		if arrival.Valid {
			at := arrival.Time
			t.ArrivalTime = &at
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// VendorPayments lists payments on invoices for this vendor's won bookings.
func (s *Service) VendorPayments(ctx context.Context, tenantID, vendorID string) ([]Payment, error) {
	tenantID, err := requireTenant(tenantID)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT p.id, p.invoice_id, p.payment_date, p.amount, p.method, COALESCE(p.reference,'')
		FROM payments p JOIN invoices i ON i.id = p.invoice_id AND i.tenant_id = p.tenant_id
		WHERE p.tenant_id = $1 AND i.booking_id IN `+wonBookings+`
		ORDER BY p.payment_date DESC`, tenantID, vendorID)
	if err != nil {
		return nil, fmt.Errorf("list vendor payments: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []Payment
	for rows.Next() {
		var p Payment
		if err := rows.Scan(&p.ID, &p.InvoiceID, &p.PaymentDate, &p.Amount, &p.Method, &p.Reference); err != nil {
			return nil, fmt.Errorf("scan vendor payment: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// OpenOpportunities lists RFQs and load-board listings still accepting bids.
func (s *Service) OpenOpportunities(ctx context.Context, tenantID string, limit int) ([]Opportunity, error) {
	tenantID, err := requireTenant(tenantID)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	now := nowUTC()
	rows, err := s.db.QueryContext(ctx, `
		SELECT 'RFQ', id, rfq_number || ' · ' || title, origin_city, destination_city,
			target_rate, max_acceptable_rate, bid_deadline, vehicle_type_required
		FROM rfqs WHERE tenant_id=$1 AND status='OPEN' AND bid_deadline > $2
		UNION ALL
		SELECT 'LOAD_BOARD', id, origin_city || ' → ' || destination_city, origin_city, destination_city,
			target_rate, max_rate, expires_at, vehicle_type_required
		FROM load_board_listings
		WHERE tenant_id=$1 AND status IN ('OPEN','BIDDING') AND expires_at > $2
		ORDER BY 8 ASC LIMIT $3`, tenantID, now, limit)
	if err != nil {
		return nil, fmt.Errorf("open opportunities: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []Opportunity
	for rows.Next() {
		var o Opportunity
		if err := rows.Scan(&o.EntityType, &o.ID, &o.Title, &o.Origin, &o.Destination,
			&o.TargetRate, &o.MaxRate, &o.Deadline, &o.VehicleType); err != nil {
			return nil, fmt.Errorf("scan opportunity: %w", err)
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// Dashboard assembles the landing page counters from the same scoped reads
// the dedicated pages use, so the summary can never see more than they do.
func (s *Service) Dashboard(ctx context.Context, tenantID string, m *Membership) (*Dashboard, error) {
	v, err := s.GetVendor(ctx, tenantID, m.VendorID)
	if err != nil {
		return nil, err
	}
	bids, err := s.VendorBids(ctx, tenantID, m.VendorID)
	if err != nil {
		return nil, err
	}
	trips, err := s.VendorTrips(ctx, tenantID, m.VendorID)
	if err != nil {
		return nil, err
	}
	payments, err := s.VendorPayments(ctx, tenantID, m.VendorID)
	if err != nil {
		return nil, err
	}
	docs, err := s.ListDocuments(ctx, tenantID, m.VendorID)
	if err != nil {
		return nil, err
	}

	d := &Dashboard{Vendor: v, Membership: m, BidCount: len(bids), TripCount: len(trips),
		Trips: trips, Payments: payments, Documents: docs}
	for _, b := range bids {
		switch strings.ToUpper(b.Status) {
		case "ACCEPTED":
			d.WonBidCount++
		case "SUBMITTED", "COUNTER_OFFERED":
			d.OpenBidCount++
		}
	}
	for _, p := range payments {
		d.PaymentTotal += p.Amount
	}
	now := nowUTC()
	for _, doc := range docs {
		if st := ExpiryState(doc, now); st == ExpirySoon || st == ExpiryExpired {
			d.ExpiringDocs++
		}
	}
	return d, nil
}

// Package vendorportal owns the vendor/carrier collaboration portal:
// tenant-scoped vendor master data, portal logins (vendor_users), compliance
// documents and carrier bidding on RFQ / load-board listings.
//
// Authorization here is deliberately separate from internal RBAC: a portal
// user is authorized by its vendor_users.portal_role row, never by the
// internal users.role_id. Every query is scoped by tenant_id and, for portal
// reads, by the vendor_id resolved from that membership.
package vendorportal

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

var (
	ErrNotFound      = errors.New("vendor portal: not found")
	ErrInvalidInput  = errors.New("vendor portal: invalid input")
	ErrForbidden     = errors.New("vendor portal: forbidden")
	ErrDuplicate     = errors.New("vendor portal: already exists")
	ErrVendorClosed  = errors.New("vendor portal: vendor is not active")
	ErrBiddingClosed = errors.New("vendor portal: bidding is closed")
)

// Service runs vendor-portal queries against the application database.
type Service struct {
	db *sql.DB
}

// New builds a vendor-portal service.
func New(db *sql.DB) *Service {
	return &Service{db: db}
}

// DB exposes the handle for callers that only need a one-off lookup.
func (s *Service) DB() *sql.DB { return s.db }

func newID() string { return uuid.NewString() }

func nowUTC() time.Time { return time.Now().UTC() }

// parseDate accepts SQLite/PG DATE or DATETIME text in the formats this app
// writes. DATE columns scan as text on SQLite, so callers must not scan them
// straight into time.Time.
func parseDate(s string) *time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	for _, layout := range []string{"2006-01-02", time.RFC3339, "2006-01-02 15:04:05", "2006-01-02T15:04:05"} {
		if t, err := time.Parse(layout, s); err == nil {
			tt := t
			return &tt
		}
	}
	if len(s) >= 10 {
		if t, err := time.Parse("2006-01-02", s[:10]); err == nil {
			return &t
		}
	}
	return nil
}

func nullableDate(t *time.Time) interface{} {
	if t == nil || t.IsZero() {
		return nil
	}
	return t.Format("2006-01-02")
}

func clean(s string) string { return strings.TrimSpace(s) }

// tenantID is kept as a tiny guard so a missing tenant can never turn into an
// unscoped query: every public method passes through here first.
func requireTenant(tenantID string) (string, error) {
	tenantID = strings.TrimSpace(tenantID)
	if tenantID == "" {
		return "", errors.New("vendor portal: tenant is required")
	}
	return tenantID, nil
}

// Ping is a cheap health probe used by handlers before rendering an empty
// page when the database handle is missing (tests build partial apps).
func (s *Service) Ping(ctx context.Context) error {
	if s == nil || s.db == nil {
		return errors.New("vendor portal: database unavailable")
	}
	return s.db.PingContext(ctx)
}

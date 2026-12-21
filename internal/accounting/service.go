// Package accounting implements the real-time balance sheet domain over
// migration 00224: chart of accounts, accounting periods, balanced journal
// vouchers, per-period account balances, period closing and the read models
// (balance sheet, trial balance, account ledger).
//
// Money is always integer minor units (paise). The sign never lives in an
// amount: debit/credit columns carry it, mirroring money_ledger.
package accounting

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"transport-app/internal/repository"
	"transport-app/internal/shared"
)

// Sentinel errors. Handlers map these to HTTP status codes.
var (
	ErrTenantRequired = errors.New("accounting: tenant not set in context")
	ErrNotFound       = errors.New("accounting: not found")
	ErrConflict       = errors.New("accounting: already exists")
	ErrUnbalanced     = errors.New("accounting: voucher is not balanced")
	ErrPeriodClosed   = errors.New("accounting: accounting period is closed")
	ErrPeriodOrder    = errors.New("accounting: periods must be closed in order")
	ErrNotPostable    = errors.New("accounting: account is not postable")
	ErrInactive       = errors.New("accounting: account is inactive")
	ErrInUse          = errors.New("accounting: account is in use")
	ErrInvalid        = errors.New("accounting: invalid input")
)

const dateLayout = "2006-01-02"

// Service is the accounting application service. It is safe for concurrent
// use; every write runs in its own transaction (or joins an ambient one).
type Service struct {
	db  *sql.DB
	log *slog.Logger
	// postingFailure is called when a ledger posting outbox row is
	// dead-lettered after max attempts (set once at startup).
	postingFailure PostingFailureHook
}

// NewService builds the accounting service over the given database handle.
func NewService(db *sql.DB, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	return &Service{db: db, log: log}
}

// DB exposes the underlying handle (nil-safe).
func (s *Service) DB() *sql.DB {
	if s == nil {
		return nil
	}
	return s.db
}

func (s *Service) ready() error {
	if s == nil || s.db == nil {
		return errors.New("accounting: database is unavailable")
	}
	return nil
}

// tenantOf fails closed: no tenant in context means no accounting operation.
func tenantOf(ctx context.Context) (string, error) {
	t := string(shared.TenantIDFromContext(ctx))
	if t == "" {
		return "", ErrTenantRequired
	}
	return t, nil
}

// dbtx is satisfied by both *sql.DB and *sql.Tx.
type dbtx interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// withTx runs fn in a transaction unless the context already carries one
// (repository.WithTxInContext), in which case the ambient transaction is
// reused so accounting writes join the caller's unit of work.
func (s *Service) withTx(ctx context.Context, fn func(context.Context, *sql.Tx) error) error {
	if err := s.ready(); err != nil {
		return err
	}
	if tx := repository.TxFromContext(ctx); tx != nil {
		return fn(ctx, tx)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("accounting: begin tx: %w", err)
	}
	if err := fn(ctx, tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("accounting: commit: %w", err)
	}
	return nil
}

// normalizeDate accepts YYYY-MM-DD, RFC3339, DD-MM-YYYY or empty (today) and
// returns the canonical DATE form stored in the database.
func normalizeDate(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Now().Format(dateLayout), nil
	}
	for _, layout := range []string{dateLayout, time.RFC3339, "02-01-2006", "2006/01/02"} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.Format(dateLayout), nil
		}
	}
	return "", fmt.Errorf("%w: bad date %q", ErrInvalid, raw)
}

// dateString coerces a DATE/DATETIME column scan into YYYY-MM-DD. SQLite
// returns TEXT, PostgreSQL returns time.Time for DATE.
func dateString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case []byte:
		return string(x)
	case time.Time:
		return x.Format(dateLayout)
	default:
		return fmt.Sprint(x)
	}
}

func nullable(v string) any {
	if strings.TrimSpace(v) == "" {
		return nil
	}
	return v
}

func isUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique") || strings.Contains(msg, "duplicate key")
}

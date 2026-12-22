package accounting

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

// The claim is a compare-and-set: of two workers holding the same candidate,
// exactly one flips pending -> processing.
func TestClaimPosting_CompareAndSet(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "cas.db"))
	require.NoError(t, err)
	defer db.Close()
	require.NoError(t, goose.SetDialect("sqlite"))
	require.NoError(t, goose.Up(db, "../../db/migrations"))
	_, err = db.Exec(`INSERT INTO tenants (id, name, slug) VALUES ('t-cas', 'CAS', 't-cas')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO ledger_posting_outbox
		(id, tenant_id, source_table, source_id) VALUES ('o-cas', 't-cas', 'payments', 'pay-cas')`)
	require.NoError(t, err)

	svc := NewService(db, slog.New(slog.NewTextHandler(io.Discard, nil)))
	now := time.Now().UTC()

	claimed, err := svc.claimPosting(context.Background(), "o-cas", now)
	require.NoError(t, err)
	require.True(t, claimed)

	claimed, err = svc.claimPosting(context.Background(), "o-cas", now)
	require.NoError(t, err)
	require.False(t, claimed, "second worker must lose the CAS")

	var status string
	var claimedAt sql.NullTime
	require.NoError(t, db.QueryRow(
		`SELECT status, claimed_at FROM ledger_posting_outbox WHERE id = 'o-cas'`).Scan(&status, &claimedAt))
	require.Equal(t, PostingProcessing, status)
	require.True(t, claimedAt.Valid)
}

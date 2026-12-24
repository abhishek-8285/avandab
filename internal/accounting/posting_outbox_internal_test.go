package accounting

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"

	"transport-app/internal/testutil"
)

// The claim is a compare-and-set: of two workers holding the same candidate,
// exactly one flips pending -> processing.
func TestClaimPosting_CompareAndSet(t *testing.T) {
	db := testutil.OpenMigratedSQLite(t, "../../db/migrations", false)
	_, err := db.Exec(`INSERT INTO tenants (id, name, slug) VALUES ('t-cas', 'CAS', 't-cas')`)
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

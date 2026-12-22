package loadplan

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

func lockTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+t.TempDir()+"/loadplan.db?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	_, err = db.Exec(`CREATE TABLE load_plans (
		id TEXT PRIMARY KEY, tenant_id TEXT NOT NULL, status TEXT NOT NULL,
		updated_at DATETIME, planned_at DATETIME, dispatched_at DATETIME)`)
	require.NoError(t, err)
	return db
}

// A peer that read the old status must not overwrite a newer transition.
func TestUpdatePlanStatus_RejectsStaleStatus(t *testing.T) {
	db := lockTestDB(t)
	ctx := context.Background()
	_, err := db.Exec(`INSERT INTO load_plans (id, tenant_id, status) VALUES ('p-1','t-1','DRAFT')`)
	require.NoError(t, err)

	require.NoError(t, updatePlanStatus(ctx, db, "t-1", "p-1", StatusDraft, StatusPlanning, time.Now()))
	err = updatePlanStatus(ctx, db, "t-1", "p-1", StatusDraft, StatusCancelled, time.Now())
	require.ErrorIs(t, err, ErrInvalidTransition)

	var status string
	require.NoError(t, db.QueryRow(`SELECT status FROM load_plans WHERE id='p-1'`).Scan(&status))
	assert.Equal(t, string(StatusPlanning), status)
}

// lockPlanRow must serialize two writers on the same plan row.
func TestLockPlanRow_SerializesWriters(t *testing.T) {
	db := lockTestDB(t)
	ctx := context.Background()
	_, err := db.Exec(`INSERT INTO load_plans (id, tenant_id, status) VALUES ('p-1','t-1','DRAFT')`)
	require.NoError(t, err)

	tx1, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	require.NoError(t, lockPlanRow(ctx, tx1, db, "t-1", "p-1"))

	done := make(chan error, 1)
	go func() {
		tx2, err := db.BeginTx(ctx, nil)
		if err != nil {
			done <- err
			return
		}
		defer func() { _ = tx2.Rollback() }()
		done <- lockPlanRow(ctx, tx2, db, "t-1", "p-1")
	}()

	select {
	case err := <-done:
		t.Fatalf("second lock acquired while first tx held it: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	require.NoError(t, tx1.Commit())
	require.NoError(t, <-done)
}

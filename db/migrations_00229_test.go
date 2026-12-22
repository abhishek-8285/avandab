package db

import (
	"context"
	"database/sql"
	"io/fs"
	"path/filepath"
	"testing"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

// TestMigration00229CommOutboxSMSChannel proves the comm_outbox rebuild keeps
// every row/index, accepts 'sms', still accepts the old channels and rejects
// anything else, and rolls back.
func TestMigration00229CommOutboxSMSChannel(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "mig.db")
	database, err := sql.Open("sqlite", dbPath)
	require.NoError(t, err)
	defer database.Close()

	ctx := context.Background()
	migFS, err := fs.Sub(Migrations, "migrations")
	require.NoError(t, err)
	provider, err := goose.NewProvider(goose.DialectSQLite3, database, migFS)
	require.NoError(t, err)

	_, err = provider.UpTo(ctx, 228)
	require.NoError(t, err)

	insert := func(id, channel string) error {
		_, err := database.Exec(`INSERT INTO comm_outbox
			(id, tenant_id, channel, recipient, template, payload_json, provider)
			VALUES (?, 'tenant-a', ?, 'r@example.com', 'generic', '{}', 'smtp')`, id, channel)
		return err
	}
	require.NoError(t, insert("email-1", "email"))
	require.NoError(t, insert("wa-1", "whatsapp"))
	require.Error(t, insert("sms-before", "sms"), "00118 CHECK rejects sms before 00229")

	_, err = provider.UpTo(ctx, 229)
	require.NoError(t, err)

	var n int
	require.NoError(t, database.QueryRow(`SELECT COUNT(*) FROM comm_outbox`).Scan(&n))
	require.Equal(t, 2, n, "old rows must survive the rebuild")
	require.NoError(t, database.QueryRow(
		`SELECT COUNT(*) FROM comm_outbox WHERE provider = 'smtp'`).Scan(&n))
	require.Equal(t, 2, n, "00120 provider column must survive the rebuild")

	require.NoError(t, insert("sms-1", "sms"))
	require.NoError(t, insert("email-2", "email"))
	require.NoError(t, insert("wa-2", "whatsapp"))
	require.Error(t, insert("bad-1", "telegram"), "unknown channels stay rejected")

	var idx int
	require.NoError(t, database.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name IN ('idx_comm_outbox_poll','idx_comm_outbox_tenant')`).Scan(&idx))
	require.Equal(t, 2, idx, "both indexes must be recreated")

	// Down restores the narrow CHECK; SMS rows must be drained first.
	_, err = database.Exec(`DELETE FROM comm_outbox WHERE channel = 'sms'`)
	require.NoError(t, err)
	_, err = provider.DownTo(ctx, 228)
	require.NoError(t, err)
	require.Error(t, insert("sms-after-down", "sms"), "down restores the email/whatsapp CHECK")
	require.NoError(t, insert("email-3", "email"))

	_, err = provider.UpTo(ctx, 229)
	require.NoError(t, err)
	require.NoError(t, insert("sms-2", "sms"))
}

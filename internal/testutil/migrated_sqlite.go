package testutil

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/pressly/goose/v3"
	_ "modernc.org/sqlite" // register sqlite driver
)

var (
	templateMu    sync.Mutex
	templateBytes = map[string][]byte{}
)

// ResolveMigrationsDir returns the first existing db/migrations directory.
func ResolveMigrationsDir(preferred string) (string, error) {
	cands := []string{preferred, "db/migrations", "../db/migrations", "../../db/migrations", "../../../db/migrations", "../../../../db/migrations", "../../../../../db/migrations", "../../../../../../db/migrations"}
	for _, c := range cands {
		if c == "" {
			continue
		}
		if fi, err := os.Stat(c); err == nil && fi.IsDir() {
			return filepath.Abs(c)
		}
	}
	return "", fmt.Errorf("db/migrations directory not found (preferred=%q)", preferred)
}

func loadTemplate(migrationsDir string) ([]byte, error) {
	abs, err := ResolveMigrationsDir(migrationsDir)
	if err != nil {
		return nil, err
	}
	templateMu.Lock()
	defer templateMu.Unlock()
	if b, ok := templateBytes[abs]; ok {
		return b, nil
	}
	tmpDir, err := os.MkdirTemp("", "avandab-tmpl-*")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	tmplPath := filepath.Join(tmpDir, "template.db")
	db, err := sql.Open("sqlite", "file:"+tmplPath+"?mode=rwc&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	goose.SetLogger(goose.NopLogger())
	if err := goose.SetDialect("sqlite"); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := goose.Up(db, abs); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("goose.Up(%s): %w", abs, err)
	}
	if _, err := db.ExecContext(context.Background(), `PRAGMA wal_checkpoint(TRUNCATE); PRAGMA journal_mode=DELETE;`); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := db.Close(); err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(tmplPath)
	if err != nil {
		return nil, err
	}
	templateBytes[abs] = raw
	return raw, nil
}

// OpenMigratedSQLite returns a fresh, fully isolated SQLite database initialized
// from a cached goose.Up template (orders of magnitude faster than re-running
// 256 migrations per test).
func OpenMigratedSQLite(t *testing.T, migrationsDir string, foreignKeys bool) *sql.DB {
	t.Helper()
	raw, err := loadTemplate(migrationsDir)
	if err != nil {
		t.Fatalf("testutil.OpenMigratedSQLite: %v", err)
	}
	dbPath := filepath.Join(t.TempDir(), "test.db")
	if err := os.WriteFile(dbPath, raw, 0o600); err != nil {
		t.Fatalf("testutil.OpenMigratedSQLite write copy: %v", err)
	}
	fk := "off"
	if foreignKeys {
		fk = "on"
	}
	dsn := fmt.Sprintf("file:%s?mode=rwc&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(%s)", dbPath, fk)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("testutil.OpenMigratedSQLite open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

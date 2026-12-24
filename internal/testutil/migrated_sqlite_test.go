package testutil

import (
	"testing"
)

func TestOpenMigratedSQLite_IsolatedCopies(t *testing.T) {
	db1 := OpenMigratedSQLite(t, "../../db/migrations", false)
	db2 := OpenMigratedSQLite(t, "../../db/migrations", false)

	if _, err := db1.Exec(`INSERT INTO tenants (id, name, slug) VALUES ('tmpl-iso-1', 'Iso1', 'iso-1')`); err != nil {
		t.Fatalf("insert into db1: %v", err)
	}
	var count int
	if err := db2.QueryRow(`SELECT COUNT(*) FROM tenants WHERE id = 'tmpl-iso-1'`).Scan(&count); err != nil {
		t.Fatalf("query db2: %v", err)
	}
	if count != 0 {
		t.Fatalf("expected isolated db2 copy, found %d row(s) from db1", count)
	}
}

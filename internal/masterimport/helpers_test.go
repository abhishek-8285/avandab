package masterimport

import (
	"context"
	"database/sql"
	"fmt"
	"testing"

	"transport-app/internal/testutil"
)

func newTestDB(t *testing.T) *sql.DB {
	t.Helper()
	return testutil.OpenMigratedSQLite(t, "../../db/migrations", false)
}

func testIDs() *countingIDGen { return &countingIDGen{} }

type countingIDGen struct{ n int }

func (g *countingIDGen) GenerateUUID() string {
	g.n++
	return fmt.Sprintf("id-%04d", g.n)
}
func (g *countingIDGen) GenerateDisplayID(prefix string) string {
	g.n++
	return fmt.Sprintf("%s-%04d", prefix, g.n)
}

type fakeMasterWriter struct {
	creates int
	updates int
	created map[string]string // natural key -> id
	updated map[string]string
	err     error
}

func (f *fakeMasterWriter) Create(_ context.Context, _ EntityType, fields map[string]string) (string, error) {
	if f.err != nil {
		return "", f.err
	}
	f.creates++
	if f.created == nil {
		f.created = map[string]string{}
	}
	key := fields["registration_number"] + fields["phone"] + fields["contract_number"] + fields["source"] + fields["destination"]
	id := fmt.Sprintf("master-%d", f.creates)
	f.created[key] = id
	return id, nil
}

func (f *fakeMasterWriter) Update(_ context.Context, _ EntityType, id string, fields map[string]string) error {
	if f.err != nil {
		return f.err
	}
	f.updates++
	if f.updated == nil {
		f.updated = map[string]string{}
	}
	f.updated[id] = fields["registration_number"] + fields["phone"] + fields["contract_number"]
	return nil
}

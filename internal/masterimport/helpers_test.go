package masterimport

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

func newTestDB(t *testing.T) *sql.DB {
	t.Helper()
	name := fmt.Sprintf("test_masterimport_%d_%s", time.Now().UnixNano(), strings.ReplaceAll(t.Name(), "/", "_"))
	db, err := sql.Open("sqlite", "file:"+name+"?mode=memory&cache=shared&_pragma=journal_mode(WAL)")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	dir := "../../db/migrations"
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		dir = "db/migrations"
	}
	goose.SetLogger(goose.NopLogger())
	_ = goose.SetDialect("sqlite")
	require.NoError(t, goose.Up(db, dir))
	return db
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

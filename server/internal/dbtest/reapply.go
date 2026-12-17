package dbtest

import (
	"context"
	"io/fs"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/gocdnext/gocdnext/server/migrations"
)

// Reapply runs a migration's Down and then its Up over the rows a test has created, so
// that its backfill sees them as it would in an upgrade. Use it only for the newest
// migration that touches those objects. Goose's own markers are SQL comments.
func Reapply(t *testing.T, pool *pgxpool.Pool, file string) {
	t.Helper()
	b, err := fs.ReadFile(migrations.FS, file)
	if err != nil {
		t.Fatalf("reapply: %v", err)
	}
	up, down, ok := strings.Cut(string(b), "-- +goose Down")
	if !ok {
		t.Fatalf("reapply: %s has no Down section", file)
	}
	// One transaction (a multi-statement simple query), so a failure can't leave the
	// schema halfway for the other tests.
	if _, err := pool.Exec(context.Background(), down+"\n"+up, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("reapply %s: %v", file, err)
	}
	// Connections hold statements prepared against the old columns.
	pool.Reset()
}

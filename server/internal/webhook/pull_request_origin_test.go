package webhook_test

import (
	"context"
	"io/fs"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/gocdnext/gocdnext/server/internal/dbtest"
	"github.com/gocdnext/gocdnext/server/internal/store"
	"github.com/gocdnext/gocdnext/server/migrations"
)

// originBackfill returns the UPDATE the migration runs over existing rows, so the test
// exercises the statement that ships and not a copy of it.
func originBackfill(t *testing.T) string {
	t.Helper()
	b, err := fs.ReadFile(migrations.FS, "00099_pull_request_origin.sql")
	if err != nil {
		t.Fatalf("read migration: %v", err)
	}
	_, rest, ok := strings.Cut(string(b), "\nUPDATE modifications")
	if !ok {
		t.Fatal("backfill UPDATE not found in the migration")
	}
	body, _, ok := strings.Cut(rest, "\n\n")
	if !ok {
		t.Fatal("end of the backfill UPDATE not found")
	}
	return "UPDATE modifications" + body
}

func onlyModificationFromPR(t *testing.T, pool *pgxpool.Pool) bool {
	t.Helper()
	var n int
	var fromPR bool
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*), COALESCE(bool_and(from_pull_request), false) FROM modifications`).Scan(&n, &fromPR); err != nil {
		t.Fatalf("modification: %v", err)
	}
	if n != 1 {
		t.Fatalf("modifications = %d, want 1", n)
	}
	return fromPR
}

// A real delivery of each provider sets the flag when it arrives, and the migration
// reaches the same answer from the stored body.
func TestWebhook_RecordsWhetherTheCommitCameFromAPullRequest(t *testing.T) {
	events := []string{"push", "pull_request"}
	tests := []struct {
		name string
		send func(t *testing.T, pool *pgxpool.Pool, s *store.Store) *http.Response
		want bool
	}{
		{"github pull request", func(t *testing.T, pool *pgxpool.Pool, s *store.Store) *http.Response {
			seedPRMaterial(t, pool, events)
			return postSigned(t, newServer(t, s), "pull_request", loadFixture(t, "pr_opened.json"))
		}, true},
		{"gitlab merge request", func(t *testing.T, pool *pgxpool.Pool, s *store.Store) *http.Response {
			seedGitLabMRMaterial(t, pool, events)
			return postGitLabMR(t, newGitLabServer(t, s), loadGitLabFixture(t, "mr_opened.json"))
		}, true},
		{"bitbucket pull request", func(t *testing.T, pool *pgxpool.Pool, s *store.Store) *http.Response {
			seedBitbucketPRMaterial(t, pool, events)
			return postBitbucketPR(t, newBitbucketServer(t, s), "pullrequest:created", loadBitbucketFixture(t, "pr_created.json"))
		}, true},
		{"github push", func(t *testing.T, pool *pgxpool.Pool, s *store.Store) *http.Response {
			seedMaterial(t, pool, store.FingerprintFor("https://github.com/gocdnext/gocdnext.git", "main"))
			return postSigned(t, newServer(t, s), "push", loadFixture(t, "push_main.json"))
		}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pool := dbtest.SetupPool(t)
			resp := tt.send(t, pool, store.New(pool))
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode != http.StatusAccepted {
				t.Fatalf("status = %d; body=%s", resp.StatusCode, readBody(t, resp))
			}
			if got := onlyModificationFromPR(t, pool); got != tt.want {
				t.Errorf("on arrival: from_pull_request = %v, want %v", got, tt.want)
			}

			ctx := context.Background()
			if _, err := pool.Exec(ctx, `UPDATE modifications SET from_pull_request = false`); err != nil {
				t.Fatalf("reset: %v", err)
			}
			if _, err := pool.Exec(ctx, originBackfill(t)); err != nil {
				t.Fatalf("backfill: %v", err)
			}
			if got := onlyModificationFromPR(t, pool); got != tt.want {
				t.Errorf("backfill: from_pull_request = %v, want %v", got, tt.want)
			}
		})
	}
}

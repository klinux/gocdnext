package store_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/gocdnext/gocdnext/server/internal/dbtest"
	"github.com/gocdnext/gocdnext/server/internal/store"
)

const originMigration = "00099_pull_request_origin.sql"

func derivedFromPR(t *testing.T, s *store.Store, runID uuid.UUID) bool {
	t.Helper()
	run, err := s.GetRunForDispatch(context.Background(), runID)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	return run.DerivedFromPullRequest
}

func exec(t *testing.T, pool *pgxpool.Pool, q string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), q, args...); err != nil {
		t.Fatalf("%.60s: %v", q, err)
	}
}

// downstreamOf creates a run of pipelineID triggered by upstream.
func downstreamOf(t *testing.T, pool *pgxpool.Pool, pipelineID, upstream uuid.UUID) uuid.UUID {
	t.Helper()
	run, _, err := store.New(pool).CreateRunFromUpstream(context.Background(), store.CreateRunFromUpstreamInput{
		DownstreamPipelineID: pipelineID, DownstreamMaterialID: upstreamMaterial(t, pool, pipelineID), UpstreamRunID: upstream,
		UpstreamPipelineName: "build-core", UpstreamStageName: "test",
	})
	if err != nil {
		t.Fatalf("downstream: %v", err)
	}
	return run.RunID
}

// Removing a pipeline deletes its runs, and with them the chain that leads to a pull
// request. Before the upgrade that leaves no evidence, so the run can't be trusted,
// whatever the origin was. After it, the recorded answer stays.
func TestOriginBackfill_RemovedUpstreamPipeline(t *testing.T) {
	const remove = `DELETE FROM pipelines WHERE name='build-core'`
	for _, tt := range []struct {
		name, cause   string
		removedBefore bool
		want          bool
	}{
		{"pull request, removed before the upgrade", "pull_request", true, true},
		{"push, removed before the upgrade", "webhook", true, true},
		{"pull request, removed after it", "pull_request", false, true},
		{"push, removed after it", "webhook", false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pool := dbtest.SetupPool(t)
			s := store.New(pool)
			coreID, apiID, _, coreMat := seedFanoutProject(t, pool)
			root, _ := greenRun(t, pool, coreID, coreMat, tt.cause, "sha1")
			child := downstreamOf(t, pool, apiID, root)
			grandchild := downstreamOf(t, pool, apiID, child)

			if tt.removedBefore {
				exec(t, pool, remove)
				dbtest.Reapply(t, pool, originMigration)
			} else {
				dbtest.Reapply(t, pool, originMigration)
				exec(t, pool, remove)
			}
			for name, id := range map[string]uuid.UUID{"child": child, "grandchild": grandchild} {
				if got := derivedFromPR(t, s, id); got != tt.want {
					t.Errorf("%s: derived = %v, want %v", name, got, tt.want)
				}
			}
		})
	}
}

// Every run whose trigger can't be followed to an existing row is untrusted; runs the
// SCM delivered, and those that never had an upstream, are not affected.
func TestOriginBackfill_UnverifiableOrigin(t *testing.T) {
	missing := uuid.NewString()
	for _, tt := range []struct {
		name, cause, detail string
		want                bool
	}{
		{"upstream without id", "upstream", `{}`, true},
		{"upstream with a null id", "upstream", `{"upstream_run_id":null}`, true},
		{"upstream with a malformed id", "upstream", `{"upstream_run_id":"nope"}`, true},
		{"upstream with a missing run", "upstream", `{"upstream_run_id":"` + missing + `"}`, true},
		{"manual run on a missing upstream", "manual", `{"upstream_run_id":"` + missing + `"}`, true},
		{"manual run of a deleted modification", "manual", `{"modification_id":999999}`, true},
		{"schedule of a deleted modification", "schedule", `{"modification_id":999999}`, true},
		{"manual run without material", "manual", `{}`, false},
		{"push of a deleted modification", "webhook", `{"modification_id":999999}`, false},
		{"poll of a deleted modification", "poll", `{"modification_id":999999}`, false},
		{"cron material of a deleted modification", "cron", `{"modification_id":999999}`, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pool := dbtest.SetupPool(t)
			coreID, _, _, coreMat := seedFanoutProject(t, pool)
			runID, _ := greenRun(t, pool, coreID, coreMat, tt.cause, "sha1")
			exec(t, pool, `UPDATE runs SET cause_detail=$2 WHERE id=$1`, runID, tt.detail)
			dbtest.Reapply(t, pool, originMigration)
			if got := derivedFromPR(t, store.New(pool), runID); got != tt.want {
				t.Fatalf("derived = %v, want %v", got, tt.want)
			}
		})
	}
}

// A pull request delivered the commit first, so the row keeps its body. When the branch
// itself delivered the same commit later, that run and the commit are trusted. The pull
// request's own chain is not.
func TestOriginBackfill_CommitLaterDeliveredByTheBranch(t *testing.T) {
	for cause, trusted := range map[string]bool{
		"poll": true, "webhook": true, "tag": true, "merge_group": true,
		"manual": false, "schedule": false, // these pick a commit, they don't prove it
	} {
		t.Run(cause, func(t *testing.T) {
			pool := dbtest.SetupPool(t)
			s, ctx := store.New(pool), context.Background()
			coreID, apiID, _, coreMat := seedFanoutProject(t, pool)
			mod, err := s.InsertModification(ctx, store.Modification{
				MaterialID: coreMat, Revision: "sha1", Branch: "main", FromPullRequest: true,
				Payload: json.RawMessage(`{"pull_request":{"number":1}}`),
			})
			if err != nil {
				t.Fatalf("modification: %v", err)
			}
			run := func(cause string) uuid.UUID {
				r, err := s.CreateRunFromModification(ctx, store.CreateRunFromModificationInput{
					PipelineID: coreID, MaterialID: coreMat, ModificationID: mod.ID, Revision: "sha1", Branch: "main", Cause: cause,
				})
				if err != nil {
					t.Fatalf("run: %v", err)
				}
				return r.RunID
			}
			prRun, later := run("pull_request"), run(cause)
			prDown, laterDown := downstreamOf(t, pool, apiID, prRun), downstreamOf(t, pool, apiID, later)

			dbtest.Reapply(t, pool, originMigration)

			for name, c := range map[string]struct {
				id   uuid.UUID
				want bool
			}{
				"direct pull request run":   {prRun, false}, // has its own restrictions
				"pull request's downstream": {prDown, true},
				cause + " run":              {later, !trusted},
				cause + "'s downstream":     {laterDown, !trusted},
			} {
				if got := derivedFromPR(t, s, c.id); got != c.want {
					t.Errorf("%s: derived = %v, want %v", name, got, c.want)
				}
			}
			_, err = s.TriggerManualRun(ctx, store.TriggerManualRunInput{PipelineID: coreID})
			if (err == nil) != trusted {
				t.Errorf("run latest: err = %v, want the commit usable = %v", err, trusted)
			}
		})
	}
}

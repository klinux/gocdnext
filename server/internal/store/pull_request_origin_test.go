package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/gocdnext/gocdnext/server/internal/dbtest"
	"github.com/gocdnext/gocdnext/server/internal/metrics"
	"github.com/gocdnext/gocdnext/server/internal/store"
	"github.com/gocdnext/gocdnext/server/migrations"
	"github.com/gocdnext/gocdnext/server/pkg/domain"
)

// greenRun creates a run of build-core with the given cause, marks its `test` stage
// green and returns both ids.
func greenRun(t *testing.T, pool *pgxpool.Pool, coreID, coreMat uuid.UUID, cause, revision string) (runID, stageID uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	run, err := store.New(pool).CreateRunFromModification(ctx, store.CreateRunFromModificationInput{
		PipelineID: coreID, MaterialID: coreMat, Revision: revision, Branch: "main",
		Provider: "github", Delivery: revision, TriggeredBy: "system:webhook", Cause: cause,
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	for _, st := range run.StageRuns {
		if st.Name == "test" {
			stageID = st.ID
		}
	}
	markStageGreen(t, pool, stageID)
	return run.RunID, stageID
}

func markStageGreen(t *testing.T, pool *pgxpool.Pool, stageID uuid.UUID) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `UPDATE stage_runs SET status='success' WHERE id=$1`, stageID); err != nil {
		t.Fatalf("stage: %v", err)
	}
}

func causeDetailOf(t *testing.T, pool *pgxpool.Pool, runID uuid.UUID) map[string]any {
	t.Helper()
	var raw []byte
	if err := pool.QueryRow(context.Background(), `SELECT cause_detail FROM runs WHERE id=$1`, runID).Scan(&raw); err != nil {
		t.Fatalf("cause_detail: %v", err)
	}
	var d map[string]any
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return d
}

func revisionOf(t *testing.T, pool *pgxpool.Pool, runID, materialID uuid.UUID) string {
	t.Helper()
	var rev string
	if err := pool.QueryRow(context.Background(), `SELECT revisions->$2->>'revision' FROM runs WHERE id=$1`,
		runID, materialID.String()).Scan(&rev); err != nil {
		t.Fatalf("revision: %v", err)
	}
	return rev
}

func TestFanoutFromStage_ByCause(t *testing.T) {
	for cause, want := range map[domain.BuildCause]int{
		domain.CauseWebhook: 2, domain.CauseMergeGroup: 2, domain.CauseTag: 2, domain.CauseManual: 2,
		domain.CausePullRequest: 0,
	} {
		t.Run(string(cause), func(t *testing.T) {
			pool := dbtest.SetupPool(t)
			coreID, _, _, coreMat := seedFanoutProject(t, pool)
			_, stageID := greenRun(t, pool, coreID, coreMat, string(cause), "sha1")
			suppressed := metrics.FanoutSuppressed.WithLabelValues("pull_request")
			before := testutil.ToFloat64(suppressed)
			got, err := store.New(pool).FanoutFromStage(context.Background(), stageID)
			if err != nil {
				t.Fatalf("fanout: %v", err)
			}
			if len(got) != want {
				t.Fatalf("downstream runs = %d, want %d", len(got), want)
			}
			if n := testutil.ToFloat64(suppressed) - before; int(n) != 2-want {
				t.Fatalf("suppressed metric moved by %v, want %d", n, 2-want)
			}
			if n := countRows(t, pool, context.Background(), `SELECT count(*) FROM runs WHERE cause='upstream'`); n != want {
				t.Fatalf("runs created = %d, want %d", n, want)
			}
		})
	}
}

// Runs that a pull request triggered before the block existed have cause 'upstream'.
// They must not carry on down the chain.
func TestFanoutFromStage_StopsChainsThatStartedAtAPullRequest(t *testing.T) {
	pool := dbtest.SetupPool(t)
	s, ctx := store.New(pool), context.Background()
	coreID, apiID, _, coreMat := seedFanoutProject(t, pool)
	prRun, _ := greenRun(t, pool, coreID, coreMat, "pull_request", "prsha")
	upMat := upstreamMaterial(t, pool, apiID)
	old, created, err := s.CreateRunFromUpstream(ctx, store.CreateRunFromUpstreamInput{
		DownstreamPipelineID: coreID, DownstreamMaterialID: upMat, UpstreamRunID: prRun,
		UpstreamPipelineName: "build-core", UpstreamStageName: "test",
	})
	if err != nil || !created {
		t.Fatalf("old downstream: created=%v err=%v", created, err)
	}
	for _, st := range old.StageRuns {
		if st.Name != "test" {
			continue
		}
		markStageGreen(t, pool, st.ID)
		got, err := s.FanoutFromStage(ctx, st.ID)
		if err != nil || len(got) != 0 {
			t.Fatalf("fanout = %+v, %v; want nothing", got, err)
		}
	}
}

func upstreamMaterial(t *testing.T, pool *pgxpool.Pool, pipelineID uuid.UUID) (id uuid.UUID) {
	t.Helper()
	if err := pool.QueryRow(context.Background(), `SELECT id FROM materials WHERE pipeline_id=$1 AND type='upstream'`, pipelineID).Scan(&id); err != nil {
		t.Fatalf("upstream material: %v", err)
	}
	return id
}

// "Run latest" and schedules resolve the newest green upstream by themselves.
func TestTriggerManualRun_IgnoresUpstreamRunsFromPullRequests(t *testing.T) {
	for _, cause := range []string{"manual", "schedule"} {
		t.Run(cause, func(t *testing.T) {
			pool := dbtest.SetupPool(t)
			s, ctx := store.New(pool), context.Background()
			coreID, apiID, _, coreMat := seedFanoutProject(t, pool)

			trigger := func() map[string]any {
				res, err := s.TriggerManualRun(ctx, store.TriggerManualRunInput{PipelineID: apiID, Cause: cause})
				if err != nil {
					t.Fatalf("trigger: %v", err)
				}
				return causeDetailOf(t, pool, res.RunID)
			}

			prRun, _ := greenRun(t, pool, coreID, coreMat, "pull_request", "pr1")
			if got, ok := trigger()["upstream_run_id"]; ok {
				t.Fatalf("with only a PR upstream, resolved %v (PR run %s)", got, prRun)
			}
			pushRun, _ := greenRun(t, pool, coreID, coreMat, "webhook", "push1")
			greenRun(t, pool, coreID, coreMat, "pull_request", "pr2")
			if got := trigger()["upstream_run_id"]; got != pushRun.String() {
				t.Fatalf("resolved %v, want the push run %s", got, pushRun)
			}
			queueRun, _ := greenRun(t, pool, coreID, coreMat, "merge_group", "queue1")
			if got := trigger()["upstream_run_id"]; got != queueRun.String() {
				t.Fatalf("resolved %v, want the merge queue run %s", got, queueRun)
			}
			// Green, newest, cause 'upstream', but it descends from the pull request.
			derived, _ := greenRun(t, pool, coreID, coreMat, "upstream", "derived")
			if _, err := pool.Exec(ctx, `UPDATE runs SET cause_detail = jsonb_set(cause_detail, '{upstream_run_id}', to_jsonb($2::text)) WHERE id=$1`,
				derived, prRun.String()); err != nil {
				t.Fatalf("derive: %v", err)
			}
			if got := trigger()["upstream_run_id"]; got != queueRun.String() {
				t.Fatalf("resolved %v, want %s: a run derived from a PR was used", got, queueRun)
			}
		})
	}
}

// A pipeline with its own git material has no upstream to resolve: "run latest" takes
// the newest modification, and a pull request records one too. Running it as
// 'manual' would execute the PR's commit with every protection off, and fan out.
func TestTriggerManualRun_IgnoresModificationsFromPullRequests(t *testing.T) {
	pool := dbtest.SetupPool(t)
	s, ctx := store.New(pool), context.Background()
	coreID, _, _, coreMat := seedFanoutProject(t, pool)
	// A fork's head branch can have the same name as the base, so the branch says
	// nothing about where a commit came from.
	add := func(revision string, fromPR bool) store.ModificationResult {
		res, err := s.InsertModification(ctx, store.Modification{
			MaterialID: coreMat, Revision: revision, Branch: "main", FromPullRequest: fromPR,
		})
		if err != nil {
			t.Fatalf("modification: %v", err)
		}
		return res
	}
	trigger := func() (string, error) {
		res, err := s.TriggerManualRun(ctx, store.TriggerManualRunInput{PipelineID: coreID})
		if err != nil {
			return "", err
		}
		return revisionOf(t, pool, res.RunID, coreMat), nil
	}

	add("pr1", true)
	if rev, err := trigger(); !errors.Is(err, store.ErrNoModificationForPipeline) {
		t.Fatalf("ran %q (%v), want ErrNoModificationForPipeline", rev, err)
	}
	add("main1", false)
	add("pr2", true)
	if rev, err := trigger(); err != nil || rev != "main1" {
		t.Fatalf("ran %q (%v), want main1", rev, err)
	}
	// The PR's commit reached the branch itself (fast-forward): it is trusted now.
	if res := add("pr2", false); res.Created {
		t.Fatal("expected the existing modification")
	}
	if rev, err := trigger(); err != nil || rev != "pr2" {
		t.Fatalf("ran %q (%v), want pr2", rev, err)
	}
	// And a PR opened later from that commit does not take the trust away.
	add("pr2", true)
	if rev, err := trigger(); err != nil || rev != "pr2" {
		t.Fatalf("ran %q (%v), want pr2", rev, err)
	}
}

// Before this, "run latest" could already have started a PR's commit as 'manual'.
func TestFanoutFromStage_SuppressesManualRunOfAPullRequestCommit(t *testing.T) {
	pool := dbtest.SetupPool(t)
	s, ctx := store.New(pool), context.Background()
	coreID, _, _, coreMat := seedFanoutProject(t, pool)
	mod, err := s.InsertModification(ctx, store.Modification{
		MaterialID: coreMat, Revision: "prsha", Branch: "feature/x", FromPullRequest: true,
	})
	if err != nil {
		t.Fatalf("modification: %v", err)
	}
	run, err := s.CreateRunFromModification(ctx, store.CreateRunFromModificationInput{
		PipelineID: coreID, MaterialID: coreMat, ModificationID: mod.ID, Revision: "prsha", Branch: "feature/x", Cause: "manual",
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	for _, st := range run.StageRuns {
		if got, err := s.FanoutFromStage(ctx, st.ID); err != nil || len(got) != 0 {
			t.Fatalf("fanout(%s) = %+v, %v; want nothing", st.Name, got, err)
		}
	}
}

func TestRunFromPullRequest_MalformedLineage(t *testing.T) {
	pool := dbtest.SetupPool(t)
	ctx := context.Background()
	coreID, _, _, coreMat := seedFanoutProject(t, pool)
	run, _ := greenRun(t, pool, coreID, coreMat, "manual", "sha1")
	for name, detail := range map[string]string{
		"empty": `{}`, "null": `null`, "not an object": `"x"`,
		"bad ids":          `{"upstream_run_id":"nope","modification_id":"99999999999999999999999"}`,
		"missing run":      `{"upstream_run_id":"00000000-0000-0000-0000-000000000001"}`,
		"points to itself": `{"upstream_run_id":"` + run.String() + `"}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := pool.Exec(ctx, `UPDATE runs SET cause_detail=$2 WHERE id=$1`, run, detail); err != nil {
				t.Fatalf("set: %v", err)
			}
			var got bool
			if err := pool.QueryRow(ctx, `SELECT run_from_pull_request($1)`, run).Scan(&got); err != nil || got {
				t.Fatalf("= %v, %v; want false", got, err)
			}
		})
	}
}

func TestCreatePRHeadRun_MarksTheModification(t *testing.T) {
	s, ctx, projectID, materialID, pool := seedPRHead(t)
	enablePRHead(t, s, ctx)
	if _, _, err := s.CreatePRHeadRun(ctx, prHeadInput(projectID, materialID, prHeadDef())); err != nil {
		t.Fatalf("create: %v", err)
	}
	if n := countRows(t, pool, ctx, `SELECT count(*) FROM modifications WHERE from_pull_request`); n != 1 {
		t.Fatalf("marked modifications = %d, want 1", n)
	}
}

func finishRun(t *testing.T, pool *pgxpool.Pool, runID uuid.UUID) (jobID uuid.UUID) {
	t.Helper()
	for _, q := range []string{
		`UPDATE job_runs SET status='success', finished_at=now() WHERE run_id=$1`,
		`UPDATE stage_runs SET status='success', finished_at=now() WHERE run_id=$1`,
		`UPDATE runs SET status='success', finished_at=now() WHERE id=$1`,
	} {
		if _, err := pool.Exec(context.Background(), q, runID); err != nil {
			t.Fatalf("finish: %v", err)
		}
	}
	if err := pool.QueryRow(context.Background(), `SELECT id FROM job_runs WHERE run_id=$1 LIMIT 1`, runID).Scan(&jobID); err != nil {
		t.Fatalf("job: %v", err)
	}
	return jobID
}

// Downstream runs created before the fanout was blocked still have cause 'upstream'.
func TestRerun_RefusesRunsDerivedFromAPullRequest(t *testing.T) {
	for _, tt := range []struct {
		cause   string
		derived bool // the run is a downstream of a run with this cause
		refused bool
	}{
		{"pull_request", true, true},
		{"webhook", true, false},
		{"pull_request", false, false},
	} {
		t.Run(tt.cause+map[bool]string{true: " downstream", false: " direct"}[tt.derived], func(t *testing.T) {
			pool := dbtest.SetupPool(t)
			s, ctx := store.New(pool), context.Background()
			coreID, apiID, _, coreMat := seedFanoutProject(t, pool)
			if _, err := s.InsertModification(ctx, store.Modification{
				MaterialID: coreMat, Revision: "sha1", Branch: "main", FromPullRequest: tt.cause == "pull_request",
			}); err != nil {
				t.Fatalf("modification: %v", err)
			}
			runID, _ := greenRun(t, pool, coreID, coreMat, tt.cause, "sha1")
			if tt.derived {
				down, created, err := s.CreateRunFromUpstream(ctx, store.CreateRunFromUpstreamInput{
					DownstreamPipelineID: apiID, DownstreamMaterialID: upstreamMaterial(t, pool, apiID), UpstreamRunID: runID,
					UpstreamPipelineName: "build-core", UpstreamStageName: "test",
				})
				if err != nil || !created {
					t.Fatalf("downstream: created=%v err=%v", created, err)
				}
				runID = down.RunID
			}
			jobID := finishRun(t, pool, runID)

			countRuns := func() (n int) {
				if err := pool.QueryRow(ctx, `SELECT count(*) FROM runs`).Scan(&n); err != nil {
					t.Fatalf("count: %v", err)
				}
				return n
			}
			before := countRuns()
			// A downstream run has no git material, so its full rerun never succeeds
			// here: only the reason matters.
			_, err := s.RerunRun(ctx, store.RerunRunInput{RunID: runID})
			if got := errors.Is(err, store.ErrRerunDerivedFromPR); got != tt.refused {
				t.Fatalf("full rerun: err = %v, want refused = %v", err, tt.refused)
			}
			if tt.refused && countRuns() != before {
				t.Fatal("a refused rerun created a run")
			}
			if !tt.derived {
				if err != nil {
					t.Fatalf("full rerun: %v", err)
				}
				var cause string
				if err := pool.QueryRow(ctx, `SELECT cause FROM runs ORDER BY created_at DESC LIMIT 1`).Scan(&cause); err != nil || cause != tt.cause {
					t.Fatalf("rerun cause = %q (%v), want %q", cause, err, tt.cause)
				}
			}

			_, err = s.RerunJob(ctx, store.RerunJobInput{JobRunID: jobID})
			if got := errors.Is(err, store.ErrRerunDerivedFromPR); got != tt.refused || (!tt.refused && err != nil) {
				t.Fatalf("job rerun: err = %v, want refused = %v", err, tt.refused)
			}
			var status, runStatus, cause string
			if err := pool.QueryRow(ctx, `SELECT j.status, r.status, r.cause FROM job_runs j JOIN runs r ON r.id=j.run_id WHERE j.id=$1`,
				jobID).Scan(&status, &runStatus, &cause); err != nil {
				t.Fatalf("job: %v", err)
			}
			if tt.refused && (status != "success" || runStatus != "success") {
				t.Fatalf("a refused rerun reopened the job (%s) or the run (%s)", status, runStatus)
			}
			if !tt.refused && status != "queued" {
				t.Fatalf("job status = %s, want queued", status)
			}
			if !tt.derived && cause != tt.cause {
				t.Fatalf("cause = %s: the run lost its pull request restrictions", cause)
			}
		})
	}
}

// originBackfill returns the statement the migration runs over existing runs.
func originBackfill(t *testing.T) string {
	t.Helper()
	b, err := fs.ReadFile(migrations.FS, "00099_pull_request_origin.sql")
	if err != nil {
		t.Fatalf("read migration: %v", err)
	}
	_, rest, ok := strings.Cut(string(b), "\nUPDATE runs")
	body, _, end := strings.Cut(rest, ";")
	if !ok || !end {
		t.Fatal("backfill of runs not found in the migration")
	}
	return "UPDATE runs" + body
}

// Removing the upstream pipeline from the project deletes its runs, and with them the
// chain that led to the pull request. The downstream must not become trusted again.
func TestRunFromPullRequest_SurvivesRemovalOfTheUpstreamPipeline(t *testing.T) {
	for cause, want := range map[string]bool{"pull_request": true, "webhook": false} {
		t.Run(cause, func(t *testing.T) {
			pool := dbtest.SetupPool(t)
			s, ctx := store.New(pool), context.Background()
			coreID, apiID, _, coreMat := seedFanoutProject(t, pool)
			upID, _ := greenRun(t, pool, coreID, coreMat, cause, "sha1")
			down, _, err := s.CreateRunFromUpstream(ctx, store.CreateRunFromUpstreamInput{
				DownstreamPipelineID: apiID, DownstreamMaterialID: upstreamMaterial(t, pool, apiID), UpstreamRunID: upID,
				UpstreamPipelineName: "build-core", UpstreamStageName: "test",
			})
			if err != nil {
				t.Fatalf("downstream: %v", err)
			}
			for _, q := range []string{originBackfill(t), `DELETE FROM pipelines WHERE name='build-core'`} {
				if _, err := pool.Exec(ctx, q); err != nil {
					t.Fatalf("%.30s: %v", q, err)
				}
			}
			run, err := s.GetRunForDispatch(ctx, down.RunID)
			if err != nil {
				t.Fatalf("run: %v", err)
			}
			if run.DerivedFromPullRequest != want {
				t.Fatalf("derived from a pull request = %v, want %v", run.DerivedFromPullRequest, want)
			}
		})
	}
}

package scheduler_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/gocdnext/gocdnext/server/internal/dbtest"
	"github.com/gocdnext/gocdnext/server/internal/deploysvc"
	"github.com/gocdnext/gocdnext/server/internal/grpcsrv"
	"github.com/gocdnext/gocdnext/server/internal/scheduler"
	"github.com/gocdnext/gocdnext/server/internal/store"
)

// Runs that were created from a pull request before the fanout was blocked are still
// queued as 'upstream' or 'manual', i.e. trusted. None of their jobs may start: not on
// an agent, not as a native deploy.
func TestDispatchRun_RefusesRunsDerivedFromAPullRequest(t *testing.T) {
	const viaModification = "modification"
	tests := []struct {
		name     string
		cause    string
		ancestor string // cause of the upstream run; viaModification = runs a PR's commit; "" = none
		refused  bool
	}{
		{"downstream of a pull request", "upstream", "pull_request", true},
		{"manual run of a downstream of a pull request", "manual", "pull_request", true},
		{"schedule of a pull request's commit", "schedule", viaModification, true},
		{"downstream of a push", "upstream", "webhook", false},
		{"downstream of the merge queue", "upstream", "merge_group", false},
		{"pull request itself", "pull_request", "", false},
		{"pull request running its own commit", "pull_request", viaModification, false},
	}
	for _, tt := range tests {
		for _, native := range []bool{false, true} {
			name := tt.name + "/agent"
			if native {
				name = tt.name + "/native deploy"
			}
			t.Run(name, func(t *testing.T) {
				pool := dbtest.SetupPool(t)
				s, ctx := store.New(pool), context.Background()
				sessions, syncer := grpcsrv.NewSessionStore(), &fakeSyncer{}
				sched := scheduler.New(s, sessions, quietLogger(), testDSN).
					WithNativeDeployer(deploysvc.NewNativeDeployer(syncer, s, quietLogger()))
				runID, jobID := seedDeployRunVersioned(t, pool, "derived", "")
				if native {
					registerDeployTarget(t, s, projectIDForSlug(t, pool, "derived"), "prod", "trigger")
				}

				detail := `{}`
				switch tt.ancestor {
				case "":
				case viaModification:
					var id string
					if err := pool.QueryRow(ctx, `INSERT INTO modifications (material_id, revision, branch, from_pull_request)
						SELECT id, 'prsha', 'feature', true FROM materials LIMIT 1 RETURNING id::text`).Scan(&id); err != nil {
						t.Fatalf("modification: %v", err)
					}
					detail = `{"modification_id":` + id + `}`
				default:
					var id uuid.UUID
					if err := pool.QueryRow(ctx, `INSERT INTO runs (pipeline_id, counter, cause, cause_detail, status, revisions, definition)
						SELECT pipeline_id, counter+1, $2, '{}', 'success', revisions, definition FROM runs WHERE id=$1 RETURNING id`,
						runID, tt.ancestor).Scan(&id); err != nil {
						t.Fatalf("ancestor: %v", err)
					}
					detail = `{"upstream_run_id":"` + id.String() + `"}`
				}
				if _, err := pool.Exec(ctx, `UPDATE runs SET cause=$2, cause_detail=$3 WHERE id=$1`, runID, tt.cause, detail); err != nil {
					t.Fatalf("origin: %v", err)
				}
				sess := sessions.CreateSession(seedAgentRow(t, pool, "agent"), nil, 1, 0)
				markReady(t, sessions, sess.ID)

				sched.DispatchRun(ctx, runID)

				var status, jobErr, runStatus string
				var agent *uuid.UUID
				if err := pool.QueryRow(ctx, `SELECT j.status, COALESCE(j.error,''), j.agent_id, r.status
					FROM job_runs j JOIN runs r ON r.id=j.run_id WHERE j.id=$1`, jobID).Scan(&status, &jobErr, &agent, &runStatus); err != nil {
					t.Fatalf("job: %v", err)
				}
				if !tt.refused {
					if status != "running" || (agent == nil) != native || (syncer.calls == 1) != native {
						t.Fatalf("status=%s agent=%v syncs=%d error=%q, want it running", status, agent, syncer.calls, jobErr)
					}
					return
				}
				if agent != nil || syncer.calls != 0 {
					t.Fatalf("agent=%v syncs=%d, want nothing started", agent, syncer.calls)
				}
				if status != "failed" || runStatus != "failed" || !strings.Contains(jobErr, "pull request") {
					t.Fatalf("job=%s run=%s error=%q, want both failed citing the pull request", status, runStatus, jobErr)
				}
			})
		}
	}
}

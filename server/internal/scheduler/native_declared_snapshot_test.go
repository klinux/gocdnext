package scheduler_test

import (
	"context"
	"strings"
	"testing"

	"github.com/gocdnext/gocdnext/server/internal/dbtest"
	"github.com/gocdnext/gocdnext/server/internal/deploysvc"
	"github.com/gocdnext/gocdnext/server/internal/grpcsrv"
	"github.com/gocdnext/gocdnext/server/internal/scheduler"
	"github.com/gocdnext/gocdnext/server/internal/store"
)

// A run keeps the jobs it was created with, but where a deploy goes is
// administrative: an old run (a late approval, a job rerun) must not put back the
// target its own definition declared before the pipeline moved to another one.
func TestDispatchRun_OldRunDoesNotRestoreAnOldDeployTarget(t *testing.T) {
	tests := []struct {
		name, current   string // deploy spec the pipeline has NOW
		registered      bool
		wantStatus      string
		wantSyncs       int
		wantApplication string
	}{
		{
			name:       "pipeline declares another target",
			current:    `{"Environment":"prod","Target":{"Cluster":"prod-cluster","Application":"current","SyncMode":"trigger"}}`,
			registered: true, wantStatus: "running", wantSyncs: 1, wantApplication: "current",
		},
		{
			name: "pipeline stopped declaring, registered target governs", current: `{"Environment":"prod"}`,
			registered: true, wantStatus: "running", wantSyncs: 1, wantApplication: "checkout",
		},
		{
			name:       "declaration now belongs to another environment",
			current:    `{"Environment":"staging","Target":{"Cluster":"prod-cluster","Application":"staging-app","SyncMode":"trigger"}}`,
			registered: true, wantStatus: "running", wantSyncs: 1, wantApplication: "checkout",
		},
		{
			// Falling through to the agent would run a job that never described a
			// deploy of its own and report it as one.
			name: "no target left", current: `{"Environment":"prod"}`, wantStatus: "failed",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pool := dbtest.SetupPool(t)
			s := store.New(pool)
			sessions := grpcsrv.NewSessionStore()
			syncer := &fakeSyncer{}
			sched := scheduler.New(s, sessions, quietLogger(), testDSN).
				WithNativeDeployer(deploysvc.NewNativeDeployer(syncer, s, quietLogger()).
					WithRegistrar(deploysvc.New(acceptingProvider{}, s)))
			ctx := context.Background()

			runID, jobID := seedDeployRunVersioned(t, pool, "old-target", "")
			projectID := projectIDForSlug(t, pool, "old-target")
			if tt.registered {
				registerDeployTarget(t, s, projectID, "prod", "trigger")
			}
			if _, err := pool.Exec(ctx, `UPDATE runs SET definition = jsonb_set(definition, '{Jobs,0,Deploy,Target}',
				'{"Cluster":"prod-cluster","Application":"old","SyncMode":"trigger"}') WHERE id=$1`, runID); err != nil {
				t.Fatalf("snapshot target: %v", err)
			}
			if _, err := pool.Exec(ctx, `UPDATE pipelines SET definition = jsonb_set(definition, '{Jobs,0,Deploy}', $2::jsonb)
				WHERE id=(SELECT pipeline_id FROM runs WHERE id=$1)`, runID, tt.current); err != nil {
				t.Fatalf("current target: %v", err)
			}
			sess := sessions.CreateSession(seedAgentRow(t, pool, "old-target-agent"), nil, 1, 0)
			markReady(t, sessions, sess.ID)

			sched.DispatchRun(ctx, runID)

			assertNoAssignment(t, sess)
			var status, jobErr string
			if err := pool.QueryRow(ctx, `SELECT status, COALESCE(error,'') FROM job_runs WHERE id=$1`, jobID).
				Scan(&status, &jobErr); err != nil {
				t.Fatalf("job: %v", err)
			}
			if status != tt.wantStatus || syncer.calls != tt.wantSyncs {
				t.Fatalf("status = %q (%q) syncs = %d, want %q and %d", status, jobErr, syncer.calls, tt.wantStatus, tt.wantSyncs)
			}
			if tt.wantStatus == "failed" && !strings.Contains(jobErr, "none is registered") {
				t.Fatalf("error = %q, want the missing target", jobErr)
			}
			if got := registeredApplication(t, s, projectID, "prod"); got != tt.wantApplication {
				t.Fatalf("registered application = %q, want %q", got, tt.wantApplication)
			}
		})
	}
}

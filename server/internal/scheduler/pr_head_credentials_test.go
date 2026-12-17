package scheduler_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/gocdnext/gocdnext/server/internal/crypto"
	"github.com/gocdnext/gocdnext/server/internal/dbtest"
	"github.com/gocdnext/gocdnext/server/internal/deploy"
	"github.com/gocdnext/gocdnext/server/internal/deploysvc"
	"github.com/gocdnext/gocdnext/server/internal/grpcsrv"
	"github.com/gocdnext/gocdnext/server/internal/scheduler"
	"github.com/gocdnext/gocdnext/server/internal/store"
	"github.com/gocdnext/gocdnext/server/pkg/domain"
)

const (
	prHeadDetail = `{"pr_number":7,"config_source":"pr_head"}`
	prBaseDetail = `{"pr_number":7}`
)

// A PR-head run's jobs are written by the PR author, so `cluster:` must not hand
// them a kubeconfig. Runs on the base branch's definition are unaffected.
func TestResolveClusterKubeconfig_RefusesPRHeadRuns(t *testing.T) {
	pool := dbtest.SetupPool(t)
	s := store.New(pool)
	cipher, err := crypto.NewCipherFromHex(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatalf("cipher: %v", err)
	}
	s.SetAuthCipher(cipher)
	ctx := context.Background()

	const token = "cluster-bearer-token"
	if _, err := s.InsertCluster(ctx, cipher, store.ClusterInput{
		Name: "prod", AuthType: store.ClusterAuthKubeconfig,
		Credential: `apiVersion: v1
kind: Config
current-context: prod
clusters: [{name: prod, cluster: {server: "https://k8s.example.com"}}]
contexts: [{name: prod, context: {cluster: prod, user: ci}}]
users: [{name: ci, user: {token: ` + token + `}}]
`,
	}); err != nil {
		t.Fatalf("insert cluster: %v", err)
	}
	sched := scheduler.New(s, grpcsrv.NewSessionStore(), quietLogger(), "")

	tests := []struct {
		name, cluster, cause, detail string
		wantRefused, wantKubeconfig  bool
	}{
		{"pr-head run is refused", "prod", "pull_request", prHeadDetail, true, false},
		{"pr-head run cannot probe cluster names", "no-such-cluster", "pull_request", prHeadDetail, true, false},
		{"pr-head run without cluster dispatches", "", "pull_request", prHeadDetail, false, false},
		{"pr run on the base definition resolves", "prod", "pull_request", prBaseDetail, false, true},
		{"push run resolves", "prod", "webhook", "", false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			def, err := json.Marshal(domain.Pipeline{
				Stages: []string{"deploy"},
				Jobs:   []domain.Job{{Name: "ship", Stage: "deploy", Cluster: tt.cluster}},
			})
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			run := store.RunForDispatch{
				ProjectID: uuid.New(), Definition: def, Cause: tt.cause,
				CauseDetail: json.RawMessage(tt.detail),
			}
			kc, masks, err := scheduler.ResolveClusterKubeconfigForTest(sched, ctx, run, store.DispatchableJob{Name: "ship"})
			if tt.wantRefused {
				if err == nil || !strings.Contains(err.Error(), "pull request") {
					t.Fatalf("err = %v, want a pull request refusal", err)
				}
				if kc != "" || masks != nil {
					t.Fatal("a refused run must not receive credential material")
				}
				return
			}
			if err != nil {
				t.Fatalf("resolve: %v", err)
			}
			if got := strings.Contains(kc, token); got != tt.wantKubeconfig {
				t.Fatalf("kubeconfig resolved = %v, want %v", got, tt.wantKubeconfig)
			}
		})
	}
}

// acceptingProvider validates any Application, so a declared target that got as
// far as the reconcile would really be written.
type acceptingProvider struct{}

func (acceptingProvider) ValidateSingleSource(context.Context, deploy.DeploymentTarget) error {
	return nil
}

// registeredApplication returns the environment's registered ArgoCD Application,
// or "" when it has no target.
func registeredApplication(t *testing.T, s *store.Store, projectID uuid.UUID, env string) string {
	t.Helper()
	target, err := s.ResolveDeployTarget(context.Background(), projectID, env)
	if errors.Is(err, store.ErrDeployTargetNotFound) {
		return ""
	}
	if err != nil {
		t.Fatalf("resolve deploy target: %v", err)
	}
	return target.Application
}

// A native deploy is driven by the server's own hub credential, so a PR-head run
// reaching it would sync the PR's revision into a registered environment.
func TestDispatchRun_PRHeadNativeDeploy(t *testing.T) {
	tests := []struct {
		name               string
		detail             string
		registered         bool
		declared           bool
		wantStatus         string
		wantSyncs          int
		wantAgentDispatch  bool
		wantRefusalInError bool
		wantApplication    string // registered target after dispatch; "" = none
	}{
		{name: "registered target refused", detail: prHeadDetail, registered: true, wantStatus: "failed", wantRefusalInError: true, wantApplication: "checkout"},
		{name: "declared target refused and not created", detail: prHeadDetail, declared: true, wantStatus: "failed", wantRefusalInError: true},
		{name: "declared target refused and registered one untouched", detail: prHeadDetail, registered: true, declared: true, wantStatus: "failed", wantRefusalInError: true, wantApplication: "checkout"},
		{name: "tracking-only deploy still reaches the agent", detail: prHeadDetail, wantStatus: "running", wantAgentDispatch: true},
		{name: "base-definition pr run still deploys", detail: prBaseDetail, registered: true, wantStatus: "running", wantSyncs: 1, wantApplication: "checkout"},
		// Control: the same declaration DOES rewrite the target when it is allowed
		// through, so the "untouched" cases above can't pass vacuously.
		{name: "base-definition declared target reconciles", detail: prBaseDetail, registered: true, declared: true, wantStatus: "running", wantSyncs: 1, wantApplication: "from-yaml"},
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

			runID, jobID := seedDeployRunVersioned(t, pool, "pr-head-native", "")
			if _, err := pool.Exec(ctx,
				`UPDATE runs SET cause='pull_request', cause_detail=$2 WHERE id=$1`, runID, tt.detail); err != nil {
				t.Fatalf("mark pr run: %v", err)
			}
			projectID := projectIDForSlug(t, pool, "pr-head-native")
			if tt.registered {
				registerDeployTarget(t, s, projectID, "prod", "trigger")
			} else if _, err := s.InsertCluster(ctx, nil, store.ClusterInput{
				Name: "prod-cluster", AuthType: store.ClusterAuthInCluster,
			}); err != nil {
				t.Fatalf("insert cluster: %v", err)
			}
			if tt.declared {
				// The job comes from the snapshot and the current target from the
				// pipeline, so a declaration in force is in both.
				for _, q := range []string{
					`UPDATE runs SET definition = jsonb_set(definition, '{Jobs,0,Deploy,Target}', $2::jsonb) WHERE id=$1 AND definition IS NOT NULL`,
					`UPDATE pipelines SET definition = jsonb_set(definition, '{Jobs,0,Deploy,Target}', $2::jsonb) WHERE id=(SELECT pipeline_id FROM runs WHERE id=$1)`,
				} {
					if _, err := pool.Exec(ctx, q, runID,
						`{"Cluster":"prod-cluster","Application":"from-yaml","SyncMode":"trigger"}`); err != nil {
						t.Fatalf("declare target: %v", err)
					}
				}
			}
			agentID := seedAgentRow(t, pool, "pr-head-agent")
			sess := sessions.CreateSession(agentID, nil, 1, 0)
			markReady(t, sessions, sess.ID)

			sched.DispatchRun(ctx, runID)

			var status, jobErr string
			var agent *uuid.UUID
			if err := pool.QueryRow(ctx,
				`SELECT status, COALESCE(error,''), agent_id FROM job_runs WHERE id=$1`, jobID).Scan(&status, &jobErr, &agent); err != nil {
				t.Fatalf("job row: %v", err)
			}
			if status != tt.wantStatus {
				t.Fatalf("status = %q (error %q), want %q", status, jobErr, tt.wantStatus)
			}
			if syncer.calls != tt.wantSyncs {
				t.Fatalf("syncs = %d, want %d", syncer.calls, tt.wantSyncs)
			}
			if (agent != nil) != tt.wantAgentDispatch {
				t.Fatalf("dispatched to agent = %v, want %v", agent != nil, tt.wantAgentDispatch)
			}
			if got := strings.Contains(jobErr, "pull request"); got != tt.wantRefusalInError {
				t.Fatalf("error = %q, refusal expected = %v", jobErr, tt.wantRefusalInError)
			}
			if got := registeredApplication(t, s, projectID, "prod"); got != tt.wantApplication {
				t.Fatalf("registered application = %q, want %q", got, tt.wantApplication)
			}
		})
	}
}

package scheduler_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	gocdnextv1 "github.com/gocdnext/gocdnext/proto/gen/go/gocdnext/v1"
	"github.com/gocdnext/gocdnext/server/internal/crypto"
	"github.com/gocdnext/gocdnext/server/internal/dbtest"
	"github.com/gocdnext/gocdnext/server/internal/deploysvc"
	"github.com/gocdnext/gocdnext/server/internal/grpcsrv"
	"github.com/gocdnext/gocdnext/server/internal/scheduler"
	"github.com/gocdnext/gocdnext/server/internal/secrets"
	"github.com/gocdnext/gocdnext/server/internal/store"
	"github.com/gocdnext/gocdnext/server/pkg/domain"
)

const snapshotRepo = "https://github.com/org/snap"

// snapEnv is a scheduler with one ready agent over a project that has a single
// pipeline, so a test can change the pipeline after a run was created.
type snapEnv struct {
	t          *testing.T
	ctx        context.Context
	pool       *pgxpool.Pool
	s          *store.Store
	cipher     *crypto.Cipher
	sched      *scheduler.Scheduler
	sess       *grpcsrv.Session
	agentID    uuid.UUID
	projectID  uuid.UUID
	pipelineID uuid.UUID
	materialID uuid.UUID
}

func snapPipeline(jobs ...domain.Job) domain.Pipeline {
	return domain.Pipeline{
		Name: "ci", Stages: []string{"build"}, Jobs: jobs,
		Materials: []domain.Material{{
			Type: domain.MaterialGit, Fingerprint: domain.GitFingerprint(snapshotRepo, "main"), AutoUpdate: true,
			Git: &domain.GitMaterial{URL: snapshotRepo, Branch: "main", Events: []string{"push", "pull_request"}},
		}},
	}
}

func snapJob(name, image, script string) domain.Job {
	return domain.Job{Name: name, Stage: "build", Image: image, Tasks: []domain.Task{{Script: script}}}
}

func newSnapEnv(t *testing.T, p domain.Pipeline) *snapEnv {
	t.Helper()
	pool := dbtest.SetupPool(t)
	s := store.New(pool)
	cipher, err := crypto.NewCipherFromHex(strings.Repeat("cd", 32))
	if err != nil {
		t.Fatalf("cipher: %v", err)
	}
	s.SetAuthCipher(cipher)
	resolver, err := secrets.NewDBResolver(s, cipher)
	if err != nil {
		t.Fatalf("resolver: %v", err)
	}
	sessions := grpcsrv.NewSessionStore()
	e := &snapEnv{
		t: t, ctx: context.Background(), pool: pool, s: s, cipher: cipher,
		sched: scheduler.New(s, sessions, quietLogger(), testDSN).WithSecretResolver(resolver).WithCipher(cipher),
	}
	e.apply(p)
	if err := pool.QueryRow(e.ctx, `SELECT pl.id, pl.project_id, m.id FROM pipelines pl JOIN materials m ON m.pipeline_id = pl.id`).
		Scan(&e.pipelineID, &e.projectID, &e.materialID); err != nil {
		t.Fatalf("ids: %v", err)
	}
	e.agentID = seedAgentRow(t, pool, "snap-agent")
	e.sess = sessions.CreateSession(e.agentID, nil, 20, 0)
	markReady(t, sessions, e.sess.ID)
	return e
}

func (e *snapEnv) apply(p domain.Pipeline) {
	e.t.Helper()
	if _, err := e.s.ApplyProject(e.ctx, store.ApplyProjectInput{
		Slug: "snap", Name: "Snap", Pipelines: []*domain.Pipeline{&p},
	}); err != nil {
		e.t.Fatalf("apply: %v", err)
	}
}

func (e *snapEnv) run(revision string) store.RunCreated {
	e.t.Helper()
	mod, err := e.s.InsertModification(e.ctx, store.Modification{
		MaterialID: e.materialID, Revision: revision, Branch: "main",
	})
	if err != nil {
		e.t.Fatalf("modification: %v", err)
	}
	res, err := e.s.CreateRunFromModification(e.ctx, store.CreateRunFromModificationInput{
		PipelineID: e.pipelineID, MaterialID: e.materialID, ModificationID: mod.ID, Revision: revision, Branch: "main",
		Provider: "github", Delivery: revision, TriggeredBy: "system:webhook",
	})
	if err != nil {
		e.t.Fatalf("create run: %v", err)
	}
	return res
}

func (e *snapEnv) prHeadRun(def domain.Pipeline) store.RunCreated {
	e.t.Helper()
	if err := e.s.SetProjectTrustSameRepoPRConfigBySlug(e.ctx, "snap", true); err != nil {
		e.t.Fatalf("trust pr config: %v", err)
	}
	res, created, err := e.s.CreatePRHeadRun(e.ctx, store.CreatePRHeadRunInput{
		MaterialID: e.materialID, ProjectID: e.projectID, RawDef: def,
		Revision: "headsha01", Branch: "feature/x", Provider: "github", Delivery: "pr-1",
	})
	if err != nil || !created {
		e.t.Fatalf("create pr-head run: created=%v err=%v", created, err)
	}
	return res
}

// dispatch runs one tick and returns the assignment it pushed, or nil.
func (e *snapEnv) dispatch(runID uuid.UUID) *gocdnextv1.JobAssignment {
	e.t.Helper()
	e.sched.DispatchRun(e.ctx, runID)
	select {
	case msg := <-e.sess.Out():
		return msg.GetAssign()
	default:
		return nil
	}
}

func (e *snapEnv) mustDispatch(runID uuid.UUID) *gocdnextv1.JobAssignment {
	e.t.Helper()
	a := e.dispatch(runID)
	if a == nil {
		e.t.Fatalf("nothing dispatched; jobs: %s", e.jobs(runID))
	}
	return a
}

func (e *snapEnv) complete(jobID uuid.UUID, status string) {
	e.t.Helper()
	var attempt int32
	if err := e.pool.QueryRow(e.ctx, `SELECT attempt FROM job_runs WHERE id=$1`, jobID).Scan(&attempt); err != nil {
		e.t.Fatalf("attempt: %v", err)
	}
	if _, ok, err := e.s.CompleteJob(e.ctx, store.CompleteJobInput{
		JobRunID: jobID, Status: status, ExpectedAgentID: e.agentID, ExpectedAttempt: attempt,
	}); err != nil || !ok {
		e.t.Fatalf("complete job: ok=%v err=%v", ok, err)
	}
	// What the JobResult handler does to the in-memory session.
	e.sess.ClearAssignment(jobID)
	e.sess.DecRunning()
}

func (e *snapEnv) jobState(jobID uuid.UUID) (status, jobErr string) {
	e.t.Helper()
	if err := e.pool.QueryRow(e.ctx, `SELECT status, COALESCE(error,'') FROM job_runs WHERE id=$1`, jobID).
		Scan(&status, &jobErr); err != nil {
		e.t.Fatalf("job state: %v", err)
	}
	return status, jobErr
}

func (e *snapEnv) runStatus(runID uuid.UUID) (status string) {
	e.t.Helper()
	if err := e.pool.QueryRow(e.ctx, `SELECT status FROM runs WHERE id=$1`, runID).Scan(&status); err != nil {
		e.t.Fatalf("run status: %v", err)
	}
	return status
}

func (e *snapEnv) jobs(runID uuid.UUID) (out string) {
	_ = e.pool.QueryRow(e.ctx,
		`SELECT string_agg(name || '=' || status || ' ' || COALESCE(error,''), '; ') FROM job_runs WHERE run_id=$1`, runID).Scan(&out)
	return out
}

func assignmentScript(a *gocdnextv1.JobAssignment) string {
	var b strings.Builder
	for _, t := range a.GetTasks() {
		b.WriteString(t.GetScript())
	}
	return b.String()
}

func wantJob(t *testing.T, a *gocdnextv1.JobAssignment, image, script string) {
	t.Helper()
	if a.GetImage() != image || assignmentScript(a) != script {
		t.Fatalf("dispatched image=%q script=%q, want image=%q script=%q", a.GetImage(), assignmentScript(a), image, script)
	}
}

func TestDispatchRun_UsesTheRunSnapshot(t *testing.T) {
	old := snapPipeline(snapJob("compile", "alpine:3.19", "old"))
	old.Variables = map[string]string{"MODE": "old"}
	old.Services = []domain.Service{{Name: "db", Image: "postgres:15"}}
	e := newSnapEnv(t, old)
	run := e.run("rev1")

	changed := snapPipeline(snapJob("compile", "alpine:3.20", "new"))
	changed.Variables = map[string]string{"MODE": "new"}
	changed.Services = []domain.Service{{Name: "db", Image: "postgres:17"}}
	e.apply(changed)

	a := e.mustDispatch(run.RunID)
	wantJob(t, a, "alpine:3.19", "old")
	if got := a.GetEnv()["MODE"]; got != "old" {
		t.Errorf("variable MODE = %q, want old", got)
	}
	if svcs := a.GetServices(); len(svcs) != 1 || svcs[0].GetImage() != "postgres:15" {
		t.Errorf("services = %v, want postgres:15", svcs)
	}

	// A job rerun stays inside the run, so it keeps the run's definition.
	e.complete(run.JobRuns[0].ID, "success")
	if _, err := e.s.RerunJob(e.ctx, store.RerunJobInput{JobRunID: run.JobRuns[0].ID}); err != nil {
		t.Fatalf("rerun job: %v", err)
	}
	wantJob(t, e.mustDispatch(run.RunID), "alpine:3.19", "old")
	e.complete(run.JobRuns[0].ID, "success")

	// A full rerun is a new run, so it captures the current definition.
	fresh, err := e.s.RerunRun(e.ctx, store.RerunRunInput{RunID: run.RunID})
	if err != nil {
		t.Fatalf("rerun run: %v", err)
	}
	wantJob(t, e.mustDispatch(fresh.RunID), "alpine:3.20", "new")
}

// Runs created before runs.definition existed carry '{}'. They have nothing else
// to execute from, so they keep using the pipeline's definition.
func TestDispatchRun_WithoutSnapshotUsesThePipeline(t *testing.T) {
	e := newSnapEnv(t, snapPipeline(snapJob("compile", "alpine:3.19", "make")))
	run := e.run("rev1")
	if _, err := e.pool.Exec(e.ctx, `UPDATE runs SET definition='{}'::jsonb WHERE id=$1`, run.RunID); err != nil {
		t.Fatalf("clear snapshot: %v", err)
	}
	wantJob(t, e.mustDispatch(run.RunID), "alpine:3.19", "make")
}

func TestDispatchRun_PRHeadRunsThePRScript(t *testing.T) {
	e := newSnapEnv(t, snapPipeline(snapJob("compile", "alpine:3.19", "base")))
	// "extra" exists only in the PR, so dispatch can't find it in the base either.
	run := e.prHeadRun(snapPipeline(snapJob("extra", "alpine:3.20", "from-the-pr")))
	wantJob(t, e.mustDispatch(run.RunID), "alpine:3.20", "from-the-pr")
}

// The refusals must hold for a job that exists only in the PR, which is the case
// dispatch could not reach while it read the pipeline's definition.
func TestDispatchRun_PRHeadGetsNoDeployCredentials(t *testing.T) {
	tests := []struct {
		name string
		job  func(*domain.Job)
	}{
		{"kubeconfig", func(j *domain.Job) { j.Cluster = "prod-cluster" }},
		{"native deploy", func(j *domain.Job) { j.Deploy = &domain.DeploySpec{Environment: "prod"} }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newSnapEnv(t, snapPipeline(snapJob("compile", "alpine:3.19", "base")))
			syncer := &fakeSyncer{}
			e.sched.WithNativeDeployer(deploysvc.NewNativeDeployer(syncer, e.s, quietLogger()))
			registerDeployTarget(t, e.s, e.projectID, "prod", "trigger")
			job := snapJob("extra", "alpine:3.19", "steal")
			tt.job(&job)
			run := e.prHeadRun(snapPipeline(job))
			if a := e.dispatch(run.RunID); a != nil {
				t.Fatalf("dispatched %v", a)
			}
			if status, jobErr := e.jobState(run.JobRuns[0].ID); status != "failed" || !strings.Contains(jobErr, "pull request") {
				t.Fatalf("job = %q %q, want a pull request refusal", status, jobErr)
			}
			if syncer.calls != 0 {
				t.Fatalf("syncs = %d, want 0", syncer.calls)
			}
		})
	}
}

func TestDispatchRun_JobMissingFromTheDefinitionFails(t *testing.T) {
	tests := []struct{ name, definition, wantErr string }{
		{"job absent", `jsonb_set(definition, '{Jobs}', '[]')`, `job "compile" is not in this run's definition`},
		{"undecodable definition", `'"garbage"'::jsonb`, "definition"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newSnapEnv(t, snapPipeline(snapJob("compile", "alpine:3.19", "make")))
			run := e.run("rev1")
			if _, err := e.pool.Exec(e.ctx, `UPDATE runs SET definition=`+tt.definition+` WHERE id=$1`, run.RunID); err != nil {
				t.Fatalf("edit snapshot: %v", err)
			}
			if a := e.dispatch(run.RunID); a != nil {
				t.Fatalf("dispatched %v", a)
			}
			status, jobErr := e.jobState(run.JobRuns[0].ID)
			if status != "failed" || !strings.Contains(jobErr, tt.wantErr) {
				t.Fatalf("job = %q %q, want failed with %q", status, jobErr, tt.wantErr)
			}
			if got := e.runStatus(run.RunID); got != "failed" {
				t.Fatalf("run = %q, want failed", got)
			}
		})
	}
}

func notifier(on domain.NotificationTrigger, uses, channel string) domain.Notification {
	return domain.Notification{On: on, Uses: uses, With: map[string]string{"channel": channel}}
}

func notificationJob(t *testing.T, run store.RunCreated, idx int) uuid.UUID {
	t.Helper()
	for _, j := range run.JobRuns {
		if j.Name == domain.NotificationJobName(idx) {
			return j.ID
		}
	}
	t.Fatalf("run has no notification %d: %+v", idx, run.JobRuns)
	return uuid.Nil
}

// The notification is dispatched, and from the spec the run captured: whether it
// came from the pipeline or was inherited from the project, and whatever was
// changed since.
func TestDispatchRun_NotificationUsesTheSpecCapturedByTheRun(t *testing.T) {
	for _, source := range []string{"pipeline", "project"} {
		t.Run(source, func(t *testing.T) {
			set := func(e *snapEnv, p domain.Pipeline, ns []domain.Notification) {
				if source == "pipeline" {
					p.Notifications = ns
					e.apply(p)
					return
				}
				if err := e.s.SetProjectNotifications(e.ctx, e.projectID, ns); err != nil {
					t.Fatalf("project notifications: %v", err)
				}
			}
			base := snapPipeline(snapJob("compile", "alpine:3.19", "make"))
			e := newSnapEnv(t, base)
			if _, err := e.s.SetSecret(e.ctx, e.cipher, store.SecretSet{
				ProjectID: e.projectID, Name: "HOOK", Value: []byte("hook-value"),
			}); err != nil {
				t.Fatalf("secret: %v", err)
			}
			captured := notifier(domain.NotifyOnAlways, "example.com/notify@v1", "old")
			captured.Secrets = []string{"HOOK"}
			set(e, base, []domain.Notification{captured})
			run := e.run("rev1")
			set(e, base, []domain.Notification{
				notifier(domain.NotifyOnFailure, "example.com/other@v2", "new"),
			})

			e.mustDispatch(run.RunID)
			e.complete(run.JobRuns[0].ID, "success")
			a := e.mustDispatch(run.RunID)
			if a.GetImage() != "example.com/notify:v1" {
				t.Errorf("image = %q, want example.com/notify:v1", a.GetImage())
			}
			var channel string
			for _, task := range a.GetTasks() {
				channel += task.GetPlugin().GetSettings()["channel"]
			}
			if channel != "old" {
				t.Errorf("channel = %q, want old", channel)
			}
			if a.GetEnv()["HOOK"] != "hook-value" {
				t.Errorf("declared secret was not injected")
			}
			e.complete(notificationJob(t, run, 0), "success")
			if got := e.runStatus(run.RunID); got != "success" {
				t.Errorf("run = %q, want success", got)
			}
		})
	}
}

// Removing the project's notifications must not strand a run that already has one.
func TestDispatchRun_NotificationSurvivesRemoval(t *testing.T) {
	e := newSnapEnv(t, snapPipeline(snapJob("compile", "alpine:3.19", "make")))
	if err := e.s.SetProjectNotifications(e.ctx, e.projectID, []domain.Notification{
		notifier(domain.NotifyOnAlways, "example.com/notify@v1", "old"),
	}); err != nil {
		t.Fatalf("set: %v", err)
	}
	run := e.run("rev1")
	if err := e.s.SetProjectNotifications(e.ctx, e.projectID, nil); err != nil {
		t.Fatalf("clear: %v", err)
	}
	e.mustDispatch(run.RunID)
	e.complete(run.JobRuns[0].ID, "failed")
	if a := e.mustDispatch(run.RunID); a.GetImage() != "example.com/notify:v1" {
		t.Fatalf("image = %q", a.GetImage())
	}
}

func TestDispatchRun_NotificationMissingFromTheDefinitionFails(t *testing.T) {
	p := snapPipeline(snapJob("compile", "alpine:3.19", "make"))
	p.Notifications = []domain.Notification{notifier(domain.NotifyOnAlways, "example.com/notify@v1", "x")}
	e := newSnapEnv(t, p)
	run := e.run("rev1")
	if _, err := e.pool.Exec(e.ctx, `UPDATE runs SET definition=jsonb_set(definition, '{Notifications}', '[]') WHERE id=$1`, run.RunID); err != nil {
		t.Fatalf("edit snapshot: %v", err)
	}
	e.mustDispatch(run.RunID)
	e.complete(run.JobRuns[0].ID, "success")
	if a := e.dispatch(run.RunID); a != nil {
		t.Fatalf("dispatched %v", a)
	}
	if status, jobErr := e.jobState(notificationJob(t, run, 0)); status != "failed" || jobErr == "" {
		t.Fatalf("notification = %q %q, want failed with a reason", status, jobErr)
	}
	// A notification never decides the outcome of the run.
	if got := e.runStatus(run.RunID); got != "success" {
		t.Fatalf("run = %q, want success", got)
	}
}

// Notifications were never dispatched before, so upgraded servers hold runs whose
// notification has been queued for weeks. Those must close without being sent.
func TestDispatchRun_StaleNotificationIsSkipped(t *testing.T) {
	tests := []struct {
		name  string
		age   time.Duration
		rerun bool
		sent  bool
	}{
		{"recent", 23 * time.Hour, false, true},
		{"stale", 25 * time.Hour, false, false},
		{"stale but explicitly rerun", 25 * time.Hour, true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := snapPipeline(snapJob("compile", "alpine:3.19", "make"))
			p.Notifications = []domain.Notification{notifier(domain.NotifyOnAlways, "example.com/notify@v1", "x")}
			e := newSnapEnv(t, p)
			run := e.run("rev1")
			e.mustDispatch(run.RunID)
			e.complete(run.JobRuns[0].ID, "success")
			if _, err := e.pool.Exec(e.ctx, `UPDATE job_runs SET finished_at = NOW() - make_interval(secs => $2) WHERE id=$1`,
				run.JobRuns[0].ID, tt.age.Seconds()); err != nil {
				t.Fatalf("age: %v", err)
			}
			notif := notificationJob(t, run, 0)
			if tt.rerun {
				if a := e.dispatch(run.RunID); a != nil {
					t.Fatalf("dispatched before the rerun: %v", a)
				}
				if _, err := e.s.RerunJob(e.ctx, store.RerunJobInput{JobRunID: notif}); err != nil {
					t.Fatalf("rerun: %v", err)
				}
			}
			a := e.dispatch(run.RunID)
			if (a != nil) != tt.sent {
				t.Fatalf("sent = %v, want %v (%s)", a != nil, tt.sent, e.jobs(run.RunID))
			}
			if !tt.sent {
				if status, _ := e.jobState(notif); status != "skipped" {
					t.Fatalf("notification = %q, want skipped", status)
				}
				if got := e.runStatus(run.RunID); got != "success" {
					t.Fatalf("run = %q, want success", got)
				}
			}
		})
	}
}

// A pull request's code runs in the job, whether the PR's own config or the base
// branch's wrote it, so a PR run only gets profile secrets that were explicitly
// exposed to pull requests.
func TestDispatchRun_PRProfileSecrets(t *testing.T) {
	const literal = "literal-profile-secret"
	tests := []struct {
		name, profile, value string
		trigger              string // "head", "base" (pull_request cause) or another cause
		dispatched           bool
	}{
		{"head: literal in the named profile", "ci-pool", literal, "head", false},
		{"head: literal in the default profile", "default", literal, "head", false},
		{"head: template exposed", "ci-pool", "{{secret:OPEN}}", "head", true},
		{"base: literal in the named profile", "ci-pool", literal, "base", false},
		{"base: literal in the default profile", "default", literal, "base", false},
		{"base: literal around a template", "ci-pool", literal + "{{secret:OPEN}}", "base", false},
		{"base: two templates", "ci-pool", "{{secret:OPEN}}{{secret:OPEN}}", "base", false},
		{"base: malformed template", "ci-pool", "{{secret:open}}", "base", false},
		{"base: template not exposed", "ci-pool", "{{secret:CLOSED}}", "base", false},
		{"base: template exposed", "ci-pool", "{{secret:OPEN}}", "base", true},
		{"base: exposed in the default profile", "default", "{{secret:OPEN}}", "base", true},
		{"base: empty value", "ci-pool", "", "base", true},
		{"push keeps the literal", "ci-pool", literal, "webhook", true},
		{"merge queue keeps the literal", "default", literal, "merge_group", true},
		{"push keeps a mixed value", "ci-pool", literal + "{{secret:CLOSED}}", "webhook", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newSnapEnv(t, snapPipeline(snapJob("compile", "alpine:3.19", "base")))
			for name, open := range map[string]bool{"OPEN": true, "CLOSED": false} {
				if _, err := e.s.SetGlobalSecret(e.ctx, e.cipher, store.SecretSet{
					Name: name, Value: []byte("global-" + name), ExposeOnPR: open,
				}); err != nil {
					t.Fatalf("global: %v", err)
				}
			}
			if _, err := e.s.InsertRunnerProfile(e.ctx, e.cipher, store.RunnerProfileInput{
				Name: tt.profile, Engine: "kubernetes", Secrets: map[string]string{"TOKEN": tt.value},
			}); err != nil {
				t.Fatalf("profile: %v", err)
			}
			job := snapJob("compile", "alpine:3.19", "env")
			if tt.profile != store.DefaultRunnerProfileName {
				job.Profile = tt.profile
			}
			var run store.RunCreated
			if tt.trigger == "head" {
				run = e.prHeadRun(snapPipeline(job))
			} else {
				e.apply(snapPipeline(job))
				run = e.run("rev1")
				cause := tt.trigger
				if cause == "base" {
					cause = "pull_request"
				}
				if _, err := e.pool.Exec(e.ctx, `UPDATE runs SET cause=$2 WHERE id=$1`, run.RunID, cause); err != nil {
					t.Fatalf("cause: %v", err)
				}
			}
			a := e.dispatch(run.RunID)
			status, jobErr := e.jobState(run.JobRuns[0].ID)
			if (a != nil) != tt.dispatched {
				t.Fatalf("dispatched = %v, want %v (%q %q)", a != nil, tt.dispatched, status, jobErr)
			}
			if tt.dispatched {
				want := strings.NewReplacer("{{secret:OPEN}}", "global-OPEN", "{{secret:CLOSED}}", "global-CLOSED").Replace(tt.value)
				if got := a.GetEnv()["TOKEN"]; got != want {
					t.Fatalf("TOKEN = %q, want %q", got, want)
				}
				return
			}
			if status != "failed" || !strings.Contains(jobErr, tt.profile) {
				t.Fatalf("job = %q %q, want failed naming the profile", status, jobErr)
			}
			if strings.Contains(jobErr, literal) || strings.Contains(jobErr, "global-") {
				t.Fatalf("error leaks a secret value: %q", jobErr)
			}
		})
	}
}

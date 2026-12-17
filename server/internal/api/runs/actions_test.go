package runs_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	gocdnextv1 "github.com/gocdnext/gocdnext/proto/gen/go/gocdnext/v1"
	"github.com/gocdnext/gocdnext/server/internal/store"
	"github.com/gocdnext/gocdnext/server/pkg/domain"
)

// seedRunWithModification is a richer twin of seedRun: it also writes
// a modification row matching the run's revision so Rerun can find
// one to replay from. Returns (run_id, pipeline_id).
func seedRunWithModification(t *testing.T, pool *pgxpool.Pool) (uuid.UUID, uuid.UUID) {
	t.Helper()
	s := store.New(pool)
	ctx := context.Background()
	url, branch := "https://github.com/org/demo", "main"
	fp := domain.GitFingerprint(url, branch)
	applied, err := s.ApplyProject(ctx, store.ApplyProjectInput{
		Slug: "demo-actions", Name: "Demo Actions",
		Pipelines: []*domain.Pipeline{{
			Name:   "build",
			Stages: []string{"build"},
			Materials: []domain.Material{{
				Type: domain.MaterialGit, Fingerprint: fp, AutoUpdate: true,
				Git: &domain.GitMaterial{URL: url, Branch: branch, Events: []string{"push"}},
			}},
			Jobs: []domain.Job{{Name: "compile", Stage: "build", Tasks: []domain.Task{{Script: "make"}}}},
		}},
	})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	pipelineID := applied.Pipelines[0].PipelineID
	var matID uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT id FROM materials WHERE fingerprint = $1`, fp).Scan(&matID); err != nil {
		t.Fatalf("material lookup: %v", err)
	}

	mod, err := s.InsertModification(ctx, store.Modification{
		MaterialID:  matID,
		Revision:    "cafebabe",
		Branch:      branch,
		Author:      "tester",
		Message:     "feat: hi",
		Payload:     json.RawMessage(`{"ref":"refs/heads/main"}`),
		CommittedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("insert modification: %v", err)
	}

	run, err := s.CreateRunFromModification(ctx, store.CreateRunFromModificationInput{
		PipelineID:     pipelineID,
		MaterialID:     matID,
		ModificationID: mod.ID,
		Revision:       "cafebabe",
		Branch:         branch,
		Provider:       "github",
		Delivery:       "t",
		TriggeredBy:    "system:webhook",
	})
	if err != nil {
		t.Fatalf("create run: %v", err)
	}
	return run.RunID, pipelineID
}

func TestCancel_Success(t *testing.T) {
	h, pool := handler(t)
	runID, _ := seedRunWithModification(t, pool)

	rr := doPost(h, "/api/v1/runs/"+runID.String()+"/cancel", nil)
	if rr.Code != http.StatusAccepted {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}

	// Verify the DB-level effects: run is canceled; no queued stages
	// or jobs remain in 'queued'.
	var runStatus string
	_ = pool.QueryRow(context.Background(), `SELECT status FROM runs WHERE id = $1`, runID).Scan(&runStatus)
	if runStatus != "canceled" {
		t.Fatalf("run status = %q", runStatus)
	}
	var queuedStages, queuedJobs int
	_ = pool.QueryRow(context.Background(), `SELECT COUNT(*) FROM stage_runs WHERE run_id = $1 AND status = 'queued'`, runID).Scan(&queuedStages)
	_ = pool.QueryRow(context.Background(), `SELECT COUNT(*) FROM job_runs WHERE run_id = $1 AND status = 'queued'`, runID).Scan(&queuedJobs)
	if queuedStages != 0 || queuedJobs != 0 {
		t.Fatalf("leftover queued: stages=%d jobs=%d", queuedStages, queuedJobs)
	}
}

// fakeDispatcher captures CancelJob pushes so the test can assert
// that the right jobs were signaled on the right agents. Matches the
// narrow CancelDispatcher interface the Handler depends on — keeps
// the test from needing the full grpcsrv stack.
type fakeDispatcher struct {
	calls []dispatchCall
}

type dispatchCall struct {
	agentID uuid.UUID
	runID   string
	jobID   string
}

func (f *fakeDispatcher) Dispatch(agentID uuid.UUID, msg *gocdnextv1.ServerMessage) error {
	c := msg.GetCancel()
	if c == nil {
		return nil
	}
	f.calls = append(f.calls, dispatchCall{
		agentID: agentID,
		runID:   c.GetRunId(),
		jobID:   c.GetJobId(),
	})
	return nil
}

// AllAgentIDs: the cancel path now also broadcasts
// CleanupRunServices to every currently-connected agent (union
// with agents-that-ran-the-run). The test's fake doesn't simulate
// connected agents — returning nil makes the broadcast a no-op,
// which keeps the existing assertions (per-job CancelJob calls)
// focused.
func (*fakeDispatcher) AllAgentIDs(string) []uuid.UUID { return nil }

func TestCancel_DispatchesCancelJobToRunningAgents(t *testing.T) {
	// Regression cover for the cancel-kills-container fix: running
	// jobs assigned to an agent must receive a CancelJob push so the
	// agent can kill its container. Without this, cancel is DB-only
	// and the container keeps burning.
	h, pool := handler(t)
	runID, _ := seedRunWithModification(t, pool)

	// Promote the seeded compile job to running + assign it to a
	// fake agent. Seed an agents row first because job_runs.agent_id
	// has an FK.
	agentID := uuid.New()
	_, err := pool.Exec(context.Background(),
		`INSERT INTO agents (id, name, token_hash) VALUES ($1, 'test-agent', 'x')`,
		agentID)
	if err != nil {
		t.Fatalf("insert agent: %v", err)
	}
	var jobID uuid.UUID
	if err := pool.QueryRow(context.Background(),
		`UPDATE job_runs SET status = 'running', agent_id = $1, started_at = NOW()
		 WHERE run_id = $2 AND status = 'queued' RETURNING id`,
		agentID, runID).Scan(&jobID); err != nil {
		t.Fatalf("promote job: %v", err)
	}

	disp := &fakeDispatcher{}
	h = h.WithCancelDispatcher(disp)

	rr := doPost(h, "/api/v1/runs/"+runID.String()+"/cancel", nil)
	if rr.Code != http.StatusAccepted {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if len(disp.calls) != 1 {
		t.Fatalf("dispatcher called %d times, want 1", len(disp.calls))
	}
	call := disp.calls[0]
	if call.agentID != agentID {
		t.Errorf("dispatched to %s, want %s", call.agentID, agentID)
	}
	if call.jobID != jobID.String() {
		t.Errorf("dispatched job %s, want %s", call.jobID, jobID)
	}
	if call.runID != runID.String() {
		t.Errorf("dispatched run %s, want %s", call.runID, runID)
	}
	// Response body should expose the number of agents signaled so
	// the UI can show an honest "cancel requested" state.
	var body struct {
		SignaledJobs int `json:"signaled_jobs"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &body)
	if body.SignaledJobs != 1 {
		t.Errorf("signaled_jobs = %d, want 1", body.SignaledJobs)
	}
}

func TestCancel_NotFound(t *testing.T) {
	h, _ := handler(t)
	rr := doPost(h, "/api/v1/runs/"+uuid.NewString()+"/cancel", nil)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("status = %d", rr.Code)
	}
}

func TestCancel_AlreadyTerminal(t *testing.T) {
	h, pool := handler(t)
	runID, _ := seedRunWithModification(t, pool)

	// Flip the run to success so the second cancel hits the 409 path.
	_, _ = pool.Exec(context.Background(),
		`UPDATE runs SET status = 'success', finished_at = NOW() WHERE id = $1`, runID)

	rr := doPost(h, "/api/v1/runs/"+runID.String()+"/cancel", nil)
	if rr.Code != http.StatusConflict {
		t.Fatalf("status = %d want 409", rr.Code)
	}
}

// --- Job-scoped cancel (issue #14) -----------------------------------

func firstJobIDOfRun(t *testing.T, pool *pgxpool.Pool, runID uuid.UUID) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := pool.QueryRow(context.Background(),
		`SELECT id FROM job_runs WHERE run_id = $1 LIMIT 1`, runID).Scan(&id); err != nil {
		t.Fatalf("first job_run lookup: %v", err)
	}
	return id
}

// TestCancelJob_QueuedFlipsAndCascades covers the no-agent path: a
// queued job_run gets DB-flipped directly. Because the seeded
// pipeline has exactly one job in the single stage, cancelling it
// is also "last unfinished job in stage" — cascadeAfterJobCompletion
// fires and the stage + run move to canceled too.
func TestCancelJob_QueuedFlipsAndCascades(t *testing.T) {
	h, pool := handler(t)
	runID, _ := seedRunWithModification(t, pool)
	jobID := firstJobIDOfRun(t, pool, runID)

	rr := doPost(h, "/api/v1/job_runs/"+jobID.String()+"/cancel", nil)
	if rr.Code != http.StatusAccepted {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}

	var jobStatus string
	_ = pool.QueryRow(context.Background(),
		`SELECT status FROM job_runs WHERE id = $1`, jobID).Scan(&jobStatus)
	if jobStatus != "canceled" {
		t.Errorf("job status = %q, want canceled", jobStatus)
	}
	// Cascade: stage + run also terminal (last job in the single-job
	// pipeline). The stage status is `canceled` because the only job
	// in it is canceled; run status derives from the stage outcome.
	var runStatus string
	_ = pool.QueryRow(context.Background(),
		`SELECT status FROM runs WHERE id = $1`, runID).Scan(&runStatus)
	if runStatus == "queued" || runStatus == "running" {
		t.Errorf("run still active after only-job cancel: %q", runStatus)
	}

	// Response carries run_id + signaled=false (no agent to push to).
	var body struct {
		RunID    string `json:"run_id"`
		Signaled bool   `json:"signaled"`
		Status   string `json:"status"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &body)
	if body.RunID != runID.String() {
		t.Errorf("run_id in body = %q, want %s", body.RunID, runID)
	}
	if body.Signaled {
		t.Errorf("signaled should be false for queued cancel (no agent)")
	}
	if body.Status != "canceled" {
		t.Errorf("status in body = %q", body.Status)
	}
}

// TestCancelJob_RunningPushesCancelJobFrame covers the agent-held
// case: the row stays 'running' in the DB (agent finalises via
// JobResult), but a single CancelJob frame is pushed down the
// agent's session. Regression cover for the issue #14 root cause:
// pre-fix, cancelling a running job either did nothing or killed
// the whole run.
func TestCancelJob_RunningPushesCancelJobFrame(t *testing.T) {
	h, pool := handler(t)
	runID, _ := seedRunWithModification(t, pool)
	jobID := firstJobIDOfRun(t, pool, runID)

	// Promote the job to running + assign to a fake agent.
	agentID := uuid.New()
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO agents (id, name, token_hash) VALUES ($1, 'test-agent-jc', 'x')`,
		agentID); err != nil {
		t.Fatalf("insert agent: %v", err)
	}
	if _, err := pool.Exec(context.Background(),
		`UPDATE job_runs SET status = 'running', agent_id = $1, started_at = NOW()
		 WHERE id = $2`, agentID, jobID); err != nil {
		t.Fatalf("promote: %v", err)
	}

	disp := &fakeDispatcher{}
	h = h.WithCancelDispatcher(disp)

	rr := doPost(h, "/api/v1/job_runs/"+jobID.String()+"/cancel", nil)
	if rr.Code != http.StatusAccepted {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}

	if len(disp.calls) != 1 {
		t.Fatalf("dispatcher calls = %d, want 1", len(disp.calls))
	}
	call := disp.calls[0]
	if call.agentID != agentID || call.jobID != jobID.String() {
		t.Errorf("dispatched %+v, want agent=%s job=%s", call, agentID, jobID)
	}

	// DB-side: status stays 'running' until the agent ships JobResult.
	// (Honest audit trail: finished_at reflects when the container
	// actually stopped, not when the user clicked Cancel.)
	var status string
	_ = pool.QueryRow(context.Background(),
		`SELECT status FROM job_runs WHERE id = $1`, jobID).Scan(&status)
	if status != "running" {
		t.Errorf("job status after cancel = %q, want still running", status)
	}

	// Run + sibling stages untouched — only this job_run is in flight.
	// Run row may be queued or running depending on whether the
	// scheduler has ticked yet; the load-bearing assertion is that
	// it has NOT been pushed terminal by the job cancel.
	var runStatus string
	_ = pool.QueryRow(context.Background(),
		`SELECT status FROM runs WHERE id = $1`, runID).Scan(&runStatus)
	if runStatus == "canceled" || runStatus == "failed" || runStatus == "success" {
		t.Errorf("run status = %q, want non-terminal (job-cancel must not touch the run)", runStatus)
	}

	var body struct {
		Signaled bool `json:"signaled"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &body)
	if !body.Signaled {
		t.Errorf("signaled should be true for running cancel with agent")
	}
}

// failingDispatcher mirrors fakeDispatcher but returns an error
// from Dispatch — simulates "agent disconnected" / "session busy".
// Regression cover for the bug the v0.14.5 first cut shipped:
// dispatch failure with status='running' used to return 202
// status="canceled" even though the container kept running.
type failingDispatcher struct {
	calls []dispatchCall
	err   error
}

func (f *failingDispatcher) Dispatch(agentID uuid.UUID, msg *gocdnextv1.ServerMessage) error {
	c := msg.GetCancel()
	if c != nil {
		f.calls = append(f.calls, dispatchCall{
			agentID: agentID, runID: c.GetRunId(), jobID: c.GetJobId(),
		})
	}
	return f.err
}
func (*failingDispatcher) AllAgentIDs(string) []uuid.UUID { return nil }

// TestCancelJob_DispatchFailureDefersToReplayPath — running cancel
// where the gRPC dispatch errors (Revoke→Register race during agent
// pod restart, busy queue, etc.) MUST NOT report failure to the
// operator. cancel_requested_at IS persisted in the DB by
// CancelJobRun's tx; the agent's next Register replays the cancel
// via ListPendingCancelsForAgent, or the reaper finalises it via
// ReclaimPendingCancelsForOfflineAgent. Handler responds 202
// status="canceling" signaled=false — the intent landed, just not
// through the gRPC path. The job stays 'running' in the DB until
// the agent or reaper finalises it.
func TestCancelJob_DispatchFailureDefersToReplayPath(t *testing.T) {
	h, pool := handler(t)
	runID, _ := seedRunWithModification(t, pool)
	jobID := firstJobIDOfRun(t, pool, runID)

	agentID := uuid.New()
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO agents (id, name, token_hash) VALUES ($1, 'failing-agent', 'x')`,
		agentID); err != nil {
		t.Fatalf("insert agent: %v", err)
	}
	if _, err := pool.Exec(context.Background(),
		`UPDATE job_runs SET status = 'running', agent_id = $1, started_at = NOW()
		 WHERE id = $2`, agentID, jobID); err != nil {
		t.Fatalf("promote: %v", err)
	}

	disp := &failingDispatcher{err: errSimulatedSessionGone}
	h = h.WithCancelDispatcher(disp)

	rr := doPost(h, "/api/v1/job_runs/"+jobID.String()+"/cancel", nil)
	if rr.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202; body=%s", rr.Code, rr.Body.String())
	}

	var body struct {
		Status   string `json:"status"`
		Signaled bool   `json:"signaled"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &body)
	if body.Status != "canceling" {
		t.Errorf("status = %q, want canceling", body.Status)
	}
	if body.Signaled {
		t.Errorf("signaled should be false when dispatch failed (replay path will land it)")
	}

	// Critical: the DB row stays 'running' (only the agent ack /
	// reaper finalisation flips to terminal) AND cancel_requested_at
	// IS stamped so the replay path can honor it.
	var status string
	var cancelRequestedAt *time.Time
	_ = pool.QueryRow(context.Background(),
		`SELECT status, cancel_requested_at FROM job_runs WHERE id = $1`,
		jobID).Scan(&status, &cancelRequestedAt)
	if status != "running" {
		t.Errorf("job status = %q, want still running until agent/reaper finalises", status)
	}
	if cancelRequestedAt == nil {
		t.Errorf("cancel_requested_at must be stamped so the replay path can honor it")
	}
}

// TestCancelJob_NativeRunningNoAgentAccepts202 (#207) — a running row with
// agent_id NULL is a SERVER-MANAGED native deploy. There's no agent frame to send,
// but the cancel is ACCEPTED: cancel_requested_at + cancel_origin=user_job are
// stamped and the deploy watcher / reaper finalises the row. The handler returns
// 202 canceling and NEVER calls Dispatch(uuid.Nil).
func TestCancelJob_NativeRunningNoAgentAccepts202(t *testing.T) {
	h, pool := handler(t)
	runID, _ := seedRunWithModification(t, pool)
	jobID := firstJobIDOfRun(t, pool, runID)

	if _, err := pool.Exec(context.Background(),
		`UPDATE job_runs SET status = 'running', agent_id = NULL, started_at = NOW()
		 WHERE id = $1`, jobID); err != nil {
		t.Fatalf("promote: %v", err)
	}

	disp := &fakeDispatcher{}
	h = h.WithCancelDispatcher(disp)

	rr := doPost(h, "/api/v1/job_runs/"+jobID.String()+"/cancel", nil)
	if rr.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202 canceling; body=%s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), `"status":"canceling"`) {
		t.Errorf("body = %s, want status=canceling", rr.Body.String())
	}
	// NEVER Dispatch(uuid.Nil) — no agent to push to.
	if len(disp.calls) != 0 {
		t.Errorf("dispatcher calls = %d, want 0 for a native (agent_id NULL) job", len(disp.calls))
	}
	// The cancel is accepted: intent + origin stamped for the watcher/reaper.
	var stamp *time.Time
	var origin *string
	if err := pool.QueryRow(context.Background(),
		`SELECT cancel_requested_at, cancel_origin FROM job_runs WHERE id=$1`, jobID).Scan(&stamp, &origin); err != nil {
		t.Fatalf("read stamp: %v", err)
	}
	if stamp == nil {
		t.Error("native cancel must stamp cancel_requested_at")
	}
	if origin == nil || *origin != "user_job" {
		t.Errorf("cancel_origin = %v, want user_job", origin)
	}
}

// errSimulatedSessionGone stands in for the real
// grpcsrv.ErrSessionGone / ErrSessionBusy that the dispatcher would
// surface in production. Decoupled here so the test doesn't import
// grpcsrv just to grab the sentinel.
var errSimulatedSessionGone = stringError("session gone (simulated)")

type stringError string

func (e stringError) Error() string { return string(e) }

// TestCancelJob_NotFound — random UUID → 404.
func TestCancelJob_NotFound(t *testing.T) {
	h, _ := handler(t)
	rr := doPost(h, "/api/v1/job_runs/"+uuid.NewString()+"/cancel", nil)
	if rr.Code != http.StatusNotFound {
		t.Errorf("status = %d want 404", rr.Code)
	}
}

// TestCancelJob_AlreadyTerminal — already-success → 409, idempotent
// for the operator (the click was on a stale UI; nothing new to do).
func TestCancelJob_AlreadyTerminal(t *testing.T) {
	h, pool := handler(t)
	runID, _ := seedRunWithModification(t, pool)
	jobID := firstJobIDOfRun(t, pool, runID)
	if _, err := pool.Exec(context.Background(),
		`UPDATE job_runs SET status = 'success', finished_at = NOW() WHERE id = $1`, jobID); err != nil {
		t.Fatalf("promote: %v", err)
	}
	rr := doPost(h, "/api/v1/job_runs/"+jobID.String()+"/cancel", nil)
	if rr.Code != http.StatusConflict {
		t.Errorf("status = %d want 409", rr.Code)
	}
}

// finishRun marks a run terminal so it can be rerun (rerun rejects active runs).
func finishRun(t *testing.T, pool *pgxpool.Pool, runID uuid.UUID) {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`UPDATE runs SET status='success', finished_at=NOW() WHERE id=$1`, runID); err != nil {
		t.Fatalf("finish run: %v", err)
	}
}

// TestRerun_ActiveRunConflict — rerunning a still-active (queued/running) run is
// rejected with 409; rerun creates a NEW run and racing it against the live one
// would duplicate it. (Same guard the GitHub App re-run webhook relies on.)
func TestRerun_ActiveRunConflict(t *testing.T) {
	h, pool := handler(t)
	runID, _ := seedRunWithModification(t, pool) // left active
	rr := doPost(h, "/api/v1/runs/"+runID.String()+"/rerun", nil)
	if rr.Code != http.StatusConflict {
		t.Fatalf("status = %d want 409; body=%s", rr.Code, rr.Body.String())
	}
}

func TestRerun_Success(t *testing.T) {
	h, pool := handler(t)
	runID, _ := seedRunWithModification(t, pool)
	// A run must be terminal to rerun — the realistic case (rerun a finished
	// run). An active run is rejected (see TestRerun_ActiveRunConflict).
	finishRun(t, pool, runID)

	rr := doPost(h, "/api/v1/runs/"+runID.String()+"/rerun", []byte(`{"triggered_by":"klinux"}`))
	if rr.Code != http.StatusAccepted {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	var got struct {
		RunID   string `json:"run_id"`
		Counter int64  `json:"counter"`
		RerunOf string `json:"rerun_of"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &got)
	if got.RunID == "" || got.RunID == runID.String() {
		t.Fatalf("new run id missing or equal to orig: %+v", got)
	}
	if got.RerunOf != runID.String() {
		t.Fatalf("rerun_of = %q want %s", got.RerunOf, runID)
	}

	var cause, triggeredBy string
	_ = pool.QueryRow(context.Background(),
		`SELECT cause, COALESCE(triggered_by, '') FROM runs WHERE id = $1`, got.RunID,
	).Scan(&cause, &triggeredBy)
	// A rerun preserves the ORIGINAL run's cause so CI vars derived from
	// it (CI_TAG_NAME, CI_CAUSE, PR metadata) resolve identically on the
	// rerun. The seeded run is a webhook push, so the rerun stays
	// 'webhook' rather than being demoted to 'manual'.
	if cause != "webhook" {
		t.Fatalf("cause = %q want webhook (rerun preserves original cause)", cause)
	}
	if triggeredBy != "klinux" {
		t.Fatalf("triggered_by = %q", triggeredBy)
	}
}

// A pr_head run (config_source=pr_head, an ephemeral head-config run) cannot be
// fully replayed — its definition lived only on the PR head. The store returns
// ErrPRHeadRerunUnsupported and the endpoint maps it to 422 (#223).
func TestRerun_PRHeadRunReturns422(t *testing.T) {
	h, pool := handler(t)
	runID, _ := seedRunWithModification(t, pool)
	finishRun(t, pool, runID)
	// Stamp the provenance a CreatePRHeadRun would write.
	if _, err := pool.Exec(context.Background(),
		`UPDATE runs SET cause_detail = '{"config_source":"pr_head"}'::jsonb WHERE id = $1`, runID); err != nil {
		t.Fatalf("stamp pr_head: %v", err)
	}
	rr := doPost(h, "/api/v1/runs/"+runID.String()+"/rerun", []byte(`{"triggered_by":"klinux"}`))
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d want 422; body=%s", rr.Code, rr.Body.String())
	}
}

func TestRerunJob_ReusesRunAndBumpsAttempt(t *testing.T) {
	// Re-run a single terminal job inside its existing run — should
	// flip the job back to queued, bump attempt, wipe logs, and
	// re-open the parent stage+run so the scheduler picks it up.
	h, pool := handler(t)
	runID, _ := seedRunWithModification(t, pool)

	ctx := context.Background()
	// Mark run + stage + job terminal like a real failed run, then
	// drop a log line so we can assert it gets wiped.
	var jobID, stageID uuid.UUID
	if err := pool.QueryRow(ctx,
		`UPDATE job_runs SET status='failed', started_at=NOW()-interval '1m',
		                     finished_at=NOW(), exit_code=1, error='boom'
		 WHERE run_id=$1 RETURNING id, stage_run_id`, runID).
		Scan(&jobID, &stageID); err != nil {
		t.Fatalf("fail job: %v", err)
	}
	if _, err := pool.Exec(ctx,
		`UPDATE stage_runs SET status='failed', finished_at=NOW() WHERE id=$1`, stageID); err != nil {
		t.Fatalf("fail stage: %v", err)
	}
	if _, err := pool.Exec(ctx,
		`UPDATE runs SET status='failed', finished_at=NOW() WHERE id=$1`, runID); err != nil {
		t.Fatalf("fail run: %v", err)
	}
	if _, err := pool.Exec(ctx,
		`INSERT INTO log_lines (job_run_id, seq, stream, at, text)
		 VALUES ($1, 1, 'stdout', NOW(), 'old attempt output')`, jobID); err != nil {
		t.Fatalf("insert log: %v", err)
	}

	rr := doPost(h, "/api/v1/job_runs/"+jobID.String()+"/rerun", nil)
	if rr.Code != http.StatusAccepted {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	var body struct {
		JobRunID string `json:"job_run_id"`
		RunID    string `json:"run_id"`
		Attempt  int    `json:"attempt"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &body)
	if body.JobRunID != jobID.String() {
		t.Errorf("job_run_id = %q, want %s", body.JobRunID, jobID)
	}
	if body.RunID != runID.String() {
		t.Errorf("run_id = %q, want %s (same run, not a new one)", body.RunID, runID)
	}
	if body.Attempt != 1 {
		t.Errorf("attempt = %d, want 1 (was 0 pre-rerun)", body.Attempt)
	}

	// Job back to queued, run+stage back to running.
	var jobStatus, stageStatus, runStatus string
	_ = pool.QueryRow(ctx, `SELECT status FROM job_runs WHERE id=$1`, jobID).Scan(&jobStatus)
	_ = pool.QueryRow(ctx, `SELECT status FROM stage_runs WHERE id=$1`, stageID).Scan(&stageStatus)
	_ = pool.QueryRow(ctx, `SELECT status FROM runs WHERE id=$1`, runID).Scan(&runStatus)
	if jobStatus != "queued" {
		t.Errorf("job_run status = %q, want queued", jobStatus)
	}
	if stageStatus != "running" {
		t.Errorf("stage status = %q, want running (un-finished)", stageStatus)
	}
	if runStatus != "running" {
		t.Errorf("run status = %q, want running (un-finished)", runStatus)
	}

	// Old attempt's logs should be gone.
	var logCount int
	_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM log_lines WHERE job_run_id=$1`, jobID).Scan(&logCount)
	if logCount != 0 {
		t.Errorf("log_lines = %d, want 0 (previous attempt should be wiped)", logCount)
	}
}

func TestRerunJob_RefusesActiveJob(t *testing.T) {
	// Rerunning a job that's still queued or running would double-
	// schedule it. Operator has to cancel first.
	h, pool := handler(t)
	runID, _ := seedRunWithModification(t, pool)
	var jobID uuid.UUID
	_ = pool.QueryRow(context.Background(),
		`SELECT id FROM job_runs WHERE run_id=$1 LIMIT 1`, runID).Scan(&jobID)

	// Job starts as 'queued' from the seed; hit the rerun endpoint.
	rr := doPost(h, "/api/v1/job_runs/"+jobID.String()+"/rerun", nil)
	if rr.Code != http.StatusConflict {
		t.Fatalf("status = %d want 409, body=%s", rr.Code, rr.Body.String())
	}
}

func TestRerunJob_NotFound(t *testing.T) {
	h, _ := handler(t)
	rr := doPost(h, "/api/v1/job_runs/"+uuid.NewString()+"/rerun", nil)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("status = %d want 404", rr.Code)
	}
}

func TestRerunJob_InvalidID(t *testing.T) {
	h, _ := handler(t)
	rr := doPost(h, "/api/v1/job_runs/not-a-uuid/rerun", nil)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d want 400", rr.Code)
	}
}

func TestRerun_InvalidBody(t *testing.T) {
	h, pool := handler(t)
	runID, _ := seedRunWithModification(t, pool)

	rr := doPost(h, "/api/v1/runs/"+runID.String()+"/rerun", []byte(`{not json`))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d", rr.Code)
	}
}

func TestRerun_NotFound(t *testing.T) {
	h, _ := handler(t)
	rr := doPost(h, "/api/v1/runs/"+uuid.NewString()+"/rerun", nil)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("status = %d", rr.Code)
	}
}

func TestTriggerPipeline_Success(t *testing.T) {
	h, pool := handler(t)
	_, pipelineID := seedRunWithModification(t, pool)

	rr := doPost(h, "/api/v1/pipelines/"+pipelineID.String()+"/trigger", nil)
	if rr.Code != http.StatusAccepted {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	var got struct {
		RunID      string `json:"run_id"`
		Counter    int64  `json:"counter"`
		PipelineID string `json:"pipeline_id"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &got)
	if got.RunID == "" {
		t.Fatalf("run_id missing: %+v", got)
	}
	if got.PipelineID != pipelineID.String() {
		t.Fatalf("pipeline_id = %q", got.PipelineID)
	}
}

func TestTriggerPipeline_NoModifications(t *testing.T) {
	// Git-backed pipeline that has never seen a push. Fetcher isn't
	// wired on this handler, so the seed fallback can't run and the
	// 422 hint surfaces unchanged.
	h, pool := handler(t)
	s := store.New(pool)
	ctx := context.Background()
	url, branch := "https://github.com/org/never-pushed", "main"
	applied, err := s.ApplyProject(ctx, store.ApplyProjectInput{
		Slug: "never-pushed", Name: "never-pushed",
		Pipelines: []*domain.Pipeline{{
			Name:   "build",
			Stages: []string{"build"},
			Materials: []domain.Material{{
				Type: domain.MaterialGit, Fingerprint: domain.GitFingerprint(url, branch),
				AutoUpdate: true,
				Git:        &domain.GitMaterial{URL: url, Branch: branch, Events: []string{"push"}},
			}},
			Jobs: []domain.Job{{Name: "compile", Stage: "build", Tasks: []domain.Task{{Script: "make"}}}},
		}},
	})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	pipelineID := applied.Pipelines[0].PipelineID

	rr := doPost(h, "/api/v1/pipelines/"+pipelineID.String()+"/trigger", nil)
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d want 422, body=%s", rr.Code, rr.Body.String())
	}
}

func TestTriggerPipeline_UpstreamOnly(t *testing.T) {
	// Pipelines whose only material is `upstream:` (typical for
	// "ci-web depends on ci-server.test" fanout) have no git to
	// seed from and no modifications until an upstream run
	// succeeds. Manual trigger must still work — insert a bare
	// run skeleton so operators can kick the downstream without
	// waiting for the upstream to land.
	h, pool := handler(t)
	s := store.New(pool)
	ctx := context.Background()
	applied, err := s.ApplyProject(ctx, store.ApplyProjectInput{
		Slug: "web-only", Name: "web-only",
		Pipelines: []*domain.Pipeline{{
			Name:   "downstream",
			Stages: []string{"build"},
			Materials: []domain.Material{{
				Type:        domain.MaterialUpstream,
				Fingerprint: domain.UpstreamFingerprint("ci-server", "test"),
				AutoUpdate:  true,
				Upstream:    &domain.UpstreamMaterial{Pipeline: "ci-server", Stage: "test", Status: "success"},
			}},
			Jobs: []domain.Job{{Name: "compile", Stage: "build", Tasks: []domain.Task{{Script: "make"}}}},
		}},
	})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	pipelineID := applied.Pipelines[0].PipelineID

	rr := doPost(h, "/api/v1/pipelines/"+pipelineID.String()+"/trigger", nil)
	if rr.Code != http.StatusAccepted {
		t.Fatalf("status = %d want 202, body=%s", rr.Code, rr.Body.String())
	}
	var got struct {
		RunID string `json:"run_id"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &got)
	if got.RunID == "" {
		t.Fatalf("run_id missing: %s", rr.Body.String())
	}
}

func TestTriggerPipeline_InvalidID(t *testing.T) {
	h, _ := handler(t)
	rr := doPost(h, "/api/v1/pipelines/not-a-uuid/trigger", nil)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d", rr.Code)
	}
}

// --- helpers ---

func doPost(h interface {
	Cancel(http.ResponseWriter, *http.Request)
	CancelJob(http.ResponseWriter, *http.Request)
	Rerun(http.ResponseWriter, *http.Request)
	RerunJob(http.ResponseWriter, *http.Request)
	TriggerPipeline(http.ResponseWriter, *http.Request)
}, path string, body []byte) *httptest.ResponseRecorder {
	r := chi.NewRouter()
	r.Post("/api/v1/runs/{id}/cancel", h.Cancel)
	r.Post("/api/v1/runs/{id}/rerun", h.Rerun)
	r.Post("/api/v1/job_runs/{id}/cancel", h.CancelJob)
	r.Post("/api/v1/job_runs/{id}/rerun", h.RerunJob)
	r.Post("/api/v1/pipelines/{id}/trigger", h.TriggerPipeline)

	var reader *bytes.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	} else {
		reader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(http.MethodPost, path, reader)
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	return rr
}

// spyChecksReporter records ReportRunReopened calls so the rerun tests can
// assert the GitHub check gets re-opened. The handler calls it
// synchronously, so no locking is needed. (The reporter-level race/self-
// heal behaviour is covered in server/internal/checks/reporter_test.go.)
type spyChecksReporter struct{ created []uuid.UUID }

func (s *spyChecksReporter) ReportRunReopened(_ context.Context, id uuid.UUID) {
	s.created = append(s.created, id)
}

// A full-run rerun must re-open the check for the NEW run, so a PR shows
// the rerun in progress instead of the prior conclusion.
func TestRerun_ReopensGithubCheckForNewRun(t *testing.T) {
	h, pool := handler(t)
	spy := &spyChecksReporter{}
	h = h.WithChecksReporter(spy)
	runID, _ := seedRunWithModification(t, pool)
	finishRun(t, pool, runID) // rerun requires a terminal run

	rr := doPost(h, "/api/v1/runs/"+runID.String()+"/rerun", nil)
	if rr.Code != http.StatusAccepted {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	var got struct {
		RunID string `json:"run_id"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &got)
	if len(spy.created) != 1 || spy.created[0].String() != got.RunID {
		t.Fatalf("ReportRunCreated = %v, want [%s] (the new run)", spy.created, got.RunID)
	}
}

// A single-job rerun puts the SAME run back to running, so its check must
// be re-opened — the gap the user hit: rerunning a job left GitHub stuck
// on the old "failed" status.
func TestRerunJob_ReopensGithubCheckForSameRun(t *testing.T) {
	h, pool := handler(t)
	spy := &spyChecksReporter{}
	h = h.WithChecksReporter(spy)
	runID, _ := seedRunWithModification(t, pool)

	ctx := context.Background()
	var jobID, stageID uuid.UUID
	if err := pool.QueryRow(ctx,
		`UPDATE job_runs SET status='failed', started_at=NOW()-interval '1m',
		                     finished_at=NOW(), exit_code=1, error='boom'
		 WHERE run_id=$1 RETURNING id, stage_run_id`, runID).
		Scan(&jobID, &stageID); err != nil {
		t.Fatalf("fail job: %v", err)
	}
	if _, err := pool.Exec(ctx,
		`UPDATE stage_runs SET status='failed', finished_at=NOW() WHERE id=$1`, stageID); err != nil {
		t.Fatalf("fail stage: %v", err)
	}
	if _, err := pool.Exec(ctx,
		`UPDATE runs SET status='failed', finished_at=NOW() WHERE id=$1`, runID); err != nil {
		t.Fatalf("fail run: %v", err)
	}

	rr := doPost(h, "/api/v1/job_runs/"+jobID.String()+"/rerun", nil)
	if rr.Code != http.StatusAccepted {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if len(spy.created) != 1 || spy.created[0] != runID {
		t.Fatalf("ReportRunCreated = %v, want [%s] (same run)", spy.created, runID)
	}
}

// A run that descends from a pull request under another cause would execute as trusted.
func TestRerun_DerivedFromPullRequestReturns422(t *testing.T) {
	h, pool := handler(t)
	runID, _ := seedRunWithModification(t, pool)
	finishRun(t, pool, runID)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `UPDATE modifications SET from_pull_request = true`); err != nil {
		t.Fatalf("mark: %v", err)
	}
	var jobID uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT id FROM job_runs WHERE run_id=$1 LIMIT 1`, runID).Scan(&jobID); err != nil {
		t.Fatalf("job: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE job_runs SET status='success' WHERE id=$1`, jobID); err != nil {
		t.Fatalf("finish job: %v", err)
	}
	for _, path := range []string{"/api/v1/runs/" + runID.String() + "/rerun", "/api/v1/job_runs/" + jobID.String() + "/rerun"} {
		rr := doPost(h, path, nil)
		if rr.Code != http.StatusUnprocessableEntity || !strings.Contains(rr.Body.String(), "pull request") {
			t.Errorf("%s: status = %d body=%s, want 422 citing the pull request", path, rr.Code, rr.Body.String())
		}
	}
}

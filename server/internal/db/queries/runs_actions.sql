-- name: GetRunForAction :one
-- Thin row used by cancel/rerun handlers to check status + find the
-- pipeline + revisions without pulling the whole detail query. cause +
-- cause_detail let RerunRun reproduce the original run's CI-var context
-- (CI_TAG_NAME, CI_CAUSE, PR metadata) instead of demoting it to manual.
-- derived_from_pull_request: see GetRunForDispatch.
SELECT id, pipeline_id, status, revisions, cause, cause_detail,
       (cause <> 'pull_request' AND run_from_pull_request(id))::boolean AS derived_from_pull_request
FROM runs
WHERE id = $1;

-- name: SupersedeRun :one
-- Latest-wins supersede (#97): flip an older pending run to canceled + stamp the
-- superseding run id + reason. Same shape/guard as CancelActiveRun (idempotent —
-- a second call on a terminal run returns 0 rows), plus superseded_by so the UI
-- renders "superseded by #N" and the Phase-2 backstop's active-marker check can
-- exclude it. cancel_reason cites the counter (#N) only — never a branch/ref value.
UPDATE runs
SET status = 'canceled',
    finished_at = COALESCE(finished_at, NOW()),
    queue_reason = NULL,
    superseded_by = $2,
    cancel_reason = $3
WHERE id = $1 AND status IN ('queued', 'running')
RETURNING id;

-- name: ListAwaitingGateNamesForRun :many
-- The names of a run's still-pending approval gates. Supersede resolves the
-- deploy environments a run is awaiting clearance for from these (via the
-- gate-governance graph), to intersect against the newer run's ready gate.
SELECT name FROM job_runs
WHERE run_id = $1 AND approval_gate = true AND status = 'awaiting_approval';

-- name: SupersedeCandidatesBranch :many
-- Older pending runs in a (pipeline, ref) lane that still hold a pending gate —
-- the supersede victim candidates for `supersede: branch`. id ASC is the
-- universal intra-table lock order for multi-run operations; callers can sort
-- presentation separately.
SELECT r.id, r.counter
FROM runs r
WHERE r.pipeline_id = $1 AND r.ref = $2 AND r.counter < $3
  AND r.status IN ('queued', 'running')
  AND EXISTS (SELECT 1 FROM job_runs j
              WHERE j.run_id = r.id AND j.approval_gate = true AND j.status = 'awaiting_approval')
ORDER BY r.id ASC;

-- name: SupersedeCandidatesPipeline :many
-- Same, for `supersede: pipeline` (lane ignores ref) — no ref predicate so it
-- rides the (pipeline_id, counter) partial index. Lock order remains id ASC.
SELECT r.id, r.counter
FROM runs r
WHERE r.pipeline_id = $1 AND r.counter < $2
  AND r.status IN ('queued', 'running')
  AND EXISTS (SELECT 1 FROM job_runs j
              WHERE j.run_id = r.id AND j.approval_gate = true AND j.status = 'awaiting_approval')
ORDER BY r.id ASC;

-- name: RunHasSupersededBy :one
-- Whether a run is still marked superseded. The effects worker re-checks this right
-- before the DESTRUCTIVE service cleanup: RerunJob can revive a run (clearing
-- superseded_by) after a worker claimed its effects, and a stale cleanup keyed on
-- the same run_id would delete the revived run's pods.
SELECT (superseded_by IS NOT NULL)::boolean FROM runs WHERE id = $1;

-- name: GetSupersededRunGeneration :one
-- The service_generation of a run ONLY while it is still superseded (#97). Returns
-- no row once RerunJob revives it (clears superseded_by). The supersede cleanup uses
-- this as a combined "still superseded?" + "which generation am I tearing down?" read:
-- gating the generation on superseded_by IN ONE ROW is load-bearing, because a revive
-- clears superseded_by AND bumps service_generation in a single UPDATE — reading the
-- two separately could straddle the revive and tear down the revived generation's pods.
SELECT service_generation FROM runs WHERE id = $1 AND superseded_by IS NOT NULL;

-- name: GetRunServiceGeneration :one
-- Current service_generation of a run (#97). Read INSIDE the completion tx by
-- cascadeAfterJobCompletion so the run-terminal service cleanup carries the pre-revive
-- generation (a rerun that revives the run into a higher generation keeps its fresh
-- pods). The API-cancel path captures its own generation via CancelActiveRun's
-- RETURNING; the supersede path uses GetSupersededRunGeneration.
SELECT service_generation FROM runs WHERE id = $1;

-- name: ClaimSupersedeEffects :one
-- Claim the right to fire a superseded run's external effects. Succeeds when the
-- effects aren't already done AND no LIVE claim holds it — a claim older than the
-- lease is reclaimable (the prior claimer crashed mid-effects). Stamps claimed_at
-- so a concurrent replica/replay backs off. Exactly-one-claimer is what stops
-- duplicate audit across replicas; a returned row means "you own the effects now".
--
-- Returns first_claim = whether this is the FIRST-ever claim (no prior claimed_at)
-- vs a lease-expiry RECLAIM. The CTE reads the pre-update claimed_at under FOR
-- UPDATE so the caller can count gocdnext_runs_superseded_total exactly once per
-- supersede event — a reclaim that re-fires effects (e.g. cleanup had no target yet)
-- must not re-count. (A run revived then re-superseded clears claimed_at, so its
-- next first claim counts again — correctly, it's a new supersede event.)
WITH cur AS (
    SELECT runs.id AS run_id,
           runs.supersede_effects_claimed_at AS prev_claim,
           runs.supersede_effects_at AS effects_at,
           runs.superseded_by AS superseded_by
    FROM runs WHERE runs.id = $1 FOR UPDATE
)
UPDATE runs r
SET supersede_effects_claimed_at = NOW()
FROM cur
WHERE r.id = cur.run_id
  AND cur.superseded_by IS NOT NULL
  AND cur.effects_at IS NULL
  AND (cur.prev_claim IS NULL
       OR cur.prev_claim < NOW() - sqlc.arg(lease)::INTERVAL)
RETURNING (cur.prev_claim IS NULL)::boolean AS first_claim;

-- name: MarkSupersedeEffectsDone :exec
-- Mark a superseded run's DURABLE effects COMPLETE (cleanup + audit resolved), after
-- which the replay stops retrying. Guarded on superseded_by so the method can't mark
-- a non-superseded row done if ever misused. Until this lands the replay keeps
-- retrying (via the lease), so a crash — or a cleanup that had no target yet — is
-- recovered rather than silently dropped.
UPDATE runs SET supersede_effects_at = NOW()
WHERE id = $1 AND superseded_by IS NOT NULL;

-- name: ListPendingSupersedeEffects :many
-- Superseded runs whose effects haven't completed AND are claimable right now — the
-- replay work-list (missed NOTIFY or a claim past its lease). Filtering out LIVE
-- claims (within the lease) matters: with LIMIT, a block of in-flight claims would
-- otherwise starve later never-notified rows. Oldest-first, bounded. Rides
-- runs_supersede_effects_pending_idx.
SELECT id FROM runs
WHERE superseded_by IS NOT NULL AND supersede_effects_at IS NULL
  AND (supersede_effects_claimed_at IS NULL
       OR supersede_effects_claimed_at < NOW() - sqlc.arg(lease)::INTERVAL)
ORDER BY finished_at
LIMIT sqlc.arg(max_rows);

-- name: EmitRunSupersededAudit :exec
-- Idempotent run.superseded audit — system actor, counters + superseding id only
-- (never a branch/ref value). The partial unique index (target_id WHERE
-- action='run.superseded') makes a second writer — a racing replica or a
-- lease-expiry replay — a clean no-op.
INSERT INTO audit_events (actor_id, actor_email, action, target_type, target_id, metadata)
VALUES (NULL, '', 'run.superseded', 'run', $1, $2)
ON CONFLICT (target_id) WHERE action = 'run.superseded' DO NOTHING;

-- name: InsertRunGatePass :exec
-- Record that a run cleared the approval gate(s) governing a concrete deploy env
-- (#97 Phase 2). Written at approve time under the lane-env advisory lock; the
-- dispatch backstop reads it to refuse a stale deploy. ON CONFLICT DO NOTHING makes
-- a re-approve / replica race idempotent (a run passes a given env exactly once).
INSERT INTO run_gate_pass (run_id, pipeline_id, ref, counter, environment)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (run_id, environment) DO NOTHING;

-- name: DeleteRunGatePassForEnvs :exec
-- Drop a run's gate-pass markers for the given envs — used on rerun-revive, when a
-- re-armed gate makes the run's "cleared env" claim stale. Scoped to the run + the
-- specific envs so markers for still-passed (upstream) gates survive.
DELETE FROM run_gate_pass WHERE run_id = $1 AND environment = ANY($2::text[]);

-- name: CountPassedGates :one
-- How many of the named approval gates of a run have reached 'success'. The marker
-- for an env is written only when this equals the count of gates governing it (all
-- governing gates passed) — the just-approved gate is visible as success in the
-- caller's tx. Gates are never matrix (parser rejects approval+matrix), so name
-- uniquely identifies each gate's job_run.
SELECT count(*) FROM job_runs
WHERE run_id = $1 AND name = ANY($2::text[]) AND approval_gate = true AND status = 'success';

-- name: GetRunSupersedeContext :one
-- Run's OWN definition snapshot (migration 00067) + lane key (ref) + order
-- (counter), for the cascade supersede fire and the gate-pass marker. Reads
-- runs.definition — NOT pipelines.definition — so gate->env resolution matches the
-- shape the run was materialised from even after a later ApplyProject edits the
-- live pipeline.
SELECT pipeline_id, definition, ref, counter
FROM runs
WHERE id = $1;

-- name: GetStageRunOrdinal :one
-- The 0-based ordinal of a stage_run within its run. The cascade fire uses the
-- just-completed stage's ordinal to find the NEXT stage's ready gates.
SELECT ordinal FROM stage_runs WHERE id = $1;

-- name: SupersededAuditInfo :one
-- Counters for the run.superseded audit the effects listener emits: the victim's
-- own counter, plus the superseding run's id + counter (via superseded_by). One
-- row only when the run is actually superseded, so a spurious NOTIFY emits nothing.
SELECT v.counter AS superseded_counter, v.superseded_by AS by_run_id, n.counter AS by_counter
FROM runs v JOIN runs n ON n.id = v.superseded_by
WHERE v.id = $1 AND v.superseded_by IS NOT NULL;

-- name: ListRunningCancelRequestedForRun :many
-- Running jobs of a run that carry a pending cancel intent (supersede stamped
-- cancel_requested_at). The supersede effects listener pushes a CancelJob frame
-- per row so the container stops promptly instead of waiting for the agent's next
-- reconnect. agent_id is non-null by the predicate, so the listener can address a
-- frame to it directly.
SELECT id, agent_id
FROM job_runs
WHERE run_id = $1
  AND status = 'running'
  AND agent_id IS NOT NULL
  AND cancel_requested_at IS NOT NULL;

-- name: CancelActiveRun :one
-- Flips a run to 'canceled' only if it was still active. Idempotent:
-- a second call on a terminal run returns no rows so the handler
-- can answer 409. Returns the row id so the caller can tell the
-- update happened.
--
-- queue_reason is cleared in the same UPDATE so a canceled-while-
-- queued run doesn't carry a "waiting on #N" message into the
-- runs list. Doing it in this UPDATE (vs a follow-up
-- ClearRunQueueReason call) keeps the cancel atomic and saves a
-- round-trip.
UPDATE runs
SET status = 'canceled',
    finished_at = COALESCE(finished_at, NOW()),
    queue_reason = NULL,
    terminal_effects_required = true,
    terminal_effects_claimed_at = NULL,
    terminal_effects_at = NULL
WHERE id = $1 AND status IN ('queued', 'running')
-- service_generation returned in the SAME UPDATE (#97): the cancel cleanup carries it
-- as max_generation, so a rerun that revives this run into a higher generation keeps
-- its fresh pods. Capturing it atomically with the flip to canceled (not a separate
-- post-cancel read) closes the window where a revive bumps it before the read.
RETURNING id, service_generation;

-- name: GetJobRunForCancel :one
-- Thin row used by the job-scoped cancel handler. Returns the
-- structural pointers cancel needs (run_id, stage_run_id) plus the
-- decision inputs (status, agent_id) — `running` jobs are signaled
-- via gRPC (handler dispatches CancelJob), `queued` jobs flip
-- directly here and feed cascadeAfterJobCompletion. Distinguishes
-- "not found" from "already terminal" via pgx.ErrNoRows vs the
-- status check in the caller.
--
-- `FOR UPDATE` serialises against the scheduler's
-- ClaimJobForDispatch (which writes status='running' + agent_id
-- inside its own tx). Without the lock, a job_run that's queued
-- when we SELECT can be dispatched by the time CancelQueuedJobRun
-- UPDATEs — the UPDATE misses the predicate, we return 409
-- "already terminal" while the job is actually running. With the
-- lock, exactly one of (cancel commits / dispatch commits) wins;
-- the loser sees the post-commit state and routes correctly.
SELECT id, run_id, stage_run_id, name, status, agent_id, attempt, cancel_requested_at
FROM job_runs
WHERE id = $1
FOR UPDATE;

-- name: CancelQueuedJobRun :one
-- Flips a single job_run to 'canceled' ONLY when it's still queued.
-- `running` jobs go through the agent's gRPC CancelJob → JobResult
-- path so the audit trail records the actual stop time. Returns the
-- row id so the caller can tell whether the update happened (the
-- predicate could miss in a race with the scheduler dispatch path).
--
-- We DON'T pre-fill exit_code or error here — those columns are
-- agent-driven on running cancels, and for a queued cancel the
-- absence of an exit_code is the honest signal ("never started").
UPDATE job_runs
SET status      = 'canceled',
    finished_at = COALESCE(finished_at, NOW()),
    -- #207: a user's deliberate single-job cancel. cancel_origin='user_job' is
    -- what RerunJob's revival checks (IS DISTINCT FROM 'user_job') so an upstream
    -- rerun does NOT resurrect a queued job the user explicitly canceled.
    cancel_origin = COALESCE(cancel_origin, 'user_job')
WHERE id = $1 AND status = 'queued'
RETURNING id;

-- name: CancelRunJobs :many
-- #207: the run-scoped cancel's ONE job statement. In a single UPDATE it flips
-- queued/awaiting_approval jobs straight to 'canceled', and STAMPS running jobs
-- with cancel_requested_at (leaving them 'running' — the agent/watcher/reaper
-- finalises them to 'canceled' via CompleteJobRun's CASE). Both get
-- cancel_origin='user_run' (COALESCE = first-origin-wins). NO agent_id filter:
-- a server-managed native deploy (agent_id NULL) must be stamped too, so the
-- watcher/reaper sees the intent. RETURNS (id, agent_id, status) so the caller
-- fanouts a CancelJob frame ONLY to rows that are running AND agent_id.Valid;
-- native rows are driven by the watcher/reaper, not a frame.
--
-- Lock order (#207/#211): this runs FIRST in CancelRun (jobs), before stages
-- and the run, matching the completion cascade's job → stage → run order. The
-- CTE locks job rows by id ASC so every multi-row job batch shares one
-- intra-table order; presentation remains caller-owned.
WITH locked AS (
    SELECT j.id
    FROM job_runs j
    JOIN stage_runs s ON s.id = j.stage_run_id
    WHERE j.run_id = $1
      AND s.name != '_notifications'
      AND j.status IN ('queued', 'running', 'awaiting_approval')
    ORDER BY j.id
    FOR UPDATE OF j
)
UPDATE job_runs j
SET status = CASE WHEN j.status = 'running' THEN j.status ELSE 'canceled' END,
    finished_at = CASE WHEN j.status = 'running'
                       THEN j.finished_at ELSE COALESCE(j.finished_at, NOW()) END,
    cancel_requested_at = CASE WHEN j.status = 'running'
                              THEN COALESCE(j.cancel_requested_at, NOW())
                              ELSE j.cancel_requested_at END,
    cancel_origin = COALESCE(j.cancel_origin, 'user_run')
FROM locked
WHERE j.id = locked.id
RETURNING j.id, j.agent_id, j.status;

-- name: StampCancelRequestedAtForRun :many
-- Batch stamp of EVERY running job of a run, used by the SUPERSEDE terminalizer
-- (the run-cancel path uses CancelRunJobs instead). Stamps cancel_requested_at +
-- cancel_origin (COALESCE = first-origin-wins, e.g. 'supersede'). NO agent_id
-- filter (#207): a server-managed native deploy (agent_id NULL) must be stamped
-- too so the watcher/reaper honours the cancel — the caller fanouts a CancelJob
-- frame only to the returned rows whose agent_id IS valid. A dispatch landing in
-- the Revoke→Register window is rescued by the same replay + reaper paths.
-- #211: lock the batch by id ASC before updating, matching CancelRunJobs and
-- reaper cancel-finalization.
WITH locked AS (
    SELECT job_runs.id
    FROM job_runs
    WHERE job_runs.run_id = $1
      AND job_runs.status = 'running'
    ORDER BY job_runs.id
    FOR UPDATE
)
UPDATE job_runs j
SET cancel_requested_at = COALESCE(j.cancel_requested_at, NOW()),
    cancel_origin = COALESCE(j.cancel_origin, @origin)
FROM locked
WHERE j.id = locked.id
RETURNING j.id, j.agent_id;

-- name: StampCancelRequestedAt :one
-- Persists the cancel INTENT on a running job_run BEFORE the
-- handler attempts the gRPC dispatch. Decouples the cancel UX
-- from "is the agent's session alive in this instant" — even if
-- Dispatch fails because of a Revoke→Register race (the agent
-- pod is in flux), the intent survives. When the agent's new
-- session comes up it calls ListPendingCancelsForAgent and
-- honors the cancel; if it never comes back, the reaper
-- finalises the row via ReclaimPendingCancelsForOfflineAgent.
--
-- Idempotent on the timestamp: COALESCE keeps the FIRST cancel
-- request's at-time so the audit trail matches the first click
-- (a re-click that lands in the brief window between dispatch
-- attempts shouldn't reset the requested-at clock).
--
-- Predicate guard: only stamp when the row is STILL running (no-op on rows that
-- finished between the cancel handler's read and this write). NO agent_id filter
-- (#207): a server-managed native deploy runs with agent_id NULL and must be
-- stamped too — the watcher/reaper honours the intent since there is no agent
-- frame to send. The caller sends a CancelJob frame only when agent_id IS valid.
UPDATE job_runs
SET cancel_requested_at = COALESCE(cancel_requested_at, NOW()),
    cancel_origin = COALESCE(cancel_origin, 'user_job')
WHERE id = $1
  AND status = 'running'
RETURNING id, agent_id, cancel_requested_at;

-- name: ListPendingCancelsForAgent :many
-- The agent calls this right after Register + Connect lands so
-- it picks up any cancels that were requested while its session
-- was being recycled. Returns (job_run_id, run_id) pairs the
-- agent can issue local-cancel-equivalent handling on. The
-- agent then sends the usual JobResult(status=canceled) to
-- close out each row server-side — the existing result handler
-- finalises the status, and the cancel_requested_at column
-- becomes operationally redundant on that row (kept for the
-- audit trail's at-time).
--
-- Hits the partial index job_runs_pending_cancel_by_agent_idx;
-- index-only on the WHERE clause makes this a sub-millisecond
-- lookup even on a job_runs table in the millions.
SELECT id, run_id
FROM job_runs
WHERE agent_id = $1
  AND status = 'running'
  AND cancel_requested_at IS NOT NULL;

-- name: ReclaimPendingCancelsForOfflineAgent :many
-- The reaper's path for cancels that never reached an agent
-- because the agent went offline and stayed offline past the
-- cancel grace window. Finalises every still-running row that
-- belongs to an offline agent AND was cancel-requested as
-- 'canceled' with finished_at=NOW().
--
-- Why this lives in the reaper (not a hot path):
--
--   * The hot path (cancel handler) does not block on agent
--     liveness — it stamps cancel_requested_at and returns
--     202 immediately. The DB row stays 'running' from the
--     handler's perspective; the reaper does the finalising
--     when it's clear the agent isn't coming back.
--
--   * Latency of cancel finalisation = reaper tick interval +
--     offline-grace window. Both are operator-tunable; default
--     is ~5min total. Acceptable for a "we tried, agent gone"
--     case; the operator-visible status is 'canceling' in the
--     meantime via the cancel_requested_at column.
--
-- Liveness predicate mirrors the reaper's main path
-- (ListStaleRunningJobs in sweeper.sql) so a heartbeat-stale
-- agent that's still marked online doesn't accumulate
-- cancel-pending rows forever. Three failure shapes catch
-- everything except a perfectly healthy agent the replay path
-- still owns:
--
--   1. a.status = 'offline'  — explicit liveness flip; the
--      Connect-defer or the reaper has marked the row offline.
--   2. a.last_seen_at IS NULL — agent never sent a heartbeat
--      since this server started; either fresh-DB state or a
--      truly dead row.
--   3. a.last_seen_at < NOW() - grace — heartbeat stopped past
--      the grace window. agents.status may still be 'online'
--      if the offline-mark never fired (network partition;
--      Connect-defer crashed), but the heartbeat signal is
--      gone for real.
--
-- A perfectly healthy agent (status=online AND last_seen_at
-- recent) is skipped — the replay path is still expected to
-- land the cancel on its next Connect frame.
--
-- #211: lock the reclaimed job rows by id ASC before updating. This path later
-- cascades each row through stage/run rollup, so deterministic job lock order
-- keeps it aligned with cancel/supersede batches.
WITH locked AS (
    SELECT jr.id
    FROM job_runs jr
    JOIN agents a ON jr.agent_id = a.id
    WHERE jr.status = 'running'
      AND jr.cancel_requested_at IS NOT NULL
      AND (
            a.status = 'offline'
            OR a.last_seen_at IS NULL
            OR a.last_seen_at < NOW() - sqlc.arg(grace_interval)::INTERVAL
          )
    ORDER BY jr.id
    FOR UPDATE OF jr
)
UPDATE job_runs jr
SET status      = 'canceled',
    finished_at = COALESCE(finished_at, NOW())
FROM locked
WHERE jr.id = locked.id
RETURNING jr.id, jr.run_id, jr.stage_run_id, jr.agent_id, jr.attempt, jr.cancel_requested_at, jr.name;

-- name: ReclaimAbandonedNativeCancels :many
-- #207 native recovery: a server-managed native deploy runs with agent_id NULL and
-- is normally cancel-finalised by its deploy watcher (FinalizeDeployWatch). This is
-- the BACKSTOP for when the watch VANISHED (crash/manual delete) with the job still
-- running + cancel-requested — nobody else would ever finalise it (the offline-agent
-- reaper JOINs agents and so never matches a NULL agent). Terminalise 'canceled';
-- the caller cascades the stage/run + finalizes the revision in the SAME tx.
--
-- Two guards (Kleber invariant): (1) a GRACE window on cancel_requested_at so we
-- never race the watcher's own finalize on a freshly-stamped row; (2) NO deploy_watch
-- row of ANY status may exist for the job — a live/claimed watch still owns it.
-- #211: same id-ASC batch lock order as the agent-owned cancel reaper.
WITH locked AS (
    SELECT jr.id
    FROM job_runs jr
    WHERE jr.status = 'running'
      AND jr.agent_id IS NULL
      AND jr.cancel_requested_at IS NOT NULL
      AND jr.cancel_requested_at < NOW() - sqlc.arg(grace_interval)::INTERVAL
      AND NOT EXISTS (
          SELECT 1 FROM deploy_watches dw
          JOIN deployment_revisions dr ON dr.id = dw.deployment_revision_id
          WHERE dr.job_run_id = jr.id
      )
    ORDER BY jr.id
    FOR UPDATE
)
UPDATE job_runs jr
SET status = 'canceled', finished_at = COALESCE(finished_at, NOW())
FROM locked
WHERE jr.id = locked.id
RETURNING jr.id, jr.run_id, jr.stage_run_id, jr.attempt, jr.name;

-- name: GetLatestModificationForPipeline :one
-- Most recent modification across any material attached to a
-- pipeline. Powers "trigger latest" for manual runs. Ordered by
-- detected_at so the newest webhook delivery wins even when the
-- committer timestamp is older (rebases, fast-forwards of older
-- commits). A commit only a pull request brought in is never "latest": the run
-- would have another cause, and none of the PR protections.
SELECT m.id, m.material_id, m.revision, m.branch
FROM modifications m
JOIN materials mat ON mat.id = m.material_id
WHERE mat.pipeline_id = $1
  AND NOT m.from_pull_request
ORDER BY m.detected_at DESC
LIMIT 1;

-- name: OtherRunningRunForPipeline :one
-- Returns the run_id of an in-flight predecessor blocking the
-- pipeline's serial-concurrency gate, or pgx.ErrNoRows if none.
-- Used by the scheduler for two things on one query: (1) the busy
-- decision (leave queued vs proceed), and (2) the predecessor id to
-- stamp on runs.queue_reason so the UI can render "waiting on #N".
--
-- Replaces the prior boolean-returning OtherRunningRunExistsForPipeline
-- — the boolean was load-bearing for the decision alone, but the id
-- is needed for the operator-visibility surface (issue #4 path #2).
-- Excluded self so a re-entrant tick (scheduler evaluates the same
-- run twice) doesn't see itself as a blocker. LIMIT 1 is fine: any
-- one blocking run is enough to leave queued; we don't need the
-- full set.
SELECT id
FROM runs
WHERE pipeline_id = $1
  AND status = 'running'
  AND id <> $2
LIMIT 1;

-- name: ListAgentsForRun :many
-- Every distinct agent that ran (or is running) at least one job
-- of the given run, FILTERED to engines that can actually do the
-- cleanup work — k8s today. Used by the run-terminal
-- CleanupRunServices dispatch.
--
-- Why the engine filter:
--   - A mixed-engine run (job 1 on k8s, job 2 on docker) puts
--     BOTH agents on the unfiltered list. The docker agent's
--     CleanupRunServices is a no-op that returns
--     success-with-0-deleted, which the server's ok-counter
--     would mistakenly count as a successful cleanup,
--     masking the fact that the disconnected k8s agent's pods
--     never got reaped.
--   - Filtering at the SQL layer means the ok-count surfaces
--     ONLY engines that COULD have done useful work, so a "0
--     successful dispatches" log line is operationally
--     trustworthy.
--
-- agents.engine='' (empty / legacy / pre-v0.4.35) passes the
-- filter defensively — a rolling upgrade window where old agents
-- haven't been redeployed yet still gets best-effort cleanup
-- coverage; the value is overwritten on the next Register.
SELECT DISTINCT j.agent_id
FROM job_runs j
JOIN agents a ON a.id = j.agent_id
WHERE j.run_id = $1
  AND j.agent_id IS NOT NULL
  AND (a.engine = '' OR a.engine = 'kubernetes');

-- name: RunHasServices :one
-- Snapshot read: was the run created with a non-empty `Services`
-- block in its pipeline definition? Persisted on insert
-- (migration 00036) rather than computed live from
-- pipelines.definition, so an ApplyProject that adds/removes
-- services mid-run doesn't lie to the cleanup cascade. Defaults
-- to false when the run row is missing (cleanup skipped, safer
-- than fail-open here — operator can run manual sweep if a stale
-- leak surfaces).
SELECT has_services FROM runs WHERE id = $1;

-- name: SetRunQueueReason :exec
-- Sets runs.queue_reason on a still-queued run. Callers stamp this
-- AFTER the busy decision so the field reflects the latest tick's
-- reasoning. A run that flipped to a terminal status between the
-- scheduler's read and this write would write to a stale row;
-- the `status='queued'` guard turns that into a no-op rather than
-- planting a confusing message on a finished run.
UPDATE runs
SET queue_reason = $2
WHERE id = $1
  AND status = 'queued';

-- name: ClearRunQueueReason :exec
-- Clears queue_reason. Called by the scheduler when a run transitions
-- to running (predecessor finished, run is dispatchable). Also called
-- by terminal-transition paths so a canceled-while-queued run doesn't
-- carry a stale "waiting on #N" message in the runs list.
UPDATE runs
SET queue_reason = NULL
WHERE id = $1
  AND queue_reason IS NOT NULL;

-- name: ListDispatchableJobs :many
-- Returns queued jobs in the lowest-ordinal stage that still has queued or
-- running work. The scheduler does needs-satisfaction checking in Go so the
-- query stays readable; the stage gate is the only SQL-level constraint.
WITH active_stage AS (
    SELECT MIN(s.ordinal) AS ordinal
    FROM stage_runs s
    WHERE s.run_id = $1 AND s.status IN ('queued', 'running')
)
SELECT j.id, j.run_id, j.stage_run_id, j.name, j.matrix_key, j.image, j.status, j.needs, j.attempt, j.deploy_rollback
FROM job_runs j
JOIN stage_runs s ON s.id = j.stage_run_id
WHERE j.run_id = $1
  AND j.status = 'queued'
  AND j.agent_id IS NULL
  -- An approval gate is a state transition, never dispatched (#97 defence in
  -- depth): even if some path leaves a gate 'queued' — e.g. a rerun of the gate
  -- row — the scheduler must never hand it to an agent, where a task-less job
  -- would "pass" it without the allow-list / quorum / gate-pass marker.
  AND j.approval_gate = false
  AND s.ordinal = (SELECT ordinal FROM active_stage)
ORDER BY j.name, j.matrix_key NULLS FIRST;

-- name: CountDispatchableJobs :one
-- Global backlog for autoscaling (#185): job_runs that can be handed to an agent
-- RIGHT NOW — queued, unassigned, not an approval gate, in their run's active
-- (lowest-ordinal non-terminal) stage, AND whose run is not held back by the
-- serial-concurrency gate. This mirrors what the dispatcher actually delivers:
-- the stage gate of ListDispatchableJobs plus the serial gate of scheduler.go.
--
-- Only remaining looseness vs. real dispatch is needs-satisfaction (checked in
-- Go, not here), so this is a slight UPPER BOUND: a job whose deps haven't
-- finished yet still counts until they do. That's the correct bias for a
-- scale-UP signal (the job WILL want an agent). It never counts future-stage,
-- already-assigned, or serial-gated work — the failure modes of a raw
-- status='queued' count, since every stage's jobs are created 'queued' upfront.
--
-- Performance (this runs each scheduler tick, per replica):
--   * Drives from `runs` via the partial idx_runs_status (non-terminal runs
--     only) — NOT a status scan of stage_runs (which has no status index); the
--     stage lookup rides UNIQUE(run_id,name) and the job join rides
--     idx_job_runs_run_id + the partial idx_job_runs_status. Bounded by live
--     runs, not total history.
WITH active_runs AS (
    SELECT r.id, r.pipeline_id, r.definition
    FROM runs r
    WHERE r.status IN ('queued', 'running')
),
dispatchable_runs AS (
    -- Drop serial runs gated behind a running sibling: the dispatcher leaves
    -- them queued (scheduler.go serial gate), so their jobs can't reach an agent
    -- now and must not inflate the fleet. Mirrors the gate exactly — gated iff
    -- THIS run is serial AND another run of the same pipeline is running.
    SELECT ar.id
    FROM active_runs ar
    WHERE NOT (
        ar.definition->>'Concurrency' = 'serial'
        AND EXISTS (
            SELECT 1 FROM runs sib
            WHERE sib.pipeline_id = ar.pipeline_id
              AND sib.status = 'running'
              AND sib.id <> ar.id
        )
    )
),
active_stage AS (
    SELECT s.run_id, MIN(s.ordinal) AS ordinal
    FROM stage_runs s
    JOIN dispatchable_runs dr ON dr.id = s.run_id
    WHERE s.status IN ('queued', 'running')
    GROUP BY s.run_id
)
SELECT COUNT(*)::bigint AS dispatchable_jobs
FROM job_runs j
JOIN stage_runs s ON s.id = j.stage_run_id
JOIN active_stage a ON a.run_id = j.run_id AND a.ordinal = s.ordinal
WHERE j.status = 'queued'
  AND j.agent_id IS NULL
  AND j.approval_gate = false;

-- name: AssignJob :one
-- Moves a queued, unassigned job to running and records the agent. The status
-- predicate prevents a race where two scheduler ticks pick the same job.
--
-- `attempt` flows back so the scheduler can RecordAssignment on the
-- target session — the result handler then validates the (agent,
-- attempt) snapshot to refuse stale results from revoked sessions
-- whose job got redispatched to the same agent_id on a higher
-- attempt. See sessions.Session.RecordAssignment.
UPDATE job_runs
SET status = 'running', agent_id = $2, started_at = NOW()
WHERE id = $1 AND status = 'queued' AND agent_id IS NULL
RETURNING id, run_id, stage_run_id, name, matrix_key, image, status, agent_id, attempt;

-- name: StartServerManagedJob :one
-- Moves a queued job to running with NO agent — the native deploy takeover
-- (ADR-0001, Model A): the server drives the sync + watch instead of an agent.
-- Same queued+unassigned predicate as AssignJob (races between ticks resolve to one
-- winner), and it returns the CURRENT attempt (AssignJob doesn't bump either) so the
-- deployment_revision's (job_run_id, attempt) key stays consistent with the rest of
-- the system. The caller creates the revision + deploy_watch in the SAME tx, so the
-- reaper never observes a running-no-agent job without its owning watch.
UPDATE job_runs
SET status = 'running', started_at = NOW()
WHERE id = $1 AND status = 'queued' AND agent_id IS NULL
RETURNING id, run_id, stage_run_id, name, attempt;

-- name: UnassignJob :one
-- Rolls back an AssignJob whose Dispatch failed downstream (busy
-- session queue, session vanished between AssignJob commit and the
-- gRPC send). Snapshot-validating CAS — only undoes the row if it's
-- still (running, $agentID, $attempt), matching exactly what we
-- just claimed. Anything else means a reaper / fence already moved
-- the row out from under us and our undo would clobber legitimate
-- state. Returns the run_id so the caller can fire a NOTIFY to
-- nudge the scheduler back into the dispatch loop.
--
-- TWO-OUTCOME (#207): the outcome depends on whether a cancel was stamped
-- between AssignJob and the failed Dispatch.
--
--   * NO cancel_requested_at → back to (queued, NULL agent, attempt unchanged) —
--     the attempt counter detects crashes mid-execution; a dispatch that never
--     reached the agent doesn't count. The cancel stamp+origin are cleared (there's
--     nothing to replay against; the next AssignJob may pick a different agent).
--   * cancel_requested_at SET → the operator canceled in the AssignJob→Dispatch
--     window. Do NOT resurrect the job into 'queued' (that would erase the cancel).
--     Terminalise 'canceled', KEEP cancel_requested_at + cancel_origin (audit at-time
--     + who), and let the caller cascade the stage/run IN THE SAME TX.
--
-- logs_archive_uri / logs_archived_at = NULL either way: a redispatch picking the
-- row up must not read a stale archive pointer (mirrors the RerunJob reset list).
--
-- Snapshot-CAS: only acts on (running, $agentID, $attempt) — anything else means a
-- reaper/fence moved the row and our undo would clobber legitimate state.
UPDATE job_runs
SET status              = CASE WHEN cancel_requested_at IS NOT NULL THEN 'canceled' ELSE 'queued' END,
    agent_id            = CASE WHEN cancel_requested_at IS NOT NULL THEN agent_id   ELSE NULL END,
    started_at          = CASE WHEN cancel_requested_at IS NOT NULL THEN started_at ELSE NULL END,
    finished_at         = CASE WHEN cancel_requested_at IS NOT NULL THEN NOW()      ELSE finished_at END,
    cancel_requested_at = CASE WHEN cancel_requested_at IS NOT NULL THEN cancel_requested_at ELSE NULL END,
    cancel_origin       = CASE WHEN cancel_requested_at IS NOT NULL THEN cancel_origin       ELSE NULL END,
    logs_archive_uri    = NULL,
    logs_archived_at    = NULL
WHERE id = $1
  AND status = 'running'
  AND agent_id = $2
  AND attempt = @expected_attempt::int
RETURNING id, run_id, stage_run_id, status;

-- name: MarkRunRunningIfQueued :exec
UPDATE runs
SET status = 'running', started_at = COALESCE(started_at, NOW())
WHERE id = $1 AND status = 'queued';

-- name: MarkStageRunningIfQueued :exec
UPDATE stage_runs
SET status = 'running', started_at = COALESCE(started_at, NOW())
WHERE id = $1 AND status = 'queued';

-- name: ListQueuedRunIDs :many
-- Runs the scheduler's tick reconsiders: both freshly queued ones and
-- already-running runs that may have a queued job waiting (re-queued by the
-- reaper, blocked waiting for a next stage, etc.).
SELECT id FROM runs WHERE status IN ('queued', 'running') ORDER BY created_at;

-- name: ListJobOutputsForRun :many
-- Reads (name, matrix_key, outputs) for every job_run in the given
-- run whose name appears in @names. Used by the scheduler during
-- dispatch to resolve `${{ needs.<job>.outputs.<key> }}` refs in a
-- downstream job's `with:` / `env:` / `script:` (issue #10).
--
-- Outputs are NOT NULL DEFAULT '{}' on the column, so a job that
-- ran without writing outputs returns an empty map — the
-- substitution layer surfaces "key missing" as a hard error
-- (operator referenced a key the upstream never produced) rather
-- than silently substituting empty.
--
-- Why scoped by run_id + name list (not just run_id): a typical
-- needs: list is 1–3 names, the run has 10–50 job_runs. Filtering
-- at SQL avoids dragging unrelated rows + their JSONB payloads
-- across the wire. matrix_key returns so the scheduler's
-- groupNeedsOutputs can route each row to the right table:
-- matrix_key='' rows fold into NeedsOutputs (bare-ref path),
-- matrix_key!='' rows go into MatrixNeedsOutputs (issue #21
-- selector path).
SELECT name, matrix_key, status, outputs
FROM job_runs
WHERE run_id = $1
  AND name = ANY(@names::text[]);

-- name: GetRunForDispatch :one
-- definition is the run's OWN snapshot (migration 00067): what a run executes is
-- fixed when it is created, whatever is applied to the pipeline afterwards. Only
-- runs that predate the snapshot carry '{}' and fall back to the pipeline.
--
-- project_notifications matters only to runs created before inherited
-- notifications were captured in that snapshot; newer ones never read it.
--
-- r.cause + r.cause_detail come along because scheduler/civars.go
-- materialises CI_CAUSE + the cause-specific env vars from them
-- (CI_PULL_REQUEST_* / CI_TAG_* / CI_UPSTREAM_*).
-- Adding the columns here costs one extra row width on a hot path
-- query that already loads the JSONB definition — negligible vs.
-- the round trip we'd otherwise need to fetch them separately.
--
-- derived_from_pull_request: the run descends from a pull request under a cause that
-- carries none of its restrictions. Runs with cause 'pull_request' are not included.
SELECT r.id, r.pipeline_id, p.project_id, r.counter, r.status, r.revisions, r.ref,
       r.cause, r.cause_detail, r.service_generation,
       COALESCE(NULLIF(r.definition, '{}'::jsonb), p.definition) AS definition, p.config_path,
       pr.notifications AS project_notifications,
       pr.slug AS project_slug,
       (r.cause <> 'pull_request' AND run_from_pull_request(r.id))::boolean AS derived_from_pull_request
FROM runs r
JOIN pipelines p ON p.id = r.pipeline_id
JOIN projects pr ON pr.id = p.project_id
WHERE r.id = $1
LIMIT 1;

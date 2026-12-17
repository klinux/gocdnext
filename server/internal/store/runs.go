package store

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/gocdnext/gocdnext/server/internal/db"
	"github.com/gocdnext/gocdnext/server/pkg/domain"
)

// RunQueuedChannel is the PostgreSQL NOTIFY channel the scheduler listens on
// to pick up freshly queued runs. Payload is the run_id as a plain UUID string.
const RunQueuedChannel = "run_queued"

// SupersededRunChannel is the NOTIFY channel supersede emits on (in-tx, per
// victim) so the scheduler fires the external effects of a supersede-cancel —
// CancelJob frames to still-running jobs + service cleanup. Payload is the
// superseded run_id as a plain UUID string. Transactional: a victim rolled back
// by the per-victim savepoint (lock-timeout bail) emits nothing.
const SupersededRunChannel = "run_superseded"

// CreateRunFromModificationInput bundles everything needed to spawn a run
// triggered by a matched modification (typically a webhook push). It is kept
// intentionally concrete — other trigger flows (upstream, cron, manual) will
// adapt onto a shared createRun internal once they land.
type CreateRunFromModificationInput struct {
	PipelineID     uuid.UUID
	MaterialID     uuid.UUID
	ModificationID int64
	Revision       string
	Branch         string
	Provider       string
	Delivery       string
	TriggeredBy    string
	// Cause + CauseDetail override the default cause="webhook" run
	// labelling. Empty Cause keeps the existing webhook default;
	// callers tagging a run as `pull_request` (etc.) supply both.
	// CauseDetail is merged onto the provider/delivery metadata —
	// keys in CauseDetail win if a conflict arises.
	Cause       string
	CauseDetail json.RawMessage
}

type StageRunRef struct {
	ID      uuid.UUID
	Name    string
	Ordinal int
}

type JobRunRef struct {
	ID         uuid.UUID
	StageRunID uuid.UUID
	Name       string
	MatrixKey  string
}

type RunCreated struct {
	RunID     uuid.UUID
	Counter   int64
	StageRuns []StageRunRef
	JobRuns   []JobRunRef
	// Superseded lists older lane siblings this run's creation-time supersede
	// pass canceled (#97, empty unless supersede is on and a stage-0 gate is
	// ready). The caller fires the external effects post-commit — CancelJob
	// frames to RunningJobs, service cleanup — mirroring CancelRunResult.
	Superseded []SupersededRun
}

// CreateRunFromModification materializes a queued run triggered by a matched
// webhook modification. Thin adapter over insertRunSkeleton — all the heavy
// lifting (counter + stage_runs + job_runs + NOTIFY) lives there so other
// trigger paths (upstream, cron, manual) share the same insertion logic.
func (s *Store) CreateRunFromModification(ctx context.Context, in CreateRunFromModificationInput) (RunCreated, error) {
	return s.createRunFromModification(ctx, in, runHooks{})
}

// createRunFromModification is CreateRunFromModification with optional run-tx
// hooks (store-internal) so a caller can make "create the run + record
// something" atomic — see RerunForAppDelivery.
func (s *Store) createRunFromModification(ctx context.Context, in CreateRunFromModificationInput, hooks runHooks) (RunCreated, error) {
	base := map[string]any{
		"provider":        in.Provider,
		"delivery":        in.Delivery,
		"material_id":     in.MaterialID.String(),
		"modification_id": in.ModificationID,
	}
	// Caller-provided cause_detail is merged last so PR metadata (or
	// whatever other trigger adds) takes precedence on a key clash.
	if len(in.CauseDetail) > 0 {
		var extra map[string]any
		if err := json.Unmarshal(in.CauseDetail, &extra); err == nil {
			for k, v := range extra {
				base[k] = v
			}
		}
	}
	causeDetail, _ := json.Marshal(base)
	revisions, _ := json.Marshal(map[string]any{
		in.MaterialID.String(): map[string]string{
			"revision": in.Revision,
			"branch":   in.Branch,
		},
	})
	cause := in.Cause
	if cause == "" {
		cause = string(domain.CauseWebhook)
	}
	// Supersede lane key (#97): the branch, EXCEPT for a pull_request where the
	// lane is pr:<number>. Two PRs (or forks) can share a head-ref name
	// ("fix/foo"); keying PR runs by number keeps each PR its own lane so a new
	// commit to PR #5 supersedes only PR #5, never PR #6. A missing/malformed
	// pr_number falls back to the branch lane rather than minting a garbage lane.
	laneRef := in.Branch
	if cause == string(domain.CausePullRequest) {
		if pr, ok := prLaneRef(base["pr_number"]); ok {
			laneRef = pr
		}
	}
	return s.insertRunSkeleton(ctx, insertRunSkeletonInput{
		PipelineID:  in.PipelineID,
		Cause:       cause,
		CauseDetail: causeDetail,
		Revisions:   revisions,
		TriggeredBy: in.TriggeredBy,
		Ref:         laneRef,
		hooks:       hooks,
	})
}

// runHooks lets a caller run extra store work INSIDE the run-creation
// transaction so "create a run + X" is atomic (e.g. claim a GitHub App webhook
// delivery). Both hooks use the tx-bound querier q; returning an error rolls
// the WHOLE tx back (no run created). Store-internal (unexported fields).
//
//   - before runs FIRST, before NextRunCounter/InsertRun — the place to claim
//     an idempotency key so a concurrent duplicate loses the claim here (cheap)
//     instead of colliding on the (pipeline_id, counter) unique later.
//   - after runs once the run row exists (runID known), before commit — e.g. to
//     link the claimed delivery to the run it produced.
type runHooks struct {
	before func(ctx context.Context, q *db.Queries) error
	after  func(ctx context.Context, q *db.Queries, runID uuid.UUID) error
}

// insertRunSkeletonInput is the minimal payload for creating a queued run:
// whatever already-serialized cause + revisions the caller computed.
type insertRunSkeletonInput struct {
	PipelineID  uuid.UUID
	Cause       string
	CauseDetail json.RawMessage
	Revisions   json.RawMessage
	TriggeredBy string
	// Ref is the supersede lane key — the triggering branch (#97). Empty for
	// tag / manual-no-branch → one lane per pipeline. Capped at maxRefLen at
	// stamp time (the single write point) so the lane index can't hit the
	// Postgres btree entry limit on a pathological webhook ref.
	Ref string
	// hooks (optional) run inside the run-creation tx — see runHooks.
	hooks runHooks
}

// maxRefLen caps the stamped runs.ref. Git refs are far shorter; truncation
// only ever WIDENS a lane (over-supersede — the safe direction).
const maxRefLen = 255

func capRef(ref string) string {
	if len(ref) <= maxRefLen {
		return ref
	}
	// Truncate on a rune boundary — a byte cut mid-rune would emit invalid
	// UTF-8 and Postgres would reject the TEXT insert.
	cut := maxRefLen
	for cut > 0 && !utf8.RuneStart(ref[cut]) {
		cut--
	}
	return ref[:cut]
}

// prLaneRef derives the "pr:<n>" supersede lane from a webhook's pr_number,
// accepting only a positive INTEGER (a JSON number decodes to float64, but
// json.Number / int / a clean decimal string are tolerated too). Anything else
// — non-integer, zero/negative, malformed — returns ok=false so the caller
// falls back to the branch lane instead of minting a garbage identity like
// "pr:5.0" or "pr:abc". The lane is a correctness-critical supersede key.
func prLaneRef(prNumber any) (string, bool) {
	var n int64
	switch v := prNumber.(type) {
	case float64:
		if v < 1 || v != math.Trunc(v) {
			return "", false
		}
		n = int64(v)
	case json.Number:
		i, err := v.Int64()
		if err != nil || i < 1 {
			return "", false
		}
		n = i
	case int:
		if v < 1 {
			return "", false
		}
		n = int64(v)
	case int64:
		if v < 1 {
			return "", false
		}
		n = v
	case string:
		i, err := strconv.ParseInt(v, 10, 64)
		if err != nil || i < 1 {
			return "", false
		}
		n = i
	default:
		return "", false
	}
	return "pr:" + strconv.FormatInt(n, 10), true
}

// serviceNames extracts the declared service names from a pipeline
// definition for the runs.service_names snapshot (migration 00055).
// Callers pass the SAME decoded def used to compute has_services and to
// materialise stages/jobs, so the snapshot stays drift-consistent under
// concurrent ApplyProject. Returns an empty (non-nil) slice when the
// pipeline declares no services — a nil would also be a valid TEXT[]
// param, but an empty slice keeps the stamped value identical to the
// column's '{}' default.
func serviceNames(def domain.Pipeline) []string {
	names := make([]string, 0, len(def.Services))
	for _, svc := range def.Services {
		names = append(names, svc.Name)
	}
	return names
}

// insertRunSkeleton owns the run-creation transaction: begin, the before-hook,
// loading + decoding the pipeline's already-effective definition from the DB,
// then delegating row materialisation to insertRunRowsTx, and finally commit +
// post-commit audit drain. Trigger-specific code prepares cause+revisions and
// calls in.
func (s *Store) insertRunSkeleton(ctx context.Context, in insertRunSkeletonInput) (RunCreated, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return RunCreated{}, fmt.Errorf("store: create run: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := s.q.WithTx(tx)

	// before-hook FIRST — before the counter/InsertRun. A claim here means a
	// concurrent duplicate loses on the ledger PK (cheap) rather than colliding
	// on runs' (pipeline_id, counter) unique after the expensive work.
	if in.hooks.before != nil {
		if err := in.hooks.before(ctx, q); err != nil {
			return RunCreated{}, err
		}
	}

	pipelineRow, err := q.GetPipelineDefinition(ctx, pgUUID(in.PipelineID))
	if err != nil {
		return RunCreated{}, fmt.Errorf("store: create run: load pipeline %s: %w", in.PipelineID, err)
	}
	runDef, err := effectiveDefFromBytes(pipelineRow.Definition)
	if err != nil {
		return RunCreated{}, fmt.Errorf("store: create run: %w", err)
	}
	if len(runDef.pipeline.Stages) == 0 {
		return RunCreated{}, fmt.Errorf("store: create run: pipeline %s has no stages", in.PipelineID)
	}

	var pendingAuditEmits []AuditEmit
	result, err := s.insertRunRowsTx(ctx, tx, q, runRowsSpec{
		PipelineID:    in.PipelineID,
		Def:           runDef,
		ProjectNotifs: pipelineRow.ProjectNotifications,
		Cause:         in.Cause,
		CauseDetail:   in.CauseDetail,
		Revisions:     in.Revisions,
		TriggeredBy:   in.TriggeredBy,
		Ref:           in.Ref,
		AfterHook:     in.hooks.after,
	}, &pendingAuditEmits)
	if err != nil {
		return RunCreated{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return RunCreated{}, fmt.Errorf("store: create run: commit: %w", err)
	}

	// Drain queued audit events post-commit. A failure here logs but does not
	// break the caller — the run already exists, and losing a single audit row
	// is preferable to surfacing audit outage as a run-creation failure.
	for _, emit := range pendingAuditEmits {
		if _, err := s.EmitAuditEvent(ctx, emit); err != nil {
			slog.Warn("store: audit emit failed (quorum override)",
				"err", err, "target_id", emit.TargetID, "action", emit.Action)
		}
	}
	return result, nil
}

// runDefinition couples an effective pipeline definition with its EXACT snapshot
// bytes so the two can never disagree — a run materialises `pipeline` and
// persists `bytes` as runs.definition. The fields are unexported; a caller can't
// assemble a mismatched pair, only build one via a constructor that guarantees
// `bytes` is a canonical serialisation of `pipeline`.
type runDefinition struct {
	pipeline domain.Pipeline
	bytes    []byte
}

// effectiveDefFromBytes builds a runDefinition by decoding canonical bytes — the
// DB-effective path, where the stored bytes are authoritative and the pipeline
// is derived from them.
func effectiveDefFromBytes(bytes []byte) (runDefinition, error) {
	var p domain.Pipeline
	if err := json.Unmarshal(bytes, &p); err != nil {
		return runDefinition{}, fmt.Errorf("store: decode definition: %w", err)
	}
	return runDefinition{pipeline: p, bytes: bytes}, nil
}

// effectiveDefFromPipeline builds a runDefinition by serialising the pipeline —
// the PR-head path, where the pipeline (e.g. post-ApplyPolicies) is authoritative.
// Uses the same marshaller as ApplyProject so the snapshot form matches the
// DB-effective path byte-for-byte.
func effectiveDefFromPipeline(p domain.Pipeline) (runDefinition, error) {
	bytes, err := marshalPipelineDefinition(&p)
	if err != nil {
		return runDefinition{}, fmt.Errorf("store: marshal effective definition: %w", err)
	}
	return runDefinition{pipeline: p, bytes: bytes}, nil
}

// withInheritedNotifications resolves notification inheritance into the
// definition, so the snapshot holds the list the run was created with and a later
// change to the project's list can't reach it:
//
//	pipeline silent (nil)         → inherit from project
//	pipeline explicit, non-empty  → use pipeline (project ignored)
//	pipeline explicit, empty ([]) → use pipeline (opt-out; project ignored)
//
// The store-side JSON round-trip preserves nil vs empty on the pipeline side
// (parser pre-allocates `[]` when the YAML key is present, leaves nil when
// absent) so this check is reliable. Nothing to inherit returns the definition
// untouched, bytes included.
func withInheritedNotifications(def runDefinition, projectNotifs []byte) (runDefinition, error) {
	if def.pipeline.Notifications != nil || len(projectNotifs) == 0 {
		return def, nil
	}
	var inherited []domain.Notification
	if err := json.Unmarshal(projectNotifs, &inherited); err != nil {
		return runDefinition{}, fmt.Errorf("store: decode project notifications: %w", err)
	}
	if len(inherited) == 0 {
		return def, nil
	}
	p := def.pipeline
	p.Notifications = inherited
	return effectiveDefFromPipeline(p)
}

// runRowsSpec carries an ALREADY-EFFECTIVE definition (coupled to its exact
// snapshot bytes via runDefinition) plus the pipeline/project metadata needed to
// materialise a run's rows inside a caller-owned transaction. No override or PR
// logic lives here — both the DB-effective path and (later) the PR-head path
// share it verbatim.
type runRowsSpec struct {
	PipelineID    uuid.UUID     // the pipeline the run belongs to AND supersedes within
	Def           runDefinition // effective definition + its exact snapshot bytes
	ProjectNotifs []byte        // project-level notifications, inherited into the snapshot (nil ok)
	Cause         string
	CauseDetail   json.RawMessage
	Revisions     json.RawMessage
	TriggeredBy   string
	Ref           string
	AfterHook     func(ctx context.Context, q *db.Queries, runID uuid.UUID) error
}

// insertRunRowsTx materialises run + stages + jobs (+ approval gates, supersede
// lane firing, notification stage, run_queued NOTIFY, and the after-hook) from
// an effective def, inside the caller's transaction. It neither begins/commits
// the tx nor drains audits: the caller owns the tx lifecycle and drains the
// audit emits appended to pendingAuditEmits AFTER it commits.
func (s *Store) insertRunRowsTx(ctx context.Context, tx pgx.Tx, q *db.Queries, in runRowsSpec, pendingAuditEmits *[]AuditEmit) (RunCreated, error) {
	counter, err := q.NextRunCounter(ctx, pgUUID(in.PipelineID))
	if err != nil {
		return RunCreated{}, fmt.Errorf("store: create run: counter: %w", err)
	}
	runDef, err := withInheritedNotifications(in.Def, in.ProjectNotifs)
	if err != nil {
		return RunCreated{}, err
	}
	def := runDef.pipeline

	// has_services / service_names are both computed from the SAME def
	// we just decoded — not re-read inside the SQL — so an ApplyProject
	// racing this tx can't make either snapshot disagree with the
	// stages/jobs we materialise below. Without this care, READ
	// COMMITTED would let two SELECTs against pipelines.definition
	// return different values within the same store call.
	runRow, err := q.InsertRun(ctx, db.InsertRunParams{
		PipelineID:   pgUUID(in.PipelineID),
		Counter:      counter,
		Cause:        in.Cause,
		CauseDetail:  in.CauseDetail,
		Revisions:    in.Revisions,
		TriggeredBy:  nullableString(in.TriggeredBy),
		HasServices:  len(def.Services) > 0,
		ServiceNames: serviceNames(def),
		Ref:          capRef(in.Ref),
		// Snapshot the effective definition (#97): dispatch and the gate->env
		// resolution at approve / cascade time read THIS, not the since-drifted
		// pipelines.definition. Same bytes as `def`, so the snapshot can't disagree
		// with the stages/jobs we materialise.
		Definition: runDef.bytes,
	})
	if err != nil {
		return RunCreated{}, fmt.Errorf("store: insert run: %w", err)
	}

	result := RunCreated{RunID: fromPgUUID(runRow.ID), Counter: runRow.Counter}

	// pendingAuditEmits is filled inside the gate-materialisation
	// loop and drained AFTER tx.Commit. Audit must not couple the
	// tx to the audit_events table's availability — best-effort is
	// the package contract. Only quorum overrides (not unchanged
	// gates) push entries, keeping audit noise proportional to
	// actual policy events. The slice is caller-owned (a pointer param) so the
	// audit drain runs after the caller commits the tx.
	stageIDByName := make(map[string]uuid.UUID, len(def.Stages))
	for i, name := range def.Stages {
		row, err := q.InsertStageRun(ctx, db.InsertStageRunParams{
			RunID:   runRow.ID,
			Name:    name,
			Ordinal: int32(i),
		})
		if err != nil {
			return RunCreated{}, fmt.Errorf("store: insert stage %s: %w", name, err)
		}
		id := fromPgUUID(row.ID)
		stageIDByName[name] = id
		result.StageRuns = append(result.StageRuns, StageRunRef{ID: id, Name: name, Ordinal: i})
	}

	for _, job := range def.Jobs {
		stageID, ok := stageIDByName[job.Stage]
		if !ok {
			return RunCreated{}, fmt.Errorf("store: job %q references unknown stage %q", job.Name, job.Stage)
		}
		needs := job.Needs
		if needs == nil {
			needs = []string{}
		}
		combos := expandMatrix(job.Matrix)
		for _, combo := range combos {
			key := matrixKey(combo)
			row, err := q.InsertJobRun(ctx, db.InsertJobRunParams{
				RunID:      runRow.ID,
				StageRunID: pgUUID(stageID),
				Name:       job.Name,
				MatrixKey:  nullableString(key),
				Image:      nullableString(job.Image),
				Needs:      needs,
				// A job that mutates external state (deploy: / environment:)
				// is NOT safe to auto-retry after a disruption — a partially
				// applied mutation would re-run. Stamp it once here so the
				// reaper + the disruption-retry path gate on it cheaply.
				RetryUnsafe: job.TargetEnvironment() != "",
			})
			if err != nil {
				return RunCreated{}, fmt.Errorf("store: insert job %s[%s]: %w", job.Name, key, err)
			}
			// Approval gates get the same INSERT as regular jobs
			// then a follow-up UPDATE that stamps the gate fields
			// + flips status to awaiting_approval. Keeping this
			// out of InsertJobRun avoids regenerating sqlc for a
			// niche branch; the UPDATE runs in the same tx so a
			// crash between INSERT and UPDATE rolls everything
			// back. The scheduler's dispatch query filters on
			// status='queued' so these rows are invisible to it
			// until someone approves.
			if job.Approval != nil {
				approvers := job.Approval.Approvers
				if approvers == nil {
					approvers = []string{}
				}
				approverGroups := job.Approval.ApproverGroups
				if approverGroups == nil {
					approverGroups = []string{}
				}
				required := job.Approval.Required
				if required < 1 {
					required = 1
				}
				// Resolve PR-label-driven quorum override at
				// materialisation: snapshot of cause_detail
				// (write-once on insert above) intersected with
				// the job's quorum_by_label. The label disparadora
				// is persisted alongside approval_required so the
				// UI + audit can explain WHY this gate is at the
				// effective quorum. Returns (baseRequired, "") when
				// no override fires — the strict default, matching
				// the pre-feature shape.
				effectiveRequired, overrideLabel := resolveEffectiveQuorum(
					in.Cause, in.CauseDetail, required, job.Approval.QuorumByLabel)
				var quorumLabel any
				if overrideLabel != "" {
					quorumLabel = overrideLabel
				}
				if _, err := tx.Exec(ctx, `
					UPDATE job_runs
					SET approval_gate         = true,
					    approvers             = $2,
					    approver_groups       = $3,
					    approval_required     = $4,
					    approval_description  = $5,
					    approval_quorum_label = $6,
					    awaiting_since        = NOW(),
					    status                = 'awaiting_approval'
					WHERE id = $1
				`, row.ID, approvers, approverGroups, effectiveRequired,
					job.Approval.Description, quorumLabel); err != nil {
					return RunCreated{}, fmt.Errorf("store: mark approval gate %s: %w", job.Name, err)
				}
				// Queue an audit event for AFTER the tx commits. Audit
				// inside the tx would couple the run creation to the
				// audit table's availability; queueing keeps audit
				// best-effort (the only acceptable shape per the
				// audit package contract). Stamp only when an
				// override actually fired — quorum-unchanged gates
				// don't deserve audit noise.
				if overrideLabel != "" {
					*pendingAuditEmits = append(*pendingAuditEmits, AuditEmit{
						Action:     AuditActionApprovalQuorumOverride,
						TargetType: "job_run",
						TargetID:   fromPgUUID(row.ID).String(),
						Metadata: map[string]any{
							"run_id":             result.RunID.String(),
							"job_name":           job.Name,
							"matrix_key":         key,
							"base_required":      required,
							"effective_required": effectiveRequired,
							"label":              overrideLabel,
							"cause":              in.Cause,
						},
					})
				}
			}
			result.JobRuns = append(result.JobRuns, JobRunRef{
				ID:         fromPgUUID(row.ID),
				StageRunID: stageID,
				Name:       job.Name,
				MatrixKey:  key,
			})
		}
	}

	// #97 supersede fire point (creation). If this pipeline opts in AND the new
	// run is now a pending contender at a stage-0 approval gate, clear older lane
	// siblings pending for the same env. Stage-0 gates are the only gates "ready"
	// at creation (nothing precedes them); inline gates fire later from the
	// completion cascade. Guarded by the cheap Supersede check so non-opted
	// pipelines pay nothing. supersedeLaneSiblings runs in THIS tx (atomic DB
	// terminalization); external effects fire post-commit off result.Superseded.
	if def.Supersede == domain.SupersedeBranch || def.Supersede == domain.SupersedePipeline {
		if readyEnvs, ready := def.ReadyGateEnvsAtStart(); ready {
			laneRef := ""
			if def.Supersede == domain.SupersedeBranch {
				laneRef = capRef(in.Ref)
			}
			victims, err := s.supersedeLaneSiblings(ctx, tx, supersedeInput{
				PipelineID:   in.PipelineID,
				Ref:          laneRef,
				LaneMode:     def.Supersede,
				NewerRunID:   result.RunID,
				NewerCounter: result.Counter,
				ReadyEnvs:    readyEnvs,
				Def:          def,
			})
			if err != nil {
				return RunCreated{}, fmt.Errorf("store: supersede lane siblings: %w", err)
			}
			// External effects (CancelJob frames, service cleanup, run.superseded
			// audit) fire uniformly from the scheduler's run_superseded listener,
			// which supersedeLaneSiblings NOTIFYs per victim — no per-fire-point
			// audit drain here (the cascade fire has none either).
			result.Superseded = victims
		}
	}

	// Synth stage for notifications. Appended after the user's
	// stages so it runs after everything else finishes. Each entry
	// becomes one job_run keyed by its index — the scheduler reads
	// the index back via domain.NotificationIndexFromName to fetch
	// the spec (uses/with/secrets) at dispatch time, and the on:
	// trigger decides whether to actually run the job based on
	// user stages' aggregate outcome. Zero entries → no synth
	// stage, keeping the hot path free of extra work.
	if err := synthesizeNotificationStage(ctx, q, runRow.ID, len(def.Stages), def.Notifications, &result); err != nil {
		return RunCreated{}, err
	}

	if _, err := tx.Exec(ctx, "SELECT pg_notify($1, $2)", RunQueuedChannel, result.RunID.String()); err != nil {
		return RunCreated{}, fmt.Errorf("store: notify run_queued: %w", err)
	}

	// after-hook: the run row now exists (result.RunID). Runs on THIS tx's
	// querier; an error rolls the whole run creation back (the caller's deferred
	// Rollback), so the run + the hook's writes are all-or-nothing. The caller
	// owns commit + the post-commit audit drain.
	if in.AfterHook != nil {
		if err := in.AfterHook(ctx, q, result.RunID); err != nil {
			return RunCreated{}, err
		}
	}
	return result, nil
}

// synthesizeNotificationStage inserts a single `_notifications`
// stage and one job_run per entry in `notifications`. The
// scheduler dispatches these after the user stages complete,
// using the job name's encoded index to resolve back to the
// pipeline's Notification spec (image/settings/secrets/on).
func synthesizeNotificationStage(ctx context.Context, q *db.Queries, runID pgtype.UUID, userStageCount int, notifications []domain.Notification, result *RunCreated) error {
	if len(notifications) == 0 {
		return nil
	}
	stageRow, err := q.InsertStageRun(ctx, db.InsertStageRunParams{
		RunID:   runID,
		Name:    domain.NotificationStageName,
		Ordinal: int32(userStageCount),
	})
	if err != nil {
		return fmt.Errorf("store: insert notifications stage: %w", err)
	}
	stageID := fromPgUUID(stageRow.ID)
	result.StageRuns = append(result.StageRuns, StageRunRef{
		ID: stageID, Name: domain.NotificationStageName, Ordinal: userStageCount,
	})

	for i, n := range notifications {
		image, err := domain.ResolvePluginRef(n.Uses)
		if err != nil {
			return fmt.Errorf("store: notifications[%d]: %w", i, err)
		}
		name := domain.NotificationJobName(i)
		row, err := q.InsertJobRun(ctx, db.InsertJobRunParams{
			RunID:      runID,
			StageRunID: stageRow.ID,
			Name:       name,
			MatrixKey:  nullableString(""),
			Image:      nullableString(image),
			Needs:      []string{},
		})
		if err != nil {
			return fmt.Errorf("store: insert notification %d: %w", i, err)
		}
		result.JobRuns = append(result.JobRuns, JobRunRef{
			ID:         fromPgUUID(row.ID),
			StageRunID: stageID,
			Name:       name,
		})
	}
	return nil
}

// expandMatrix returns the cartesian product of a matrix spec. An empty matrix
// collapses to a single zero-value combo, meaning "one job, no matrix_key".
// Iteration order across keys is sorted so job_run.matrix_key is deterministic.
func expandMatrix(m map[string][]string) []map[string]string {
	if len(m) == 0 {
		return []map[string]string{nil}
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	combos := []map[string]string{{}}
	for _, k := range keys {
		values := m[k]
		if len(values) == 0 {
			continue
		}
		next := make([]map[string]string, 0, len(combos)*len(values))
		for _, prev := range combos {
			for _, v := range values {
				clone := make(map[string]string, len(prev)+1)
				for pk, pv := range prev {
					clone[pk] = pv
				}
				clone[k] = v
				next = append(next, clone)
			}
		}
		combos = next
	}
	return combos
}

func matrixKey(combo map[string]string) string {
	if len(combo) == 0 {
		return ""
	}
	keys := make([]string, 0, len(combo))
	for k := range combo {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+combo[k])
	}
	return strings.Join(parts, ",")
}

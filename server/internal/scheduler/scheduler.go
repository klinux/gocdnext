package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	gocdnextv1 "github.com/gocdnext/gocdnext/proto/gen/go/gocdnext/v1"
	"github.com/gocdnext/gocdnext/server/internal/artifacts"
	"github.com/gocdnext/gocdnext/server/internal/crypto"
	"github.com/gocdnext/gocdnext/server/internal/deploysvc"
	"github.com/gocdnext/gocdnext/server/internal/grpcsrv"
	"github.com/gocdnext/gocdnext/server/internal/metrics"
	"github.com/gocdnext/gocdnext/server/internal/secrets"
	"github.com/gocdnext/gocdnext/server/internal/store"
	"github.com/gocdnext/gocdnext/server/pkg/domain"
)

// DefaultTickInterval is how often the scheduler rescans queued runs as a
// backstop for missed LISTEN notifications (after a driver reconnect, say).
const DefaultTickInterval = 15 * time.Second

// Scheduler turns queued runs into JobAssignments delivered to agents.
// GitTokenSource resolves a short-lived clone token for a git URL.
// Returns ("", nil) when no token is available (no App installed on
// the repo, no PAT registered, public repo) so the caller falls
// through to an unauthenticated clone — same behaviour as before
// the App was wired. vcs.Registry implements this against the
// active GitHub AppClient; tests can pass a static stub.
type GitTokenSource interface {
	TokenForGitURL(ctx context.Context, repoURL string) (token string, err error)
}

type Scheduler struct {
	store    *store.Store
	sessions *grpcsrv.SessionStore
	log      *slog.Logger
	dsn      string
	tick     time.Duration
	resolver secrets.Resolver

	// cipher unseals runner profile secrets at dispatch time. Nil-ok:
	// dispatching a job whose profile carries secrets without a cipher
	// fails the dispatch (rather than silently losing the values).
	cipher *crypto.Cipher

	// Artifact download resolution. Nil artifactStore means "no artefact
	// downloads" — jobs that declare needs_artifacts will fail dispatch
	// with a clear error, matching secrets behaviour.
	artifactStore     artifacts.Store
	artifactGetURLTTL time.Duration

	// gitTokens, when set, mints per-repo clone tokens that get
	// embedded in the MaterialCheckout URL + echoed into LogMasks
	// so private-repo clones succeed without the operator wiring a
	// per-project secret. nil = current PAT-only behaviour.
	gitTokens GitTokenSource

	// idTokens, when set, mints per-job OIDC JWTs for jobs that
	// declare id_tokens: in YAML. nil = feature off; such jobs then
	// fail dispatch loud (configuration error, same contract as
	// secrets/artifacts above).
	idTokens IDTokenMinter

	// Embedded build-cache auto-wiring (set via WithBuildCache). When signKey
	// and publicBase are set, a job whose project has the build cache enabled
	// gets GOCDNEXT_BUILD_CACHE_URL + a minted, masked per-run token injected
	// into its env. Empty signKey/publicBase leaves auto-wiring off.
	buildCachePublicBase string
	buildCacheSignKey    []byte
	buildCacheTokenTTL   time.Duration

	// checks closes a superseded run's GitHub check (the JobResult path that
	// normally reports run completion is skipped on supersede). nil = GitHub
	// checks disabled; the effects listener guards on it. Interface (not the
	// concrete *checks.Reporter) so tests can spy.
	checks checksReporter

	// native, when set, takes over a `deploy:` job with a registered deploy_target
	// (ADR-0001, Model A) instead of dispatching the plugin. nil = plugin-only.
	native nativeDeployer
}

// checksReporter is the slice of the GitHub checks reporter the supersede effects
// need. *checks.Reporter satisfies it. Kept minimal + local so the scheduler
// doesn't hard-depend on the checks package's full surface and tests can fake it.
type checksReporter interface {
	ReportRunCompleted(ctx context.Context, runID uuid.UUID, status string)
}

// nativeDeployer decides + performs the native deploy takeover (ADR-0001): a
// `deploy:` job whose env has a registered deploy_target becomes server-managed
// (sync + watch) instead of dispatching the plugin to an agent. *deploysvc.NativeDeployer
// satisfies it. nil = feature off (every deploy uses the plugin path). Local interface
// so tests can fake the decision without a live provider.
type nativeDeployer interface {
	// HasTarget answers "would this be a native deploy?" — asked before any
	// native-only validation so a tracking-layer deploy is never judged by
	// native rules (see tryNativeDeploy).
	HasTarget(ctx context.Context, projectID uuid.UUID, environment string) (bool, error)
	TakeOver(ctx context.Context, in deploysvc.NativeDeployInput) (deploysvc.NativeDeployResult, error)
	// ReconcileDeclarativeTarget makes the registered target match a pipeline's
	// `deploy.target`. Returns a DECISION rather than a bare error because the
	// scheduler must tell a benign CAS race (retry, stay queued) from a config fault
	// (fail the job loud) — collapsing them produces either a wrongly-failed job or an
	// infinite retry.
	ReconcileDeclarativeTarget(ctx context.Context, in deploysvc.DeclarativeReconcileInput) (deploysvc.DeclarativeResult, error)
}

func (s *Scheduler) DispatchRun(ctx context.Context, runID uuid.UUID) {
	s.dispatchRun(ctx, runID)
}

func (s *Scheduler) dispatchRun(ctx context.Context, runID uuid.UUID) {
	run, err := s.store.GetRunForDispatch(ctx, runID)
	if err != nil {
		s.log.Warn("scheduler: get run", "run_id", runID, "err", err)
		return
	}

	// Serial pipelines queue behind an already-running run of the
	// same pipeline. Dispatch resumes via the periodic drainQueued
	// tick (at most one tick of latency once the predecessor ends)
	// or via the OnSessionReady hook when an agent reconnects —
	// both paths self-heal without a dedicated "run finished"
	// notification channel. A follow-up could wire one for
	// sub-tick latency on hot serial deploys.
	//
	// When the gate fires, stamp queue_reason='serial-busy:<id>' so
	// the runs list / detail can render "waiting on #N" (issue #4
	// path #2). The stamp is best-effort: if it fails, we still
	// leave the run queued — the operator just loses the surface
	// for THIS tick. The next tick will re-stamp.
	if concurrency, _ := concurrencyFromDefinition(run.Definition); concurrency == domain.ConcurrencySerial {
		predecessor, busy, err := s.store.OtherRunningRunForPipeline(ctx, run.PipelineID, runID)
		if err != nil {
			s.log.Warn("scheduler: concurrency check", "run_id", runID, "err", err)
		} else if busy {
			reason := "serial-busy:" + predecessor.String()
			if err := s.store.SetRunQueueReason(ctx, runID, reason); err != nil {
				s.log.Warn("scheduler: set queue_reason failed",
					"run_id", runID, "predecessor", predecessor, "err", err)
			}
			s.log.Info("scheduler: serial pipeline busy, leaving queued",
				"run_id", runID, "pipeline_id", run.PipelineID,
				"predecessor", predecessor)
			return
		}
	}

	jobs, err := s.store.ListDispatchableJobs(ctx, runID)
	if err != nil {
		s.log.Warn("scheduler: list jobs", "run_id", runID, "err", err)
		return
	}
	if len(jobs) == 0 {
		// Nothing to dispatch, so nothing holds the run: drop any stale reason
		// (a 'serial-busy:X' whose X finished) exactly as the pre-freeze code
		// did at this point. Idempotent in SQL, so the common path is cheap.
		if err := s.store.ClearRunQueueReason(ctx, runID); err != nil {
			s.log.Warn("scheduler: clear queue_reason failed", "run_id", runID, "err", err)
		}
		return
	}

	if run.DerivedFromPullRequest {
		s.refuseDerivedFromPullRequest(ctx, jobs)
		return
	}

	// hold accumulates the ONE explanation this tick will stamp on the run.
	// Every gate below records into it instead of writing immediately: the
	// column is run-level while the blockers are per-job, so writing per job
	// churns the row and makes the final message depend on job ordering. See
	// holdPriority for the total order.
	var hold runHold

	// Snapshot of every job_run in this run, keyed by name. The
	// needs-satisfaction gate below consults this once per candidate
	// to decide whether all upstreams are terminally green. Loaded
	// ONCE per tick (not per candidate) so a stage with N dependent
	// jobs costs 1 query rather than N — see buildJobStatusMap.
	//
	// Stale-by-a-tick is fine: a job whose upstream completes mid-
	// tick will hit the gate on the next NOTIFY-driven tick (the
	// CompleteJob cascade fires job_completed, the scheduler's
	// drainQueued loop picks it up). Worst case is one tick of
	// latency — same shape as the existing serial-busy retry path.
	statusList, err := s.store.ListJobStatusForRun(ctx, runID)
	if err != nil {
		s.log.Warn("scheduler: list job status", "run_id", runID, "err", err)
		return
	}
	statusMap := buildJobStatusMap(statusList)

	// Environment change-freeze pre-scan (#202). Runs BEFORE the per-job loop so
	// one batched query answers for the whole active stage, and it is fed only
	// the jobs that already pass the needs gate — a deploy still waiting on an
	// upstream is not being held by a freeze, and must not donate the run's
	// queue explanation.
	//
	// It also has to come before ListPipelineMaterials, which is why that query
	// moved down here and became lazy: a run whose every ready job is frozen
	// should not pay for a materials round-trip it will not use.
	ready := make([]store.DispatchableJob, 0, len(jobs))
	for _, job := range jobs {
		if check := needsSatisfied(job.Needs, statusMap); check.Ok {
			ready = append(ready, job)
		}
	}
	freeze := s.scanFrozenDeployEnvs(ctx, run, ready)

	// Materials are needed only by the plugin/agent assignment builder, so the
	// lookup is lazy + at-most-once per tick: a run fully held by a freeze (or
	// one that only takes the native path) never issues it.
	var (
		materials    []store.Material
		materialsErr error
		materialsSet bool
	)
	materialsFor := func() ([]store.Material, error) {
		if !materialsSet {
			materials, materialsErr = s.store.ListPipelineMaterials(ctx, run.PipelineID)
			materialsSet = true
		}
		return materials, materialsErr
	}

	// Cache the user-stage outcome so we don't re-query it for
	// every synth notification job in the same tick. nil = not
	// queried yet; lookup is lazy + at-most-once per tick.
	var userOutcome *store.UserStageOutcome
	userOutcomeFor := func() (store.UserStageOutcome, error) {
		if userOutcome != nil {
			return *userOutcome, nil
		}
		o, err := s.store.GetRunUserStageOutcome(ctx, runID)
		if err != nil {
			return store.UserStageOutcome{}, err
		}
		userOutcome = &o
		return o, nil
	}

	// Decoded once per tick for every job below. An undecodable definition fails
	// them like a missing job does: the snapshot never changes, so retrying would
	// only repeat the same error on every tick.
	def, defErr := decodeRunDefinition(run)

	dispatched := 0
	for _, job := range jobs {
		jobDef, jobErr := domain.Job{}, defErr
		if jobErr == nil {
			jobDef, jobErr = jobDefinition(def, run.ProjectNotifications, job.Name)
		}
		if jobErr != nil {
			s.failJobWithError(ctx, job, fmt.Sprintf("definition: %v", jobErr))
			continue
		}

		// Synth notification jobs: evaluate the `on:` trigger
		// against the user-stage outcome. Non-matching entries
		// get skipped in-place (not canceled — skipped means "not
		// attempted by design") so the notifications stage can
		// close once the last dispatch or skip lands. ok is already
		// guaranteed by the jobDefinition lookup above.
		if idx, isNotif := domain.NotificationIndexFromName(job.Name); isNotif {
			notif, _ := effectiveNotificationAtIndex(def.Notifications, run.ProjectNotifications, idx)
			o, err := userOutcomeFor()
			if err != nil {
				s.log.Warn("scheduler: user outcome lookup", "run_id", runID, "err", err)
				continue
			}
			if !notificationDue(notif.On, o, job.Attempt) {
				s.log.Info("scheduler: notification not due, skipping",
					"run_id", runID, "job_id", job.ID, "on", notif.On, "finished_ago", o.FinishedAgo)
				if _, _, err := s.store.SkipJob(ctx, job.ID); err != nil {
					s.log.Warn("scheduler: skip notification", "job_id", job.ID, "err", err)
				}
				continue
			}
		}

		// needs-satisfaction gate: a job that declares `needs:` cannot
		// dispatch until every named upstream has reached terminal-
		// succeeded. Before this gate existed, jobs in the same stage
		// declaring inter-job needs would dispatch concurrently — the
		// downstream's `resolveArtifactDeps` would then fail because
		// the upstream hadn't produced artefacts yet, and the
		// downstream would be marked `failed` permanently (issue
		// (`build` needing `types-generate` in the same stage).
		//
		// Gate runs BEFORE the agent / secrets / artifact lookups so
		// a blocked job doesn't consume a session slot or DB round-
		// trip just to be re-queued. Synth notification jobs have
		// empty `needs` (not parseable from YAML for them), so
		// `needsSatisfied(nil, _)` returns Ok=true trivially.
		//
		// Branches on the verdict:
		//   - UpstreamTerminal=true: fail the downstream with the
		//     reason (failJobNeedsUnmet); status='failed' so the
		//     cascade counts it toward run failure — silent-green
		//     is closed even if a snapshot drift bypassed parser
		//     validation.
		//   - UpstreamTerminal=false: leave queued; the always-
		//     notify in connect.go fires on every job completion
		//     so the next tick re-evaluates with fresh status map.
		if check := needsSatisfied(job.Needs, statusMap); !check.Ok {
			if check.UpstreamTerminal {
				// #207: a dependent blocked by a CANCELED/skipped upstream is SKIPPED
				// (a cancel's fallout must not count as a failure); a failed/absent
				// upstream still FAILS it (fail-loud).
				if check.Skip {
					s.skipJobNeedsUnmet(ctx, job, check.Detail)
				} else {
					s.failJobNeedsUnmet(ctx, job, check.Detail)
				}
			} else {
				s.log.Info("scheduler: needs not yet satisfied, leaving queued",
					"run_id", runID, "job_id", job.ID, "job_name", job.Name,
					"waiting_on", check.Detail,
					"blockers", summarizeNeeds(job.Needs, statusMap))
			}
			continue
		}

		// Environment change-freeze early gate (#202). Positioned HERE — after the
		// needs gate, before the native takeover block — on purpose: it is the last
		// point before this iteration starts doing work that has side effects
		// (tryNativeDeploy's HasTarget / declarative reconcile / target upsert) or
		// costs a round-trip nobody will use (agent selection, secrets, artifacts,
		// OIDC tokens, kubeconfig).
		//
		// This is an OPTIMISATION, not the guarantee: the memo is a snapshot from
		// the top of the tick, so a freeze that lands after it still gets caught by
		// the authoritative re-check inside the admitting transaction. Skipping the
		// job leaves it queued with its `frozen-deploy:<env>` stamp, which persists
		// untouched (IS DISTINCT FROM) until the environment thaws.
		//
		// Note this holds ONE JOB, not the whole run: a stage with a frozen
		// `production` job and a non-frozen `staging` job still dispatches staging.
		// The held job may be a deploy OR a bare `environment:` job (a migration).
		// The run-level queue_reason names the dominant blocker; it does not mean
		// everything stopped.
		if freeze.any() {
			if env := freeze.envFor(job.Name); env != "" && freeze.holds(env) {
				hold.record(holdFrozen, store.FreezeQueueReasonPrefix+freeze.winner)
				s.log.Debug("scheduler: job held by environment freeze",
					"run_id", runID, "job_id", job.ID, "job_name", job.Name, "environment", env)
				continue
			}
		}

		// Native deploy takeover (ADR-0001, Model A): a `deploy:` job with a registered
		// target is server-managed (server drives the sync + watch) and uses NO agent —
		// so it MUST be attempted BEFORE FindIdleWithTags, or it would sit queued forever
		// waiting for an idle agent it doesn't need. Falls through to the plugin/agent
		// path only when no target is registered (or the deployer isn't wired).
		if s.native != nil && !job.DeployRollback {
			if jobDef.Deploy != nil {
				if s.tryNativeDeploy(ctx, run, job, jobDef, &hold) {
					continue
				}
				// fallthrough: no registered target → plugin/agent path below.
			}
		}

		agentID, ok := s.sessions.FindIdleWithTags(jobDef.Tags)
		if !ok {
			s.log.Info("scheduler: no matching idle agent, leaving queued",
				"run_id", runID, "job_id", job.ID, "job_name", job.Name,
				"required_tags", jobDef.Tags)
			// Other jobs might have different tag requirements — keep trying.
			continue
		}

		secretValues, secretErr := s.resolveJobSecrets(ctx, run, jobDef)
		if secretErr != nil {
			s.failJobWithError(ctx, job, fmt.Sprintf("secrets: %v", secretErr))
			continue
		}

		downloads, depErr := s.resolveArtifactDeps(ctx, run, jobDef)
		if depErr != nil {
			s.failJobWithError(ctx, job, fmt.Sprintf("artifact deps: %v", depErr))
			continue
		}

		profile, profErr := s.resolveProfile(ctx, run, jobDef)
		if profErr != nil {
			s.failJobWithError(ctx, job, fmt.Sprintf("runner profile: %v", profErr))
			continue
		}

		materials, mErr := materialsFor()
		if mErr != nil {
			// break, NOT return: applyRunHold below is the tick's single
			// queue_reason write, so returning from inside the loop would drop
			// an explanation an earlier job already recorded (the operator would
			// see a blank reason until the next tick happened to succeed).
			s.log.Warn("scheduler: list materials", "pipeline_id", run.PipelineID, "err", mErr)
			break
		}

		// Resolve a clone token for each git material URL before
		// building the assignment. Best-effort: a missing source
		// or a public repo returns "" and the clone runs unauth
		// just like before.
		cloneTokens := s.resolveCloneTokens(ctx, materials)

		// Build the NeedsOutputs table for this candidate (issue
		// #10). Scoped to job.Needs — typical 1-3 names — so the
		// query is cheap even on runs with 50+ jobs. Runs AFTER
		// the gate so `needsSatisfied` guarantees all upstream
		// rows are terminal-success: outputs were written in the
		// same UPDATE that flipped status, so the read here sees
		// a consistent snapshot. Empty needs → skip the query
		// entirely (most jobs).
		//
		// Matrix-expanded upstreams (issue #21) flow into
		// matrixNeedsOutputs; bare-ref upstreams flow into
		// needsOutputs. BuildAssignment routes the substitution
		// to the right table based on whether the ref body has
		// a `matrix[...]` segment.
		needsOutputs, matrixNeedsOutputs, nErr := s.buildNeedsOutputs(ctx, runID, job)
		if nErr != nil {
			s.failJobWithError(ctx, job, fmt.Sprintf("needs outputs: %v", nErr))
			continue
		}

		// OIDC id_tokens (keyless cloud auth). Minted fresh per
		// dispatch — a rerun gets a new jti/exp. Failure here is a
		// CONFIGURATION error (issuer off, key unavailable): the next
		// tick reproduces it identically, so terminalise loud instead
		// of leaving the job queued forever. NEVER dispatch a job
		// without a token it declared.
		idTokens, idErr := s.mintIDTokens(ctx, run, job)
		if idErr != nil {
			s.failJobWithError(ctx, job, fmt.Sprintf("id_tokens: %v", idErr))
			continue
		}

		// Managed cluster: resolve the kubeconfig to inject as
		// PLUGIN_KUBECONFIG. A declared-but-unresolvable cluster
		// (deleted / project not authorized) fails the dispatch rather
		// than shipping a deploy at the wrong (or no) cluster.
		clusterKubeconfig, clusterMasks, clErr := s.resolveClusterKubeconfig(ctx, run, job)
		if clErr != nil {
			// Collapse the cluster missing-vs-unauthorized oracle in the run-facing
			// error (a maintainer could otherwise enumerate cluster names across
			// projects); the specific reason goes to the operator log, not the run.
			msg, collapsed := clusterDispatchError(clErr)
			if collapsed {
				s.log.Warn("scheduler: cluster resolution failed (detail withheld from run)",
					"run_id", run.ID, "job_id", job.ID, "job_name", job.Name,
					"project_id", run.ProjectID, "err", clErr)
			}
			s.failJobWithError(ctx, job, msg)
			continue
		}

		assign, deployTarget, err := BuildAssignment(run, job, materials, secretValues, downloads, profile, cloneTokens, needsOutputs, matrixNeedsOutputs, idTokens, clusterKubeconfig, clusterMasks)
		if err == nil {
			s.injectBuildCache(ctx, run, assign)
		}
		if err != nil {
			// Unresolved needs refs (issue #10) are CONFIGURATION
			// errors — the next tick will see the exact same
			// state and produce the exact same error. Without
			// this branch the job sits queued forever and the
			// operator chases a "why isn't this dispatching"
			// mystery. Terminalise with the original error message
			// so the run-log surfaces which ref + which alias.
			if errors.Is(err, ErrNeedsRefUnresolved) {
				s.failJobWithError(ctx, job, fmt.Sprintf("needs outputs: %v", err))
				continue
			}
			// Deploy version that can't be resolved (empty default, or
			// any unresolvable ref — CI var absent this run, needs shape
			// that slipped the parser) is a per-run config error too —
			// terminalise instead of retrying forever (#39).
			if errors.Is(err, ErrDeployVersionEmpty) || errors.Is(err, ErrDeployVersionUnresolved) {
				s.failJobWithError(ctx, job, err.Error())
				continue
			}
			s.log.Warn("scheduler: build assignment", "job_id", job.ID, "err", err)
			continue
		}

		// releaseDeployGuard drops the lane-env advisory lock; called explicitly on
		// EVERY exit of this iteration (lost-CAS, revision error, dispatch error,
		// success). It is idempotent (nils the guard). It is deliberately NOT a
		// per-iteration `defer` — that would defer to FUNCTION return and hold the
		// lock across later iterations. A panic between acquire and release isn't
		// handled here because there is no recover() anywhere in the scheduler path
		// (verified), so a panic crashes the process and the OS closes the pooled
		// conn — releasing the session-level lock. If a recover is ever added
		// upstack, wrap the guard-holding span in a closure with its own defer.
		var deployGuard *store.DeploymentRevisionGuard
		releaseDeployGuard := func() {
			if deployGuard == nil {
				return
			}
			if err := deployGuard.Release(ctx); err != nil {
				s.log.Warn("scheduler: release deployment guard",
					"run_id", runID, "job_id", job.ID, "err", err)
			}
			deployGuard = nil
		}
		// Supersede guard for the plugin/agent deploy path (#97). Native deploys were
		// already guarded + handled in tryNativeDeploy above; a deploy job reaching here
		// is a plugin fallback (or native is off), and still needs the same protection.
		if deployTarget != nil && !job.DeployRollback {
			guard, outcome := s.beginDeployGuard(ctx, run, job, deployTarget.Environment, &hold)
			if outcome != guardProceed {
				continue // blocked / busy / fail-closed — queue_reason set or logged
			}
			deployGuard = guard
		}

		// ADMISSION. For a deploy job this is the freeze guarantee's boundary: a
		// dedicated method takes ProjectEnvFreezeLockKey, re-reads
		// environment_freezes under it and performs the CAS in ONE transaction,
		// so a freeze that committed after the pre-scan cannot be raced. Every
		// other job keeps using the plain AssignJob — the common hot path must
		// not pay for a lock it can never need.
		var (
			assigned store.AssignedJob
			claimed  bool
		)
		switch {
		case deployTarget != nil:
			var admission store.DeployAdmission
			assigned, admission, err = s.store.AssignDeployJobIfEnvNotFrozen(
				ctx, job.ID, agentID, run.ProjectID, deployTarget.Environment)
			// An EXPECTED skip, never a job failure: the freeze legitimately
			// landed between the pre-scan and here. Stamp the reason and retry
			// on the next tick.
			if err == nil && admission == store.DeployAdmissionFrozen {
				releaseDeployGuard()
				// The pre-scan missed this one (the freeze landed between the
				// scan and the admitting tx), so the memo has no winner to
				// defer to — this env owns the reason.
				hold.record(holdFrozen, store.FreezeQueueReasonPrefix+deployTarget.Environment)
				s.log.Debug("scheduler: deploy refused at admission by environment freeze",
					"run_id", runID, "job_id", job.ID, "environment", deployTarget.Environment)
				continue
			}
			claimed = admission == store.DeployAdmitted
		case freeze.envFor(job.Name) != "":
			// #206: a NON-deploy job that declares environment: (a migration). It
			// takes the same freeze-checked admission as a deploy, but WITHOUT the
			// deploy guard above (no lane lock, no deployment revision) — no guard
			// was acquired for it, so there is nothing to release on the skip.
			env := freeze.envFor(job.Name)
			var admission store.DeployAdmission
			assigned, admission, err = s.store.AssignJobIfEnvNotFrozen(
				ctx, job.ID, agentID, run.ProjectID, env)
			if err == nil && admission == store.DeployAdmissionFrozen {
				hold.record(holdFrozen, store.FreezeQueueReasonPrefix+env)
				s.log.Debug("scheduler: job refused at admission by environment freeze",
					"run_id", runID, "job_id", job.ID, "environment", env)
				continue
			}
			claimed = admission == store.DeployAdmitted
		default:
			assigned, claimed, err = s.store.AssignJob(ctx, job.ID, agentID)
		}
		if err != nil {
			releaseDeployGuard()
			s.log.Warn("scheduler: assign", "job_id", job.ID, "err", err)
			continue
		}
		if !claimed {
			// Lost optimistic race with another scheduler tick / replica.
			releaseDeployGuard()
			continue
		}

		// Deployment tracking (#39): record the in_progress revision
		// HERE — after AssignJob stamped (running, attempt) but BEFORE
		// DispatchAssignment hands the job to the agent. This window is
		// the only safe spot: the agent doesn't have the job yet, so no
		// JobResult can race in and call FinalizeDeploymentRevision
		// against a revision that doesn't exist (a fast job would
		// otherwise finalise 0 rows, then this create would leave an
		// orphan in_progress that never reads as "current"). This is now
		// fail-closed: if the revision can't be recorded, rollback AssignJob
		// and retry later rather than dispatching an untrackable deploy. If
		// the dispatch below fails, we delete this revision in the rollback.
		var deployRevID uuid.UUID
		if deployTarget != nil {
			deployRevID, err = s.createDeployRevision(ctx, run, job, assigned.Attempt, deployTarget)
			if err != nil {
				releaseDeployGuard()
				s.rollbackUndispatchedAssignment(ctx, runID, job, agentID, assigned, uuid.Nil,
					"deploy revision create failed", err)
				continue
			}
		}

		msg := &gocdnextv1.ServerMessage{Kind: &gocdnextv1.ServerMessage_Assign{Assign: assign}}
		// Atomic record-and-dispatch: the snapshot stamp and the
		// channel enqueue MUST land on the SAME session. A two-call
		// version (record then dispatch) had a TOCTOU window where
		// a successor Register could swap the session in between —
		// the record landed on the obsolete session, the dispatch
		// went to the new one, and the new one had no assignment
		// for the job → eventual JobResult got dropped as "no
		// assignment". DispatchAssignment holds the SessionStore
		// mutex for both operations on whichever session is
		// current at lock-acquire time.
		if err := s.sessions.DispatchAssignment(agentID, msg, assigned.ID, assigned.Attempt); err != nil {
			releaseDeployGuard()
			s.rollbackUndispatchedAssignment(ctx, runID, job, agentID, assigned, deployRevID,
				"dispatch failed", err)
			continue
		}
		releaseDeployGuard()

		// Metrics fire AFTER successful dispatch so a dispatch
		// failure (rolled back above) doesn't leak counters that
		// nobody decrements. Labels carry pipeline + project IDs
		// (UUIDs) — names would require an extra lookup per
		// dispatch and most dashboards either filter to one
		// pipeline at a time OR sum() over them, where the ID
		// label disappears.
		metrics.JobsScheduled.WithLabelValues(run.PipelineID.String(), run.ProjectID.String()).Inc()
		metrics.JobsRunning.Inc()

		if err := s.store.MarkStageRunning(ctx, job.StageRunID); err != nil {
			s.log.Warn("scheduler: mark stage running", "err", err)
		}
		dispatched++
		s.log.Info("scheduler: dispatched",
			"run_id", runID, "job_id", assigned.ID, "job_name", assigned.Name,
			"agent_id", agentID)
		// (Deploy revision was created above, before DispatchAssignment.)
	}

	// ONE queue_reason write per tick, after every gate has had its say.
	s.applyRunHold(ctx, run, hold)

	if dispatched > 0 {
		if err := s.store.MarkRunRunning(ctx, runID); err != nil {
			s.log.Warn("scheduler: mark run running", "err", err)
		}
	}
}

// IsNoIdleAgent is a small helper callers can use to distinguish a benign
// "try later" from real errors.
func IsNoIdleAgent(err error) bool {
	return errors.Is(err, grpcsrv.ErrNoSession)
}

func (s *Scheduler) rollbackUndispatchedAssignment(ctx context.Context, runID uuid.UUID, job store.DispatchableJob, agentID uuid.UUID, assigned store.AssignedJob, deployRevID uuid.UUID, reason string, cause error) {
	// Frame never reached an agent. Roll the row back via snapshot CAS so it goes
	// back to (queued, NULL) and the scheduler retries on the next tick. Metrics:
	// NOTHING was incremented yet (JobsScheduled/JobsRunning fire only on
	// successful dispatch), so there's nothing to undo here.
	//
	// If a deploy revision was created, delete it too: no deploy happened, and
	// leaving it would ghost the timeline and collide with the next dispatch's
	// create on the (job_run, attempt) unique index when the retry reuses the same
	// attempt.
	if deployRevID != uuid.Nil {
		if derr := s.store.DeleteDeploymentRevision(ctx, deployRevID); derr != nil {
			s.log.Warn("scheduler: delete deploy revision after undispatched assignment",
				"job_id", job.ID, "revision_id", deployRevID, "reason", reason, "err", derr)
		}
	}
	runIDForNotify, outcome, ok, undoErr := s.store.UnassignJob(ctx, job.ID, agentID, assigned.Attempt)
	switch {
	case undoErr != nil:
		s.log.Warn("scheduler: undispatched assignment rollback errored",
			"run_id", runID, "job_id", job.ID, "agent_id", agentID,
			"reason", reason, "cause", cause, "unassign_err", undoErr)
	case !ok:
		// Snapshot didn't match — a concurrent path already claimed this row in a
		// different state. Leave it.
		s.log.Warn("scheduler: undispatched assignment snapshot stale — leaving row alone",
			"run_id", runID, "job_id", job.ID, "agent_id", agentID,
			"reason", reason, "err", cause)
	case outcome == "canceled":
		// A cancel landed in the AssignJob→Dispatch window (#207): the job was
		// terminalised 'canceled' and its stage/run cascade ran in the same tx. No
		// NotifyRunQueued — the job is terminal, there's nothing to re-dispatch.
		s.log.Info("scheduler: undispatched assignment canceled (cancel raced dispatch)",
			"run_id", runID, "job_id", job.ID, "agent_id", agentID, "reason", reason)
	default: // queued
		if nerr := s.store.NotifyRunQueued(ctx, runIDForNotify); nerr != nil {
			s.log.Warn("scheduler: undispatched assignment notify failed",
				"run_id", runIDForNotify, "reason", reason, "err", nerr)
		}
		s.log.Warn("scheduler: undispatched assignment rolled back to queued",
			"run_id", runID, "job_id", job.ID, "agent_id", agentID,
			"reason", reason, "err", cause)
	}
}

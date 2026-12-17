package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/gocdnext/gocdnext/server/internal/audit"
	"github.com/gocdnext/gocdnext/server/internal/deploysvc"
	"github.com/gocdnext/gocdnext/server/internal/metrics"
	"github.com/gocdnext/gocdnext/server/internal/store"
	"github.com/gocdnext/gocdnext/server/pkg/domain"
)

// deployGuardOutcome is what beginDeployGuard tells its caller to do.
type deployGuardOutcome int

const (
	guardProceed deployGuardOutcome = iota // no guard needed (supersede off) or acquired
	guardSkip                              // blocked/busy: queue_reason set, skip this tick
	guardError                             // fail-closed: dispatch nothing, retry
)

// beginDeployGuard runs the #97 supersede backstop for a deploy job's env: for
// supersede != off it takes the lane-env advisory lock and checks the newer-gate-pass
// marker. On guardProceed it returns the held guard (nil when supersede is off) — the
// caller must Release it. On guardSkip / guardError the guard is already released (or
// was never taken) and the caller skips the job. Shared by the native takeover and the
// plugin/agent dispatch path so both enforce supersede identically.
// hold accumulates the run-level queue_reason instead of each gate writing it:
// see holdPriority. A supersede state loses to a change-freeze, so recording is
// the only way both gates can have an opinion without fighting over the column.
func (s *Scheduler) beginDeployGuard(ctx context.Context, run store.RunForDispatch, job store.DispatchableJob, env string, hold *runHold) (*store.DeploymentRevisionGuard, deployGuardOutcome) {
	laneMode, err := supersedeModeFromDefinition(run.Definition)
	if err != nil {
		s.log.Warn("scheduler: read supersede mode for deployment guard",
			"run_id", run.ID, "job_id", job.ID, "err", err)
		return nil, guardError
	}
	if laneMode != domain.SupersedeBranch && laneMode != domain.SupersedePipeline {
		return nil, guardProceed // supersede off: no guard
	}
	guard, status, err := s.store.BeginDeploymentRevisionGuard(ctx, store.BeginDeploymentRevisionGuardInput{
		PipelineID:  run.PipelineID,
		Counter:     run.Counter,
		Ref:         run.Ref,
		LaneMode:    laneMode,
		Environment: env,
	})
	if err != nil {
		metrics.SupersedeBackstopErrors.Inc()
		s.log.Warn("scheduler: deployment guard",
			"run_id", run.ID, "job_id", job.ID, "environment", env, "err", err)
		return nil, guardError
	}
	switch status {
	case store.DeploymentRevisionGuardLockBusy:
		metrics.SupersedeLockBusy.Inc()
		hold.record(holdSupersedeLockBusy, "supersede-lock-busy:"+env)
		// Debug, not Info: fires every tick a lane-env stays contended.
		s.log.Debug("scheduler: deployment guard lock busy",
			"run_id", run.ID, "job_id", job.ID, "environment", env)
		return nil, guardSkip
	case store.DeploymentRevisionGuardBlocked:
		hold.record(holdSupersedeBlocked, "supersede-blocked:"+env)
		// Debug, not Info: like the lock-busy case this repeats every tick while
		// the newer run holds the lane; applyRunHold logs the TRANSITION once.
		s.log.Debug("scheduler: deployment blocked by newer gate-pass",
			"run_id", run.ID, "job_id", job.ID, "environment", env)
		return nil, guardSkip
	}
	return guard, guardProceed
}

// tryNativeDeploy attempts the native deploy takeover (ADR-0001, Model A) for a deploy
// job, BEFORE any agent is required. Returns true when the dispatch loop should
// `continue` (took over / lost the CAS / blocked-or-busy / fail-closed / terminal
// version error); false to fall through to the plugin/agent path (no registered
// target). The supersede guard is held across the whole takeover so the #97 TOCTOU
// guarantee matches the plugin path.
func (s *Scheduler) tryNativeDeploy(ctx context.Context, run store.RunForDispatch, job store.DispatchableJob, jobDef domain.Job, hold *runHold) bool {
	env := jobDef.Deploy.Environment
	declared := jobDef.Deploy.Target

	// A declared target is native by construction: refuse before the reconcile,
	// which would otherwise rewrite the project's registered target from the PR.
	if declared != nil && run.IsPRHead() {
		s.failJobWithError(ctx, job, errPRHeadNativeDeploy.Error())
		return true
	}
	nativeOnly := declared != nil
	if nativeOnly {
		var err error
		if declared, err = s.currentDeclaredTarget(ctx, run, job.Name, env); err != nil {
			s.log.Warn("scheduler: current deploy target declaration",
				"run_id", run.ID, "job_id", job.ID, "environment", env, "err", err)
			return true // fail closed: nothing dispatched, the next tick retries
		}
	}

	guard, outcome := s.beginDeployGuard(ctx, run, job, env, hold)
	if outcome != guardProceed {
		return true // blocked / busy / fail-closed — nothing dispatched this tick
	}
	release := func() {
		if guard != nil {
			if err := guard.Release(ctx); err != nil {
				s.log.Warn("scheduler: release native deploy guard",
					"run_id", run.ID, "job_id", job.ID, "err", err)
			}
		}
	}

	if declared != nil {
		// A DECLARED target makes this job native by construction, so HasTarget's
		// question ("is this native?") is already answered — asking anyway would add a
		// third read and widen the very window the DecisionFallback rule below has to
		// compensate for.
		if !s.reconcileDeclaredTarget(ctx, run, job, env, declared) {
			release()
			return true // faulted or needs a retry — nothing dispatched this tick
		}
	} else {
		// Settle native-vs-tracking BEFORE resolving the marker. resolveNativeDeployMarker
		// enforces the git-SHA correlation rule, which is native-ONLY: a tracking-layer
		// deploy legitimately ships an image tag or semver as deploy.version, and failing
		// it here would kill a job that should simply fall through to the plugin path.
		// (TakeOver re-resolves the target under the guard — this read only decides which
		// rules apply, so a target created in between is a benign race, same as before.)
		isNative, terr := s.native.HasTarget(ctx, run.ProjectID, env)
		if terr != nil {
			release()
			// Fail closed: a real registry/DB failure must not silently downgrade a native
			// deploy to the plugin path.
			s.log.Warn("scheduler: native deploy target lookup",
				"run_id", run.ID, "job_id", job.ID, "environment", env, "err", terr)
			return true
		}
		if !isNative {
			release()
			if nativeOnly {
				s.failJobWithError(ctx, job, "deploy.target: the pipeline no longer declares a target for environment "+
					env+" and none is registered — start a new run")
				return true
			}
			return false // tracking layer — plugin/agent path, any version string is valid
		}
		if run.IsPRHead() {
			release()
			s.failJobWithError(ctx, job, errPRHeadNativeDeploy.Error())
			return true
		}
	}

	version, revision, err := s.resolveNativeDeployMarker(ctx, run, job, jobDef)
	if err != nil {
		release()
		// Terminal version errors match the plugin path's contract (#39) — fail the
		// job loud rather than retrying an unresolvable config forever. An anchor that
		// can't resolve to a full SHA (native-only) is terminal too.
		if errors.Is(err, ErrDeployVersionEmpty) || errors.Is(err, ErrDeployVersionUnresolved) ||
			errors.Is(err, ErrDeployRevisionNotCorrelatable) {
			s.failJobWithError(ctx, job, err.Error())
		} else {
			s.log.Warn("scheduler: native deploy marker",
				"run_id", run.ID, "job_id", job.ID, "err", err)
		}
		return true
	}

	takeover := deploysvc.NativeDeployInput{
		ProjectID:   run.ProjectID,
		RunID:       run.ID,
		JobRunID:    job.ID,
		Environment: env,
		Version:     version,
		Revision:    revision,
		Now:         time.Now(),
	}
	if declared != nil {
		// Carry the declaration into the takeover so it is re-asserted under the target
		// row lock — the window between the reconcile and here is exactly when an admin
		// gating a mid-deploy target would otherwise slip through.
		takeover.Declared = &deploysvc.DeclaredExpectation{
			Environment: env,
			Cluster:     declared.Cluster,
			Application: declared.Application,
			Namespace:   declaredNamespace(declared.Namespace),
			SyncMode:    declared.SyncMode,
		}
	}
	res, err := s.native.TakeOver(ctx, takeover)
	release() // guard held across TakeOver's tx + Sync; release now
	if err != nil {
		// Fail-closed: a real registry/DB failure — dispatch nothing, retry next tick.
		s.log.Warn("scheduler: native deploy takeover",
			"run_id", run.ID, "job_id", job.ID, "environment", env, "err", err)
		return true
	}
	switch res.Decision {
	case deploysvc.DecisionNative:
		s.log.Info("scheduler: native deploy dispatched",
			"run_id", run.ID, "job_id", job.ID, "environment", env,
			"application", res.Application, "sync_mode", res.SyncMode)
		return true
	case deploysvc.DecisionSkip:
		return true // lost the dispatch CAS to another tick/replica
	case deploysvc.DecisionFrozen:
		// The authoritative admission re-check caught a freeze that landed after
		// the scheduler's pre-scan. A CLEAN SKIP, never a failed deploy: nothing
		// was started, and the job retries when the environment thaws.
		hold.record(holdFrozen, store.FreezeQueueReasonPrefix+env)
		s.log.Debug("scheduler: native deploy refused at admission by environment freeze",
			"run_id", run.ID, "job_id", job.ID, "environment", env)
		return true
	case deploysvc.DecisionGated:
		// The target was gated between the reconcile and the takeover. Terminal, and
		// loud: silently running the plugin path would deploy by a mechanism the file
		// does not describe, and silently retrying would hide an admin's decision.
		s.failJobWithError(ctx, job,
			"deploy.target: environment "+env+" was gated while this deploy was starting — "+
				"remove `deploy.target` from the pipeline (the registered target governs), or ask an admin to ungate it")
		return true
	default: // DecisionFallback — no registered target
		if nativeOnly {
			// The target existed a moment ago (just reconciled, or just looked up), so
			// "no target" here means it was deleted before the takeover. Falling
			// through would run the plugin path — deploying by a mechanism the file
			// does not describe. Retry instead; the next tick re-creates it, or fails
			// the job if nothing declares it any more.
			s.log.Info("scheduler: declared deploy target vanished before takeover — retrying",
				"run_id", run.ID, "job_id", job.ID, "environment", env)
			return true
		}
		return false
	}
}

// currentDeclaredTarget returns the `deploy.target` the pipeline declares NOW for
// this job and environment, or nil when it declares none. The rest of the job runs
// from the run's snapshot; the target does not, because reconciling an old run's
// declaration would overwrite the registered target with one the pipeline has
// since left.
func (s *Scheduler) currentDeclaredTarget(ctx context.Context, run store.RunForDispatch, jobName, env string) (*domain.DeployTargetSpec, error) {
	p, err := s.store.GetPipelineByID(ctx, run.PipelineID)
	if err != nil {
		return nil, err
	}
	job, ok := findJob(p.Jobs, jobName)
	if !ok || job.Deploy == nil || job.Deploy.Environment != env {
		return nil, nil
	}
	return job.Deploy.Target, nil
}

// resolveNativeDeployMarker resolves the display version AND the git correlation
// revision for a native deploy, WITHOUT needing an agent (so the takeover can precede
// agent-finding). version mirrors the plugin path exactly (shared resolver); revision
// is the FULL commit SHA ArgoCD reports — the watch correlates + wins success on it,
// so it must be the full SHA, not the short-sha display version (see
// correlationRevision for the ladder and its full-SHA post-condition). A native deploy
// that can't be tied to a git SHA fails terminally: a version that resolves to empty →
// ErrDeployVersionEmpty, an anchor that can't resolve to a full SHA →
// ErrDeployRevisionNotCorrelatable. So this never returns an unpinned ("") revision for
// a run that reaches dispatch.
func (s *Scheduler) resolveNativeDeployMarker(ctx context.Context, run store.RunForDispatch, job store.DispatchableJob, jobDef domain.Job) (version, revision string, err error) {
	needsOutputs, matrixNeedsOutputs, nErr := s.buildNeedsOutputs(ctx, run.ID, job)
	if nErr != nil {
		return "", "", nErr
	}
	var def domain.Pipeline
	if uErr := json.Unmarshal(run.Definition, &def); uErr != nil {
		return "", "", fmt.Errorf("scheduler: decode pipeline: %w", uErr)
	}
	dims := buildMatrixDims(def, matrixNeedsOutputs)
	ciVars := buildCIVars(run, job.Name)
	// vars. namespace (#281): STRICTLY the pipeline + job `variables:` maps —
	// never profile.Env (mixes secrets) or CI. Native deploy jobs are never
	// compliance-reserved, so pipeline variables always apply here.
	varsMap := map[string]string{}
	for k, v := range def.Variables {
		varsMap[k] = v
	}
	for k, v := range jobDef.Variables {
		varsMap[k] = v
	}
	version, err = resolveDeployMarkerVersion(job.Name, jobDef, needsOutputs, matrixNeedsOutputs, dims, varsMap, ciVars)
	if err != nil {
		return "", "", err
	}
	// Version is the display/ledger string as-is. Revision is the FULL SHA ArgoCD
	// reports. deploy.revision takes the same ref substitution as version (same
	// non-secret allow-list), then the ladder resolves the anchor.
	declared := strings.TrimSpace(jobDef.Deploy.Revision)
	if declared != "" {
		declared, err = resolveDeployVersion(declared, needsOutputs, matrixNeedsOutputs, dims, varsMap, ciVars)
		if err != nil {
			return "", "", fmt.Errorf("scheduler: job %s deploy.revision: %w", job.Name, err)
		}
	}
	revision, cerr := correlationRevision(job.Name, version, declared, ciVars["CI_COMMIT_SHA"])
	if cerr != nil {
		return "", "", cerr
	}
	// The anchor is what a stalled deploy is waiting on, so make it greppable when it
	// was DERIVED rather than declared — the version alone doesn't reveal it.
	if declared == "" && !strings.EqualFold(strings.TrimSpace(version), revision) {
		s.log.Info("scheduler: native deploy correlation anchor derived",
			"run_id", run.ID, "job_id", job.ID, "job", job.Name,
			"version", version, "revision", revision)
	}
	return version, revision, nil
}

// reconcileDeclaredTarget applies a pipeline's `deploy.target` before the takeover.
// Returns true to proceed with the native dispatch; false means nothing should be
// dispatched this tick (the job was either failed loud or is waiting for a retry).
//
// The mapping is the contract: a lost CAS keeps the job queued, a config fault fails it.
func (s *Scheduler) reconcileDeclaredTarget(ctx context.Context, run store.RunForDispatch, job store.DispatchableJob, env string, declared *domain.DeployTargetSpec) bool {
	actor := "pipeline:" + run.PipelineID.String()
	res, err := s.native.ReconcileDeclarativeTarget(ctx, deploysvc.DeclarativeReconcileInput{
		ProjectID:   run.ProjectID,
		Environment: env,
		Cluster:     declared.Cluster,
		Application: declared.Application,
		Namespace:   declared.Namespace,
		SyncMode:    declared.SyncMode,
		// Also stamped on deploy_targets.created_by; the audit row below carries the
		// same label so the two agree.
		Actor: actor,
	})
	if err != nil {
		// Infrastructure (DB/transport): retry without dispatching, matching the
		// fail-closed posture everywhere else on this path.
		s.log.Warn("scheduler: reconcile declared deploy target",
			"run_id", run.ID, "job_id", job.ID, "environment", env, "err", err)
		return false
	}
	switch res.Decision {
	case deploysvc.ReconcileTerminalFault:
		// The declaration cannot be applied and a retry fails identically. Fail loud
		// rather than falling through to the plugin path — that would deploy by a
		// different mechanism than the file describes.
		s.failJobWithError(ctx, job, "deploy.target: "+res.Public)
		return false
	case deploysvc.ReconcileConflictRetry:
		s.log.Info("scheduler: declared deploy target changed under us — retrying",
			"run_id", run.ID, "job_id", job.ID, "environment", env)
		return false
	case deploysvc.ReconcileChanged:
		s.log.Info("scheduler: declared deploy target applied",
			"run_id", run.ID, "job_id", job.ID, "environment", env,
			"cluster", declared.Cluster, "application", declared.Application)
		// Audited with a SYNTHETIC actor: a dispatch has no user, so audit.Emit would
		// record a nil actor and leave "who changed this deploy target?" unanswerable
		// for the one path that changes it without a human in the loop. Emitted here
		// rather than in the use case because this layer holds the concrete store.
		audit.EmitAs(ctx, s.log, s.store, actor,
			store.AuditActionDeployTargetSet, "environment", env,
			map[string]any{
				"source":      "pipeline",
				"project_id":  run.ProjectID.String(),
				"pipeline_id": run.PipelineID.String(),
				"run_id":      run.ID.String(),
				"job":         job.Name,
				"cluster":     declared.Cluster,
				"application": declared.Application,
				"sync_mode":   declared.SyncMode,
			})
	}
	return true
}

// declaredNamespace mirrors the write boundary's default so the takeover compares the
// same value the reconcile stored. The parser deliberately leaves it empty (pkg/parser
// does not import internal/), so the default is applied here and in deploy.NormalizeNamespace.
func declaredNamespace(ns string) string {
	if s := strings.TrimSpace(ns); s != "" {
		return s
	}
	return "argocd"
}

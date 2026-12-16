package scheduler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/gocdnext/gocdnext/server/internal/store"
)

// A PR-head run's jobs are authored by whoever opened the PR, so the server must
// not lend them credentials or act for them. Unlike secrets (expose_on_pr) there
// is no per-cluster opt-in, hence an unconditional refusal.
var (
	errPRHeadCluster = errors.New(
		"not available to runs that use the pull request's own .gocdnext/ config — " +
			"run it from a branch push, or turn off \"Pull request config\" for the project")
	errPRHeadNativeDeploy = errors.New(
		"native deploy: not available to runs that use the pull request's own .gocdnext/ config — " +
			"run it from a branch push, or turn off \"Pull request config\" for the project")
)

// clusterDispatchError builds the caller-facing job error for a failed `cluster:`
// resolution at dispatch. It collapses the missing-vs-unauthorized existence
// oracle (store.IsClusterUnavailable) to one generic message; `collapsed` is true
// so the caller logs the specific error for operators. A non-oracle failure
// (transport/unexpected) keeps its detail — it isn't an existence oracle and the
// operator needs it in the run log.
func clusterDispatchError(err error) (msg string, collapsed bool) {
	if store.IsClusterUnavailable(err) {
		return "cluster: " + store.ClusterUnavailableMessage, true
	}
	return fmt.Sprintf("cluster: %v", err), false
}

// resolveClusterKubeconfig resolves a job's `cluster:` reference into a
// kubeconfig string to inject as PLUGIN_KUBECONFIG plus the log masks
// that credential demands. Returns ("", nil, nil) when the job names no
// cluster OR the cluster is in_cluster (the job pod's mounted SA is used
// — nothing to inject, nothing to mask). A declared-but-unresolvable
// cluster (deleted, or the project not in allowed_projects) returns an
// error the caller turns into failJobWithError — never a silent
// dispatch without the credential the pipeline asked for, same contract
// as secrets / id_tokens.
func (s *Scheduler) resolveClusterKubeconfig(ctx context.Context, run store.RunForDispatch, job store.DispatchableJob) (string, []string, error) {
	// Cheap gate: pipelines with no `cluster:` (the majority) skip the
	// decode. `"Cluster"` only appears in the definition JSONB when the
	// field is non-empty (omitempty). A false positive (the literal in
	// a script string) just pays the decode and finds no name.
	if !bytes.Contains(run.Definition, []byte(`"Cluster"`)) {
		return "", nil, nil
	}
	name := clusterNameForJob(run.Definition, job.Name)
	if name == "" {
		return "", nil, nil
	}
	// Before the lookup, so a refused run never decrypts the credential and
	// can't use the error to probe which cluster names exist.
	if run.IsPRHead() {
		return "", nil, errPRHeadCluster
	}
	// in_cluster yields ("", true, nil, nil) — authorization still
	// enforced, nothing injected, nothing to mask.
	kubeconfig, _, masks, err := s.store.ResolveClusterForDispatch(ctx, run.ProjectID, name)
	if err != nil {
		return "", nil, err
	}
	return kubeconfig, masks, nil
}

// clusterNameForJob extracts ONLY the Cluster of one job from the
// persisted definition — a skinny, tolerant decode (mirrors
// idTokenSpecsForJob). Synth notification jobs aren't in def.Jobs and
// so carry no cluster by construction.
func clusterNameForJob(definition []byte, jobName string) string {
	var def struct {
		Jobs []struct {
			Name    string
			Cluster string
		}
	}
	if json.Unmarshal(definition, &def) != nil {
		return ""
	}
	for _, j := range def.Jobs {
		if j.Name == jobName {
			return j.Cluster
		}
	}
	return ""
}

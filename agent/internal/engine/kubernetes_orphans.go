package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// agentLabel names the agent that created a job pod, so that the next process
// with that name can tell its predecessor's leftovers from another agent's work.
const agentLabel = "gocdnext.io/agent"

func (k *Kubernetes) jobPodLabels(labels map[string]string) map[string]string {
	if v, ok := sanitizeLabelValue(k.cfg.AgentName); ok {
		labels[agentLabel] = v
	}
	return k.withInstance(labels)
}

// DeleteOrphanedJobPods removes job pods left by a previous process of this
// agent that died without cleaning up (OOM, lost node). Call it only before
// registering: until then this process owns no pods, and the server requeues the
// predecessor's jobs on register. Service pods are run-scoped and not touched.
//
// It returns how many pods it deleted, even when some deletions failed.
func (k *Kubernetes) DeleteOrphanedJobPods(ctx context.Context) (int, error) {
	agent, ok := sanitizeLabelValue(k.cfg.AgentName)
	if !ok {
		return 0, fmt.Errorf("kubernetes engine: agent name %q is not a valid label value", k.cfg.AgentName)
	}
	instance := "!app.kubernetes.io/instance"
	if k.cfg.Instance != "" {
		instance = "app.kubernetes.io/instance=" + k.cfg.Instance
	}
	pods, err := k.client.CoreV1().Pods(k.cfg.Namespace).List(ctx, metav1.ListOptions{
		LabelSelector: strings.Join([]string{
			"app.kubernetes.io/managed-by=gocdnext-agent",
			"app.kubernetes.io/component in (task,isolated-job)",
			agentLabel + "=" + agent,
			instance,
		}, ","),
	})
	if err != nil {
		return 0, fmt.Errorf("kubernetes engine: list orphaned job pods: %w", err)
	}
	var (
		deleted int
		errs    []error
	)
	for i := range pods.Items {
		pod := &pods.Items[i]
		if k.retained(pod) {
			continue
		}
		err := k.client.CoreV1().Pods(k.cfg.Namespace).Delete(ctx, pod.Name, metav1.DeleteOptions{})
		if err != nil && !kerrors.IsNotFound(err) {
			errs = append(errs, fmt.Errorf("delete orphaned pod %s: %w", pod.Name, err))
			continue
		}
		deleted++
	}
	return deleted, errors.Join(errs...)
}

// retained reports whether pod finished in a way the operator asked to keep
// (CleanupOnSuccess/CleanupOnFailure). Such a pod can't be told from an orphan.
func (k *Kubernetes) retained(pod *corev1.Pod) bool {
	for _, cs := range pod.Status.ContainerStatuses {
		if cs.Name != "task" || cs.State.Terminated == nil {
			continue
		}
		if cs.State.Terminated.ExitCode == 0 {
			return !k.cfg.CleanupOnSuccess
		}
		return !k.cfg.CleanupOnFailure
	}
	return false
}

package engine

import (
	"context"
	"errors"
	"sort"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func orphanEngine(agent, instance string, onSuccess, onFailure bool, pods ...runtime.Object) (*Kubernetes, *fake.Clientset) {
	cs := fake.NewSimpleClientset(pods...)
	return NewKubernetesWithClient(cs, KubernetesConfig{
		Namespace: "ci", AgentName: agent, Instance: instance,
		CleanupOnSuccess: onSuccess, CleanupOnFailure: onFailure,
	}), cs
}

// jobPod is built by the real spec builder, so a label rename breaks the sweep
// tests. exit < 0 means the task is still running.
func jobPod(t *testing.T, name, agent, instance string, isolated bool, exit int32) *corev1.Pod {
	t.Helper()
	k := newIsolatedTestEngine(t)
	k.cfg.AgentName, k.cfg.Instance = agent, instance
	pod := k.BuildPodSpec(ScriptSpec{Image: "alpine", Script: "true"})
	if isolated {
		var err error
		if pod, err = k.BuildIsolatedJobPodSpec(IsolatedJobSpec{
			RunID: "r", JobID: "j", Image: "alpine", Script: "true", AssignmentSecretName: "s",
		}); err != nil {
			t.Fatal(err)
		}
	}
	pod.Name = name
	task := corev1.ContainerStatus{Name: "task"}
	if exit >= 0 {
		task.State.Terminated = &corev1.ContainerStateTerminated{ExitCode: exit}
	} else {
		task.State.Running = &corev1.ContainerStateRunning{}
	}
	pod.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "housekeeper"}, task}
	return pod
}

func remainingPods(t *testing.T, cs *fake.Clientset) string {
	t.Helper()
	list, err := cs.CoreV1().Pods("ci").List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(list.Items))
	for _, p := range list.Items {
		names = append(names, p.Name)
	}
	sort.Strings(names)
	return strings.Join(names, ",")
}

func TestDeleteOrphanedJobPods_OnlyThisAgents(t *testing.T) {
	service := jobPod(t, "service", "agent-0", "rel", false, -1)
	service.Labels["app.kubernetes.io/component"] = "service"
	unlabelled := jobPod(t, "old-version", "", "rel", true, -1)
	k, cs := orphanEngine("agent-0", "rel", true, true,
		jobPod(t, "mine-isolated", "agent-0", "rel", true, -1),
		jobPod(t, "mine-shared", "agent-0", "rel", false, 0),
		jobPod(t, "other-agent", "agent-1", "rel", true, -1),
		jobPod(t, "other-release", "agent-0", "rel-b", true, -1),
		service, unlabelled,
	)
	n, err := k.DeleteOrphanedJobPods(context.Background())
	if err != nil || n != 2 {
		t.Fatalf("deleted %d, err %v; want 2, nil", n, err)
	}
	if got, want := remainingPods(t, cs), "old-version,other-agent,other-release,service"; got != want {
		t.Errorf("remaining = %s, want %s", got, want)
	}
}

// Without an instance the selector must not reach releases that have one.
func TestDeleteOrphanedJobPods_NoInstance(t *testing.T) {
	k, cs := orphanEngine("agent-0", "", true, true,
		jobPod(t, "mine", "agent-0", "", true, -1), jobPod(t, "other-release", "agent-0", "rel", true, -1))
	if n, err := k.DeleteOrphanedJobPods(context.Background()); err != nil || n != 1 {
		t.Fatalf("deleted %d, err %v; want 1, nil", n, err)
	}
	if got := remainingPods(t, cs); got != "other-release" {
		t.Errorf("remaining = %s", got)
	}
}

// Finished pods the operator asked to keep look the same as orphans.
func TestDeleteOrphanedJobPods_KeepsRetainedPods(t *testing.T) {
	tests := []struct {
		name                 string
		onSuccess, onFailure bool
		want                 string
	}{
		{"delete both", true, true, ""},
		{"keep failed", true, false, "failed"},
		{"keep succeeded", false, true, "succeeded"},
		{"keep both", false, false, "failed,succeeded"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			k, cs := orphanEngine("agent-0", "rel", tt.onSuccess, tt.onFailure,
				jobPod(t, "running", "agent-0", "rel", true, -1),
				jobPod(t, "failed", "agent-0", "rel", true, 2),
				jobPod(t, "succeeded", "agent-0", "rel", true, 0))
			if _, err := k.DeleteOrphanedJobPods(context.Background()); err != nil {
				t.Fatal(err)
			}
			if got := remainingPods(t, cs); got != tt.want {
				t.Errorf("remaining = %q, want %q", got, tt.want)
			}
		})
	}
}

// With no usable name the selector would match every agent's pods.
func TestDeleteOrphanedJobPods_RefusesUnusableName(t *testing.T) {
	for _, name := range []string{"", "has space", strings.Repeat("a", 64)} {
		k, cs := orphanEngine(name, "rel", true, true, jobPod(t, "pod", name, "rel", true, -1))
		if n, err := k.DeleteOrphanedJobPods(context.Background()); err == nil || n != 0 {
			t.Errorf("name %q: deleted %d, err %v; want an error", name, n, err)
		}
		if got := remainingPods(t, cs); got != "pod" {
			t.Errorf("name %q: remaining = %q", name, got)
		}
	}
}

func TestDeleteOrphanedJobPods_ReportsFailuresAndContinues(t *testing.T) {
	k, cs := orphanEngine("agent-0", "rel", true, true,
		jobPod(t, "a", "agent-0", "rel", true, -1), jobPod(t, "b", "agent-0", "rel", true, -1))
	cs.PrependReactor("delete", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.(k8stesting.DeleteAction).GetName() == "a" {
			return true, nil, errors.New("denied")
		}
		return false, nil, nil
	})
	if n, err := k.DeleteOrphanedJobPods(context.Background()); n != 1 || err == nil || !strings.Contains(err.Error(), "denied") {
		t.Errorf("deleted %d, err %v; want 1 and the failure", n, err)
	}
}

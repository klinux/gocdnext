package engine

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
)

// The Helm chart's job egress NetworkPolicies
// (charts/gocdnext/templates/agent-job-networkpolicy.yaml) select pods by these
// labels. Dropping or renaming one would silently stop the policy from applying,
// so change both together.
func TestPodLabels_MatchChartNetworkPolicySelectors(t *testing.T) {
	for _, instance := range []string{"release-a", ""} {
		k := newIsolatedTestEngine(t)
		k.cfg.Instance = instance
		isolated, err := k.BuildIsolatedJobPodSpec(IsolatedJobSpec{
			RunID: "r", JobID: "j", Image: "alpine", Script: "true", AssignmentSecretName: "s",
		})
		if err != nil {
			t.Fatalf("isolated pod: %v", err)
		}
		tests := []struct {
			name     string
			pod      *corev1.Pod
			wantName string
		}{
			{"shared job", k.BuildPodSpec(ScriptSpec{Image: "alpine", Script: "true"}), "gocdnext-job"},
			{"isolated job", isolated, "gocdnext-job"},
			{"service", k.buildServicePod("svc", ServiceSpec{Name: "db", Image: "postgres:16"}, "run", "job", 0), "gocdnext-service"},
		}
		for _, tt := range tests {
			t.Run(tt.name+"/"+instance, func(t *testing.T) {
				for label, want := range map[string]string{
					"app.kubernetes.io/name":       tt.wantName,
					"app.kubernetes.io/managed-by": "gocdnext-agent",
					"app.kubernetes.io/instance":   instance,
				} {
					if got, ok := tt.pod.Labels[label]; got != want || ok != (want != "") {
						t.Errorf("%s = %q (present %v), want %q", label, got, ok, want)
					}
				}
			})
		}
	}
}

func TestValidInstance(t *testing.T) {
	for v, want := range map[string]bool{"": true, "gocdnext": true, "a.b-c": true, "has space": false, "-x": false} {
		if got := ValidInstance(v); got != want {
			t.Errorf("ValidInstance(%q) = %v, want %v", v, got, want)
		}
	}
}

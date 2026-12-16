package engine

import "testing"

// The Helm chart's job egress NetworkPolicies
// (charts/gocdnext/templates/agent-job-networkpolicy.yaml) select pods by these
// labels. Renaming one here would silently stop the policy from applying, so
// change both together.
func TestPodLabels_MatchChartNetworkPolicySelectors(t *testing.T) {
	k := &Kubernetes{}
	tests := []struct {
		name     string
		labels   map[string]string
		wantName string
	}{
		{"shared job", podLabels(ScriptSpec{}), "gocdnext-job"},
		{"isolated job", podLabelsIsolated(IsolatedJobSpec{}), "gocdnext-job"},
		{"service", k.buildServicePod("svc", ServiceSpec{Name: "db", Image: "postgres:16"}, "run", "job", 0).Labels, "gocdnext-service"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.labels["app.kubernetes.io/name"]; got != tt.wantName {
				t.Errorf("name label = %q, want %q", got, tt.wantName)
			}
			if got := tt.labels["app.kubernetes.io/managed-by"]; got != "gocdnext-agent" {
				t.Errorf("managed-by label = %q, want gocdnext-agent", got)
			}
		})
	}
}

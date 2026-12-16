package engine

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
)

const testProxy = "http://rel-egress-proxy.ci.svc:3128"

func proxyTestEngine(t *testing.T) *Kubernetes {
	t.Helper()
	k := newIsolatedTestEngine(t)
	k.cfg.EgressProxy = testProxy
	k.cfg.EgressNoProxy = []string{".svc", "10.0.0.1"}
	return k
}

func containerEnv(t *testing.T, pod *corev1.Pod, name string) map[string]string {
	t.Helper()
	for _, c := range append(append([]corev1.Container{}, pod.Spec.InitContainers...), pod.Spec.Containers...) {
		if c.Name != name {
			continue
		}
		env := make(map[string]string, len(c.Env))
		for _, e := range c.Env {
			if _, dup := env[e.Name]; dup {
				t.Errorf("%s: %s set twice", name, e.Name)
			}
			env[e.Name] = e.Value
		}
		return env
	}
	t.Fatalf("no container %q", name)
	return nil
}

func buildBoth(t *testing.T, k *Kubernetes, env map[string]string) map[string]*corev1.Pod {
	t.Helper()
	aliases := []HostAlias{{IP: "10.4.0.9", Hostnames: []string{"postgres"}}}
	isolated, err := k.BuildIsolatedJobPodSpec(IsolatedJobSpec{
		RunID: "r", JobID: "j", Image: "alpine", Script: "true", AssignmentSecretName: "s",
		Docker: true, Env: env, HostAliases: aliases,
	})
	if err != nil {
		t.Fatalf("isolated pod: %v", err)
	}
	return map[string]*corev1.Pod{
		"isolated": isolated,
		"shared":   k.BuildPodSpec(ScriptSpec{Image: "alpine", Script: "true", Docker: true, Env: env, HostAliases: aliases}),
	}
}

// Every container that opens its own connections needs the proxy: with the
// network policy on, one that lacks it can only time out.
func TestEgressProxy_ReachesEveryContainerThatConnects(t *testing.T) {
	containers := map[string][]string{
		"isolated": {"prep", "task", "housekeeper", "dind"},
		"shared":   {"task", "dind"},
	}
	for mode, pod := range buildBoth(t, proxyTestEngine(t), nil) {
		for _, name := range containers[mode] {
			t.Run(mode+"/"+name, func(t *testing.T) {
				env := containerEnv(t, pod, name)
				for _, v := range []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy"} {
					if env[v] != testProxy {
						t.Errorf("%s = %q", v, env[v])
					}
				}
				want := "localhost,127.0.0.1,::1,169.254.169.254,metadata.google.internal,.svc,10.0.0.1,10.4.0.9,postgres"
				for _, v := range []string{"NO_PROXY", "no_proxy"} {
					if env[v] != want {
						t.Errorf("%s = %q, want %q", v, env[v], want)
					}
				}
			})
		}
	}
}

func TestEgressProxy_OffAddsNothing(t *testing.T) {
	k := newIsolatedTestEngine(t)
	for mode, pod := range buildBoth(t, k, map[string]string{"A": "b"}) {
		for _, c := range append(append([]corev1.Container{}, pod.Spec.InitContainers...), pod.Spec.Containers...) {
			for _, e := range c.Env {
				if strings.Contains(strings.ToUpper(e.Name), "PROXY") || e.Name == "JAVA_TOOL_OPTIONS" {
					t.Errorf("%s/%s: unexpected %s", mode, c.Name, e.Name)
				}
			}
		}
	}
}

func TestEgressProxy_ServicePodsAreNotProxied(t *testing.T) {
	pod := proxyTestEngine(t).buildServicePod("svc", ServiceSpec{Name: "db", Image: "postgres:16"}, "run", "job", 0)
	if n := len(pod.Spec.Containers[0].Env); n != 0 {
		t.Errorf("service pod got %d env vars, want none", n)
	}
}

func TestEgressProxy_JobEnvIsKept(t *testing.T) {
	tests := []struct {
		name string
		job  map[string]string
		want map[string]string // "-" = must be absent
	}{
		{
			// curl reads the lower-case name first, so adding ours next to the
			// job's upper-case one would override it.
			"own proxy wins in both spellings",
			map[string]string{"HTTPS_PROXY": "http://mine:1"},
			map[string]string{"HTTPS_PROXY": "http://mine:1", "https_proxy": "-", "HTTP_PROXY": testProxy, "http_proxy": testProxy},
		},
		{
			"empty opts out",
			map[string]string{"https_proxy": ""},
			map[string]string{"https_proxy": "", "HTTPS_PROXY": "-"},
		},
		{
			"no_proxy is extended, not replaced",
			map[string]string{"no_proxy": "corp.example.com"},
			map[string]string{
				"NO_PROXY": "localhost,127.0.0.1,::1,169.254.169.254,metadata.google.internal,.svc,10.0.0.1,10.4.0.9,postgres,corp.example.com",
				"no_proxy": "localhost,127.0.0.1,::1,169.254.169.254,metadata.google.internal,.svc,10.0.0.1,10.4.0.9,postgres,corp.example.com",
			},
		},
	}
	for _, tt := range tests {
		for mode, pod := range buildBoth(t, proxyTestEngine(t), tt.job) {
			t.Run(tt.name+"/"+mode, func(t *testing.T) {
				env := containerEnv(t, pod, "task")
				for name, want := range tt.want {
					got, ok := env[name]
					if want == "-" {
						if ok {
							t.Errorf("%s = %q, want it absent", name, got)
						}
					} else if !ok || got != want {
						t.Errorf("%s = %q (present %v), want %q", name, got, ok, want)
					}
				}
			})
		}
	}
}

func TestEgressProxy_DoesNotMutateTheJobEnv(t *testing.T) {
	job := map[string]string{"NO_PROXY": "x"}
	buildBoth(t, proxyTestEngine(t), job)
	if len(job) != 1 || job["NO_PROXY"] != "x" {
		t.Errorf("job env changed: %v", job)
	}
}

// The JVM ignores the *_PROXY variables. Its last -D wins, so the job's own
// options go after ours.
func TestEgressProxy_JavaOptions(t *testing.T) {
	k := proxyTestEngine(t)
	k.cfg.EgressNoProxy = []string{".svc", "10.0.0.1", "corp.example.com:8443", "*.internal", "10.0.0.0/8"}
	pod := buildBoth(t, k, map[string]string{"JAVA_TOOL_OPTIONS": "-Xmx1g"})["isolated"]
	got := containerEnv(t, pod, "task")["JAVA_TOOL_OPTIONS"]
	for _, want := range []string{
		"-Dhttp.proxyHost=rel-egress-proxy.ci.svc ", "-Dhttp.proxyPort=3128 ",
		"-Dhttps.proxyHost=rel-egress-proxy.ci.svc ", "-Dhttps.proxyPort=3128 ",
		"|*.svc|", "|10.0.0.1|", "|corp.example.com|*.corp.example.com|", "|*.internal|", "|postgres ",
		"-Daether.connector.http.useSystemProperties=true ",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %q", want, got)
		}
	}
	if strings.Contains(got, "/8") {
		t.Errorf("CIDR has no JVM equivalent, must be left out: %q", got)
	}
	if !strings.HasSuffix(got, " -Xmx1g") {
		t.Errorf("job options must come last: %q", got)
	}
}

func TestValidateEgressProxy(t *testing.T) {
	tests := []struct {
		name, url string
		noProxy   []string
		ok        bool
	}{
		{"off", "", nil, true},
		{"service url", testProxy, []string{".svc", "10.0.0.0/8", "*.x.example", "::1", "h:80"}, true},
		{"trailing slash", testProxy + "/", nil, true},
		{"no scheme", "proxy:3128", nil, false},
		{"tls proxy", "https://proxy:3128", nil, false},
		{"no port", "http://proxy", nil, false},
		{"bad port", "http://proxy:99999", nil, false},
		{"no host", "http://:3128", nil, false},
		// Every job can read its environment.
		{"credentials", "http://u:hunter2@proxy:3128", nil, false},
		{"path", "http://proxy:3128/x", nil, false},
		{"host smuggles a JVM option", "http://p%20-Dx=y:3128", nil, false},
		{"no_proxy smuggles a JVM option", testProxy, []string{"a -javaagent:x"}, false},
		{"no_proxy separator", testProxy, []string{"a,b"}, false},
		{"no_proxy empty", testProxy, []string{""}, false},
		{"no_proxy without a proxy", "", []string{".svc"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateEgressProxy(tt.url, tt.noProxy)
			if (err == nil) != tt.ok {
				t.Fatalf("err = %v, want ok=%v", err, tt.ok)
			}
			if err != nil && strings.Contains(err.Error(), "hunter2") {
				t.Errorf("error leaks the credential: %v", err)
			}
		})
	}
}

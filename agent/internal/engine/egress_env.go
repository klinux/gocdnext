package engine

import (
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
)

// The egress proxy variables added to job pods (KubernetesConfig.EgressProxy).
// They make well-behaved tools use the proxy; they are not the control. A job can
// unset them, and then only the network policy stops it from connecting directly.

const javaToolOptions = "JAVA_TOOL_OPTIONS"

// builtinNoProxy never goes through the proxy. It refuses metadata addresses, so
// sending them there would only hide the real answer.
var builtinNoProxy = []string{"localhost", "127.0.0.1", "::1", "169.254.169.254", "metadata.google.internal"}

// No spaces or commas: entries are joined into NO_PROXY and into a JVM option.
var (
	noProxyEntry = regexp.MustCompile(`^[A-Za-z0-9.*:/_\[\]-]{1,253}$`)
	proxyHost    = regexp.MustCompile(`^[A-Za-z0-9.-]{1,253}$`)
)

// ValidateEgressProxy checks the operator's proxy URL and NO_PROXY entries. An
// empty URL means no proxy. Errors never quote the URL: it may hold a credential.
func ValidateEgressProxy(proxy string, noProxy []string) error {
	if proxy == "" {
		if len(noProxy) > 0 {
			return errors.New("no-proxy entries are set but the proxy URL is empty")
		}
		return nil
	}
	u, err := url.Parse(proxy)
	if err != nil {
		return errors.New("proxy URL does not parse")
	}
	if u.User != nil {
		return errors.New("proxy URL must not hold credentials: every job can read its environment")
	}
	port, err := strconv.ParseUint(u.Port(), 10, 16)
	if u.Scheme != "http" || !proxyHost.MatchString(u.Hostname()) || err != nil || port == 0 ||
		strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("proxy URL must look like http://host:port")
	}
	for _, e := range noProxy {
		if !noProxyEntry.MatchString(e) {
			return fmt.Errorf("invalid no-proxy entry %q", e)
		}
	}
	return nil
}

// noProxyFor adds the job's own services: they are reached by pod IP, through
// /etc/hosts names the proxy can't resolve.
func (k *Kubernetes) noProxyFor(aliases []HostAlias) []string {
	out := append([]string{}, builtinNoProxy...)
	out = append(out, k.cfg.EgressNoProxy...)
	for _, a := range aliases {
		out = append(out, a.IP)
		out = append(out, a.Hostnames...)
	}
	return out
}

// proxyEnvVars is the environment for the containers gocdnext itself runs in the
// job pod. Nil when no proxy is configured.
func (k *Kubernetes) proxyEnvVars(aliases []HostAlias) []corev1.EnvVar {
	if k.cfg.EgressProxy == "" {
		return nil
	}
	proxy, noProxy := k.cfg.EgressProxy, strings.Join(k.noProxyFor(aliases), ",")
	return []corev1.EnvVar{
		{Name: "HTTP_PROXY", Value: proxy}, {Name: "http_proxy", Value: proxy},
		{Name: "HTTPS_PROXY", Value: proxy}, {Name: "https_proxy", Value: proxy},
		{Name: "NO_PROXY", Value: noProxy}, {Name: "no_proxy", Value: noProxy},
	}
}

// withProxyEnv returns the task's environment with the proxy variables added.
// What the job sets itself is kept: its proxy wins, its NO_PROXY and JVM options
// are appended to ours.
func (k *Kubernetes) withProxyEnv(env map[string]string, aliases []HostAlias) map[string]string {
	if k.cfg.EgressProxy == "" {
		return env
	}
	out := make(map[string]string, len(env)+7)
	maps.Copy(out, env)
	noProxy := k.noProxyFor(aliases)

	for _, names := range [][2]string{{"HTTP_PROXY", "http_proxy"}, {"HTTPS_PROXY", "https_proxy"}} {
		_, upper := env[names[0]]
		_, lower := env[names[1]]
		// Tools disagree on which spelling wins, so never mix ours with the job's.
		if !upper && !lower {
			out[names[0]], out[names[1]] = k.cfg.EgressProxy, k.cfg.EgressProxy
		}
	}
	joined := strings.Join(noProxy, ",")
	for _, name := range []string{"NO_PROXY", "no_proxy"} {
		if v := strings.TrimSpace(env[name]); v != "" {
			joined += "," + v
		}
	}
	out["NO_PROXY"], out["no_proxy"] = joined, joined

	// The JVM takes the last of two equal options.
	out[javaToolOptions] = strings.TrimSpace(javaProxyOptions(k.cfg.EgressProxy, noProxy) + " " + env[javaToolOptions])
	return out
}

// javaProxyOptions translates the proxy for JVM tools, which ignore *_PROXY.
func javaProxyOptions(proxy string, noProxy []string) string {
	u, err := url.Parse(proxy)
	if err != nil {
		return "" // unreachable: ValidateEgressProxy ran at startup
	}
	var hosts []string
	for _, e := range noProxy {
		hosts = append(hosts, javaNonProxyHosts(e)...)
	}
	var b strings.Builder
	for _, scheme := range []string{"http", "https"} {
		fmt.Fprintf(&b, "-D%s.proxyHost=%s -D%s.proxyPort=%s ", scheme, u.Hostname(), scheme, u.Port())
	}
	// Covers https too; there is no https.nonProxyHosts.
	b.WriteString("-Dhttp.nonProxyHosts=" + strings.Join(hosts, "|"))
	// Maven 3.9's resolver ignores the options above unless told to read them.
	b.WriteString(" -Daether.connector.http.useSystemProperties=true")
	return b.String()
}

// javaNonProxyHosts converts one NO_PROXY entry. The JVM has no CIDR or port
// matching, and needs an explicit wildcard where NO_PROXY implies subdomains.
func javaNonProxyHosts(entry string) []string {
	switch {
	case strings.Contains(entry, "/"):
		return nil
	case strings.Count(entry, ":") > 1: // IPv6
		return []string{"[" + strings.Trim(entry, "[]") + "]"}
	}
	host, _, _ := strings.Cut(entry, ":")
	switch {
	case strings.HasPrefix(host, "."):
		return []string{"*" + host}
	case strings.HasPrefix(host, "*"), !strings.Contains(host, "."), isIPv4(host):
		return []string{host}
	}
	return []string{host, "*." + host}
}

func isIPv4(s string) bool {
	return strings.Trim(s, "0123456789.") == ""
}

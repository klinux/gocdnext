package egress

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// newTestProxy dials every name at loopback through a plain dialer: the real
// guard refuses loopback, and TestProxy_GuardAppliesAfterDNS covers it.
func newTestProxy(t *testing.T, mode Mode, allow ...string) (*Proxy, *syncBuffer) {
	t.Helper()
	policy, err := ParsePolicy(allow)
	if err != nil {
		t.Fatalf("policy: %v", err)
	}
	logs := &syncBuffer{}
	p, err := New(Config{Mode: mode, Policy: policy, Logger: slog.New(slog.NewTextHandler(logs, nil))})
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	p.dial = func(ctx context.Context, network, address string) (net.Conn, error) {
		_, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		var d net.Dialer
		return d.DialContext(ctx, network, net.JoinHostPort("127.0.0.1", port))
	}
	return p, logs
}

func portOf(t *testing.T, addr string) string {
	t.Helper()
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("port: %v", err)
	}
	return port
}

func clientVia(t *testing.T, proxyURL string, roots *x509.CertPool) *http.Client {
	t.Helper()
	u, err := url.Parse(proxyURL)
	if err != nil {
		t.Fatalf("proxy url: %v", err)
	}
	u.User = url.UserPassword("job", "proxy-credential")
	tr := &http.Transport{Proxy: http.ProxyURL(u), TLSClientConfig: &tls.Config{RootCAs: roots}}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr, Timeout: 10 * time.Second}
}

func TestProxy_Decisions(t *testing.T) {
	tests := []struct {
		name     string
		mode     Mode
		useTLS   bool
		listed   bool
		wantPass bool
		decision decision
	}{
		{"https listed", ModeEnforce, true, true, true, decisionAllowed},
		{"https unlisted", ModeEnforce, true, false, false, decisionDenied},
		{"http listed", ModeEnforce, false, true, true, decisionAllowed},
		{"http unlisted", ModeEnforce, false, false, false, decisionDenied},
		{"https unlisted, observing", ModeObserve, true, false, true, decisionWouldDeny},
		{"http unlisted, observing", ModeObserve, false, false, true, decisionWouldDeny},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var conns atomic.Int32
			upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				for _, h := range []string{"Proxy-Authorization", "X-Forwarded-For"} {
					if r.Header.Get(h) != "" {
						t.Errorf("%s reached the destination", h)
					}
				}
				_, _ = io.WriteString(w, "hello")
			}))
			upstream.Config.ConnState = func(_ net.Conn, s http.ConnState) {
				if s == http.StateNew {
					conns.Add(1)
				}
			}
			scheme, roots := "http", (*x509.CertPool)(nil)
			if tt.useTLS {
				upstream.StartTLS()
				scheme, roots = "https", x509.NewCertPool()
				roots.AddCert(upstream.Certificate())
			} else {
				upstream.Start()
			}
			defer upstream.Close()
			dest := "dest.example.com:" + portOf(t, upstream.Listener.Addr().String())

			allow := "other.example.com"
			if tt.listed {
				allow = dest
			}
			p, logs := newTestProxy(t, tt.mode, allow)
			front := httptest.NewServer(p)
			defer front.Close()

			resp, err := clientVia(t, front.URL, roots).Get(scheme + "://" + dest + "/path?token=query-secret")
			passed := false
			if err == nil {
				body, _ := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				passed = resp.StatusCode == http.StatusOK && string(body) == "hello"
			}
			if passed != tt.wantPass {
				t.Fatalf("passed = %v (err %v), want %v", passed, err, tt.wantPass)
			}
			if !tt.wantPass && conns.Load() != 0 {
				t.Fatal("a refused request must not connect to the destination")
			}
			if got := testutil.ToFloat64(p.report.requests.WithLabelValues(string(tt.decision))); got != 1 {
				t.Fatalf("%s count = %v, want 1", tt.decision, got)
			}
			if logged := strings.Contains(logs.String(), "host=dest.example.com"); logged == tt.listed {
				t.Fatalf("host logged = %v, want %v\n%s", logged, !tt.listed, logs)
			}
			for _, s := range []string{"query-secret", "/path", "proxy-credential"} {
				if strings.Contains(logs.String(), s) {
					t.Fatalf("log leaks %q: %s", s, logs)
				}
			}
		})
	}
}

// The refusal depends on the resolved address, so it holds for a listed name and
// in observe mode.
func TestProxy_GuardAppliesAfterDNS(t *testing.T) {
	upstream := httptest.NewServer(http.NotFoundHandler())
	defer upstream.Close()
	port := portOf(t, upstream.Listener.Addr().String())
	for _, mode := range []Mode{ModeEnforce, ModeObserve} {
		for _, method := range []string{http.MethodConnect, http.MethodGet} {
			t.Run(fmt.Sprintf("%s %s", mode, method), func(t *testing.T) {
				policy, err := ParsePolicy([]string{"localhost:" + port})
				if err != nil {
					t.Fatalf("policy: %v", err)
				}
				p, err := New(Config{Mode: mode, Policy: policy, Logger: slog.New(slog.DiscardHandler)})
				if err != nil {
					t.Fatalf("new: %v", err)
				}
				uri := "localhost:" + port
				if method == http.MethodGet {
					uri = "http://" + uri + "/"
				}
				rec := httptest.NewRecorder()
				p.ServeHTTP(rec, httptest.NewRequest(method, uri, nil))
				if rec.Code != http.StatusForbidden {
					t.Fatalf("status = %d (%s), want 403", rec.Code, rec.Body)
				}
				if got := testutil.ToFloat64(p.report.requests.WithLabelValues(string(decisionBlocked))); got != 1 {
					t.Fatalf("blocked count = %v, want 1", got)
				}
			})
		}
	}
}

func TestProxy_RejectsNonProxyRequests(t *testing.T) {
	p, _ := newTestProxy(t, ModeObserve)
	for _, uri := range []string{"/", "https://example.com/", "ftp://example.com/", "http://user:pw@example.com/"} {
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, uri, nil))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("GET %s = %d, want 400", uri, rec.Code)
		}
	}
}

func TestProxy_UnreachableDestination(t *testing.T) {
	p, _ := newTestProxy(t, ModeEnforce, "gone.example.com")
	p.dial = func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("internal detail") }
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest(http.MethodConnect, "gone.example.com:443", nil))
	if rec.Code != http.StatusBadGateway || strings.Contains(rec.Body.String(), "internal detail") {
		t.Fatalf("got %d %q, want a generic 502", rec.Code, rec.Body)
	}
}

func TestLimiter(t *testing.T) {
	l := newLimiter(3, 2)
	r1, ok1 := l.acquire("10.0.0.1")
	_, ok2 := l.acquire("10.0.0.1")
	_, ok3 := l.acquire("10.0.0.1") // over the per-client cap
	_, ok4 := l.acquire("10.0.0.2")
	_, ok5 := l.acquire("10.0.0.3") // over the global cap
	if !ok1 || !ok2 || ok3 || !ok4 || ok5 {
		t.Fatalf("acquired = %v %v %v %v %v", ok1, ok2, ok3, ok4, ok5)
	}
	r1()
	if _, ok := l.acquire("10.0.0.3"); !ok {
		t.Fatal("a released slot must be reusable")
	}
}

func TestReporter_LogsEachDestinationOncePerWindow(t *testing.T) {
	logs := &syncBuffer{}
	r := newReporter(slog.New(slog.NewTextHandler(logs, nil)))
	now := time.Unix(1000, 0)
	r.now = func() time.Time { return now }
	ctx := context.Background()
	lines := func() int { return strings.Count(logs.String(), "\n") }

	for range 5 {
		r.record(ctx, event{target: target{"a.example.com", 443}, decision: decisionDenied, client: "c"})
	}
	if lines() != 1 {
		t.Fatalf("lines = %d, want 1", lines())
	}
	for i := range maxReportedHosts * 2 {
		r.record(ctx, event{target: target{fmt.Sprintf("h%d.example.com", i), 443}, decision: decisionDenied, client: "c"})
	}
	if want := maxReportedHosts + 1; lines() != want { // +1: the overflow notice
		t.Fatalf("lines = %d, want %d", lines(), want)
	}
	now = now.Add(reportWindow)
	before := lines()
	r.record(ctx, event{target: target{"a.example.com", 443}, decision: decisionDenied, client: "c"})
	if lines() != before+1 {
		t.Fatal("a new window must log the destination again")
	}
}

func TestNew_RejectsUnknownMode(t *testing.T) {
	for _, mode := range []Mode{"", "off", "Enforce"} {
		if _, err := New(Config{Mode: mode, Logger: slog.New(slog.DiscardHandler)}); err == nil {
			t.Errorf("mode %q accepted", mode)
		}
	}
}

func BenchmarkPolicyAllows(b *testing.B) {
	p, err := ParsePolicy([]string{"github.com", "*.example.org"})
	if err != nil {
		b.Fatal(err)
	}
	t := target{"a.b.example.org", 443}
	b.ReportAllocs()
	for b.Loop() {
		if !p.allows(t) {
			b.Fatal("refused")
		}
	}
}

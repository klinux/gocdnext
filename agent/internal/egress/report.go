package egress

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// decision is the closed set of outcomes, used as a metric label.
type decision string

const (
	decisionAllowed    decision = "allowed"
	decisionWouldDeny  decision = "would_deny" // observe mode: not listed, let through
	decisionDenied     decision = "denied"
	decisionBlocked    decision = "blocked_address"
	decisionDialError  decision = "dial_error"
	decisionBadRequest decision = "bad_request"
	decisionOverloaded decision = "overloaded"
	// CONNECT tunnels are also checked once open, so these follow an "allowed".
	decisionNameMismatch  decision = "name_mismatch" // the TLS server name is another, unlisted host
	decisionNotTLS        decision = "not_tls"
	decisionEncryptedName decision = "encrypted_name" // ECH: the real server name may be hidden
)

const (
	reportWindow     = time.Minute
	maxReportedHosts = 1000
)

// event is one decision. target is zero when there is no valid destination.
type event struct {
	target   target
	decision decision
	client   string
	sni      string // set when it differs from target
	// passed marks a problem that observe mode let through.
	passed bool
}

// reporter counts every decision and logs each destination at most once per
// window. Jobs choose the hostnames, so without a bound a script could flood the
// log; for the same reason hosts are never a metric label.
type reporter struct {
	log      *slog.Logger
	now      func() time.Time
	registry *prometheus.Registry
	requests *prometheus.CounterVec
	tunnels  prometheus.Gauge

	mu          sync.Mutex
	windowStart time.Time
	seen        map[event]struct{}
	overflowed  bool
}

func newReporter(log *slog.Logger) *reporter {
	r := &reporter{
		log:      log,
		now:      time.Now,
		registry: prometheus.NewRegistry(),
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "gocdnext_egress_requests_total",
			Help: "Egress proxy decisions. A request let through that then fails to connect or is refused once the tunnel opens adds a second one.",
		}, []string{"decision"}),
		tunnels: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "gocdnext_egress_tunnels_active",
			Help: "CONNECT tunnels currently open.",
		}),
		seen: make(map[event]struct{}),
	}
	r.registry.MustRegister(r.requests, r.tunnels,
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	return r
}

func (r *reporter) metricsHandler() http.Handler {
	return promhttp.HandlerFor(r.registry, promhttp.HandlerOpts{Registry: r.registry})
}

func (r *reporter) record(ctx context.Context, e event) {
	r.requests.WithLabelValues(string(e.decision)).Inc()
	if e.decision == decisionAllowed || e.decision == decisionBadRequest {
		return
	}
	// One line per destination, whichever job asked. Overload is the exception:
	// there the client is the only thing worth reporting.
	key := e
	if e.decision != decisionOverloaded {
		key.client = ""
	}
	first, overflow := r.firstInWindow(key)
	if overflow {
		r.log.Warn("egress: too many distinct events this minute, not logging the rest", "limit", maxReportedHosts)
	}
	if !first {
		return
	}
	level := slog.LevelWarn
	if e.passed {
		level = slog.LevelInfo
	}
	attrs := []any{"decision", string(e.decision), "let_through", e.passed, "client", e.client}
	if e.target != (target{}) {
		attrs = append(attrs, "host", e.target.host, "port", e.target.port)
	}
	if e.sni != "" {
		attrs = append(attrs, "sni", e.sni)
	}
	r.log.Log(ctx, level, "egress: "+string(e.decision), attrs...)
}

func (r *reporter) firstInWindow(k event) (first, overflow bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if now := r.now(); now.Sub(r.windowStart) >= reportWindow {
		r.windowStart = now
		clear(r.seen)
		r.overflowed = false
	}
	if _, dup := r.seen[k]; dup {
		return false, false
	}
	if len(r.seen) >= maxReportedHosts {
		overflow = !r.overflowed
		r.overflowed = true
		return false, overflow
	}
	r.seen[k] = struct{}{}
	return true, false
}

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
)

const (
	reportWindow     = time.Minute
	maxReportedHosts = 1000
)

type reportKey struct {
	target   target
	decision decision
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
	seen        map[reportKey]struct{}
	overflowed  bool
}

func newReporter(log *slog.Logger) *reporter {
	r := &reporter{
		log:      log,
		now:      time.Now,
		registry: prometheus.NewRegistry(),
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "gocdnext_egress_requests_total",
			Help: "Egress proxy decisions. A request let through that then fails to connect adds a second one (dial_error or blocked_address).",
		}, []string{"decision"}),
		tunnels: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "gocdnext_egress_tunnels_active",
			Help: "CONNECT tunnels currently open.",
		}),
		seen: make(map[reportKey]struct{}),
	}
	r.registry.MustRegister(r.requests, r.tunnels,
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	return r
}

func (r *reporter) metricsHandler() http.Handler {
	return promhttp.HandlerFor(r.registry, promhttp.HandlerOpts{Registry: r.registry})
}

// record takes a zero target when the request never yielded a valid one.
func (r *reporter) record(ctx context.Context, t target, d decision, client string) {
	r.requests.WithLabelValues(string(d)).Inc()
	if d == decisionAllowed || t == (target{}) {
		return
	}
	first, overflow := r.firstInWindow(reportKey{t, d})
	if overflow {
		r.log.Warn("egress: too many distinct destinations this minute, not logging the rest", "limit", maxReportedHosts)
	}
	if !first {
		return
	}
	level := slog.LevelWarn
	if d == decisionWouldDeny {
		level = slog.LevelInfo
	}
	r.log.Log(ctx, level, "egress: "+string(d), "decision", string(d), "host", t.host, "port", t.port, "client", client)
}

func (r *reporter) firstInWindow(k reportKey) (first, overflow bool) {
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

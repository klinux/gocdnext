package egress

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"sync"
	"time"
)

// Mode says what happens to a destination that is not on the list.
type Mode string

const (
	// ModeEnforce refuses it.
	ModeEnforce Mode = "enforce"
	// ModeObserve lets it through and reports it, to build the list.
	ModeObserve Mode = "observe"
)

const (
	dialTimeout       = 10 * time.Second
	defaultTunnelIdle = 10 * time.Minute
)

// Config is the proxy's immutable configuration.
type Config struct {
	Mode   Mode
	Policy Policy
	Logger *slog.Logger
}

// Proxy is an HTTP forward proxy: CONNECT tunnels plus plain absolute-URI HTTP.
type Proxy struct {
	mode       Mode
	policy     Policy
	report     *reporter
	dial       func(ctx context.Context, network, address string) (net.Conn, error)
	forward    *httputil.ReverseProxy
	tunnelIdle time.Duration
	limit      *limiter

	tunnels   sync.WaitGroup
	tunnelCtx context.Context // ends when draining runs out of time
	abort     context.CancelFunc
}

// New validates cfg and builds a Proxy.
func New(cfg Config) (*Proxy, error) {
	if cfg.Mode != ModeEnforce && cfg.Mode != ModeObserve {
		return nil, fmt.Errorf("egress: unknown mode %q (want %q or %q)", cfg.Mode, ModeEnforce, ModeObserve)
	}
	if cfg.Logger == nil {
		return nil, errors.New("egress: logger is required")
	}
	dialer := &net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second, Control: guardDial}
	p := &Proxy{
		mode:       cfg.Mode,
		policy:     cfg.Policy,
		report:     newReporter(cfg.Logger),
		dial:       dialer.DialContext,
		tunnelIdle: defaultTunnelIdle,
		limit:      newLimiter(defaultMaxActive, defaultMaxPerClient),
	}
	p.tunnelCtx, p.abort = context.WithCancel(context.Background())
	p.forward = &httputil.ReverseProxy{
		// The request is already absolute and checked; Rewrite (unlike Director)
		// also keeps the proxy from adding X-Forwarded-For.
		Rewrite: func(*httputil.ProxyRequest) {},
		Transport: &http.Transport{
			// No Proxy: following our own HTTP_PROXY would loop or skip the guard.
			DialContext:           func(ctx context.Context, n, a string) (net.Conn, error) { return p.dial(ctx, n, a) },
			DisableCompression:    true, // relay bodies untouched
			MaxIdleConns:          100,
			IdleConnTimeout:       90 * time.Second,
			ResponseHeaderTimeout: 5 * time.Minute,
		},
		FlushInterval: -1,
		ErrorHandler:  p.forwardFailed,
		ErrorLog:      slog.NewLogLogger(cfg.Logger.Handler(), slog.LevelDebug),
	}
	return p, nil
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	release, ok := p.limit.acquire(r.RemoteAddr)
	if !ok {
		p.report.record(r.Context(), target{}, decisionOverloaded, r.RemoteAddr)
		refuse(w, http.StatusServiceUnavailable, "too many open connections, retry later")
		return
	}
	defer release()

	isConnect := r.Method == http.MethodConnect
	var t target
	err := errBadTarget
	switch {
	case isConnect:
		t, err = parseTarget(r.Host, 0)
	case r.URL.Scheme == "http" && r.URL.User == nil:
		t, err = parseTarget(r.URL.Host, 80)
	}
	if err != nil {
		p.report.record(r.Context(), target{}, decisionBadRequest, r.RemoteAddr)
		refuse(w, http.StatusBadRequest, "this is a forward proxy: send CONNECT host:port or an absolute http:// URL")
		return
	}
	if !p.policy.allows(t) {
		if p.mode == ModeEnforce {
			p.report.record(r.Context(), t, decisionDenied, r.RemoteAddr)
			refuse(w, http.StatusForbidden, t.String()+" is not on the egress allow-list")
			return
		}
		p.report.record(r.Context(), t, decisionWouldDeny, r.RemoteAddr)
	} else {
		p.report.record(r.Context(), t, decisionAllowed, r.RemoteAddr)
	}
	if isConnect {
		p.connect(w, r, t)
		return
	}
	// Dial exactly what was checked, not a second parse of the client's input.
	r.URL.Host = t.String()
	p.forward.ServeHTTP(w, r)
}

func (p *Proxy) connect(w http.ResponseWriter, r *http.Request, t target) {
	upstream, err := p.dial(r.Context(), "tcp", t.String())
	if err != nil {
		p.dialFailed(w, r, t, err)
		return
	}
	// Counted before Hijack: afterwards http.Server.Shutdown stops tracking the
	// connection and could let Serve return while the tunnel is starting.
	p.tunnels.Add(1)
	defer p.tunnels.Done()
	client, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		_ = upstream.Close() // never used
		refuse(w, http.StatusInternalServerError, "cannot open a tunnel on this connection")
		return
	}
	p.report.tunnels.Inc()
	defer p.report.tunnels.Dec()
	// A failed write surfaces as the first read error inside the tunnel.
	_ = client.SetWriteDeadline(time.Now().Add(dialTimeout))
	_, _ = client.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
	// Read through the buffer: it may already hold the start of the TLS handshake.
	tunnel(p.tunnelCtx, client, buffered.Reader, upstream, p.tunnelIdle)
}

func (p *Proxy) forwardFailed(w http.ResponseWriter, r *http.Request, err error) {
	t, parseErr := parseTarget(r.URL.Host, 80)
	if parseErr != nil {
		t = target{} // unreachable: ServeHTTP set it from a valid target
	}
	p.dialFailed(w, r, t, err)
}

func (p *Proxy) dialFailed(w http.ResponseWriter, r *http.Request, t target, err error) {
	if errors.Is(err, errBlockedAddress) {
		p.report.record(r.Context(), t, decisionBlocked, r.RemoteAddr)
		refuse(w, http.StatusForbidden, t.String()+" resolves to an address the egress proxy never reaches")
		return
	}
	if r.Context().Err() != nil {
		return // the client left; not a destination problem
	}
	p.report.record(r.Context(), t, decisionDialError, r.RemoteAddr)
	refuse(w, http.StatusBadGateway, "cannot reach "+t.String())
}

func refuse(w http.ResponseWriter, status int, msg string) {
	// Tells a refusal by the proxy apart from a 403 by the destination.
	w.Header().Set("X-Gocdnext-Egress", "refused")
	http.Error(w, "gocdnext egress proxy: "+msg, status)
}

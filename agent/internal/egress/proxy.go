package egress

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"strings"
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
	helloTimeout      = 10 * time.Second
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
	helloWait  time.Duration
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
		helloWait:  helloTimeout,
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
		p.report.record(r.Context(), event{decision: decisionBadRequest, client: r.RemoteAddr})
		refuse(w, http.StatusBadRequest, "this is a forward proxy: send CONNECT host:port or an absolute http:// URL")
		return
	}
	if !p.policy.allows(t) {
		if p.mode == ModeEnforce {
			p.report.record(r.Context(), event{target: t, decision: decisionDenied, client: r.RemoteAddr})
			refuse(w, http.StatusForbidden, t.String()+" is not on the egress allow-list")
			return
		}
		p.report.record(r.Context(), event{target: t, decision: decisionWouldDeny, client: r.RemoteAddr, passed: true})
	} else {
		p.report.record(r.Context(), event{target: t, decision: decisionAllowed, client: r.RemoteAddr})
	}
	if isConnect {
		p.connect(w, r, t)
		return
	}
	// Dial and name exactly what was checked. net/http already replaces a
	// conflicting Host header with the URL's host; setting it here keeps the
	// destination's virtual host from depending on that.
	r.URL.Host = t.String()
	r.Host = r.URL.Host
	if t.port == 80 {
		r.Host = strings.TrimSuffix(r.Host, ":80")
	}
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
	clientReader, ok := p.checkServerName(r, t, client, buffered.Reader)
	if !ok {
		_ = client.Close()   // refused: nothing left to flush
		_ = upstream.Close() // never received a byte
		return
	}
	tunnel(p.tunnelCtx, client, clientReader, upstream, p.tunnelIdle)
}

// checkServerName makes sure a tunnel to a listed name is used for a listed name.
// Many sites can share one address, so without this a client could CONNECT to a
// listed host and ask that server, through TLS SNI, for another one. Tunnels that
// aren't TLS can't be checked and are refused. A destination listed as an IP has
// no name to compare: listing it allows whatever is behind it.
//
// It returns a reader that replays what was consumed. The encrypted Host header
// stays invisible, so a server that ignores a Host/SNI mismatch can still be
// asked for another of its sites.
func (p *Proxy) checkServerName(r *http.Request, t target, client net.Conn, src io.Reader) (io.Reader, bool) {
	if _, err := netip.ParseAddr(t.host); err == nil {
		return src, true
	}
	stop := context.AfterFunc(p.tunnelCtx, func() { _ = client.Close() }) // don't outlive the drain
	defer stop()
	_ = client.SetReadDeadline(time.Now().Add(p.helloWait)) // tunnel resets it; a closed conn fails the read
	hello := readClientHello(src)

	e := event{target: t, client: r.RemoteAddr, passed: p.mode == ModeObserve}
	switch {
	case !hello.isTLS && len(hello.consumed) == 0 && p.mode == ModeEnforce:
		return nil, false // connected and left, or never spoke: no data to judge
	case !hello.isTLS:
		e.decision = decisionNotTLS
	default:
		name, err := parseTarget(hello.serverName, t.port)
		listed := err == nil && (name == t || p.policy.allows(name))
		if listed && !hello.hasECH {
			return io.MultiReader(bytes.NewReader(hello.consumed), src), true
		}
		// Browsers also send this extension with random content (GREASE), made to
		// be indistinguishable from the real one, so both are refused.
		e.decision = decisionEncryptedName
		if !listed {
			e.decision = decisionNameMismatch
		}
		if err == nil && name.host != t.host {
			e.sni = name.host
		}
	}
	p.report.record(r.Context(), e)
	if !e.passed {
		if hello.isTLS {
			_, _ = client.Write(tlsUnrecognizedName) // courtesy; the connection closes either way
		}
		return nil, false
	}
	return io.MultiReader(bytes.NewReader(hello.consumed), src), true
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
		p.report.record(r.Context(), event{target: t, decision: decisionBlocked, client: r.RemoteAddr})
		refuse(w, http.StatusForbidden, t.String()+" resolves to an address the egress proxy never reaches")
		return
	}
	if r.Context().Err() != nil {
		return // the client left; not a destination problem
	}
	p.report.record(r.Context(), event{target: t, decision: decisionDialError, client: r.RemoteAddr})
	refuse(w, http.StatusBadGateway, "cannot reach "+t.String())
}

func refuse(w http.ResponseWriter, status int, msg string) {
	// Tells a refusal by the proxy apart from a 403 by the destination.
	w.Header().Set("X-Gocdnext-Egress", "refused")
	http.Error(w, "gocdnext egress proxy: "+msg, status)
}

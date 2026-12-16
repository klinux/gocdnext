package egress

import (
	"net"
	"sync"
)

const (
	// defaultMaxActive bounds the proxy's file descriptors and goroutines.
	defaultMaxActive = 4096
	// defaultMaxPerClient keeps one job from taking every slot. Each job pod has
	// its own IP; parallel package managers use tens of connections.
	defaultMaxPerClient = 512
)

// limiter caps open client connections, overall and per client IP.
type limiter struct {
	maxActive, maxPerClient int

	mu        sync.Mutex
	active    int
	perClient map[string]int
}

func newLimiter(maxActive, maxPerClient int) *limiter {
	return &limiter{maxActive: maxActive, maxPerClient: maxPerClient, perClient: make(map[string]int)}
}

// acquire returns ok=false when over a cap; otherwise the caller must release.
func (l *limiter) acquire(ip string) (release func(), ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.active >= l.maxActive || l.perClient[ip] >= l.maxPerClient {
		return nil, false
	}
	l.active++
	l.perClient[ip]++
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.active--
		if l.perClient[ip]--; l.perClient[ip] == 0 {
			delete(l.perClient, ip)
		}
	}, true
}

// limitedListener counts a connection from accept to close. Limiting in the HTTP
// handler would miss clients that connect and never send a request.
type limitedListener struct {
	net.Listener
	limit    *limiter
	rejected func(clientIP string)
}

func (l limitedListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		ip := clientIP(conn.RemoteAddr().String())
		release, ok := l.limit.acquire(ip)
		if ok {
			return &limitedConn{Conn: conn, release: release}, nil
		}
		l.rejected(ip)
		_ = conn.Close() // refused before a byte was exchanged
	}
}

type limitedConn struct {
	net.Conn
	once    sync.Once
	release func()
}

func (c *limitedConn) Close() error {
	defer c.once.Do(c.release)
	return c.Conn.Close()
}

// CloseWrite keeps half-close working through the wrapper (see tunnel).
func (c *limitedConn) CloseWrite() error {
	if hc, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return hc.CloseWrite()
	}
	return net.ErrClosed
}

func clientIP(remoteAddr string) string {
	ip, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return remoteAddr
	}
	return ip
}

package egress

import (
	"net"
	"sync"
)

const (
	// defaultMaxActive bounds the proxy's file descriptors and goroutines.
	defaultMaxActive = 4096
	// defaultMaxPerClient keeps one runaway job from taking every slot. Each job
	// pod has its own IP; parallel package managers use tens of connections.
	defaultMaxPerClient = 512
)

// limiter caps concurrent requests and tunnels, overall and per client IP.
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
func (l *limiter) acquire(remoteAddr string) (release func(), ok bool) {
	ip, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		ip = remoteAddr
	}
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

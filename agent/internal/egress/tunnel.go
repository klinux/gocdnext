package egress

import (
	"context"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// tunnel relays bytes both ways until both sides finish, either fails, ctx ends,
// or NEITHER direction moves data for idle. The idle clock is shared: during a
// long download the client sends nothing, and a per-direction clock would cut a
// healthy transfer.
func tunnel(ctx context.Context, client net.Conn, clientReader io.Reader, upstream net.Conn, idle time.Duration) {
	closeBoth := func() {
		_ = client.Close()   // best effort: the relay is over either way
		_ = upstream.Close() // idem
	}
	defer closeBoth()
	stop := context.AfterFunc(ctx, closeBoth)
	defer stop()

	clock := &idleClock{conns: [2]net.Conn{client, upstream}, idle: idle}
	clock.extend(time.Now())

	var wg sync.WaitGroup
	relay := func(dst net.Conn, src io.Reader) {
		defer wg.Done()
		if _, err := io.Copy(dst, clockedReader{src, clock}); err != nil {
			closeBoth()
			return
		}
		// EOF: pass on the half-close so the peer sees the end of the stream
		// while the other direction keeps flowing.
		if hc, ok := dst.(interface{ CloseWrite() error }); ok && hc.CloseWrite() == nil {
			return
		}
		closeBoth()
	}
	wg.Add(2)
	go relay(upstream, clientReader)
	go relay(client, upstream)
	wg.Wait()
}

type idleClock struct {
	conns [2]net.Conn
	idle  time.Duration
	last  atomic.Int64 // unix nanos of the last extension
}

// touch extends the deadlines, at most once per tenth of the idle window so a
// busy tunnel doesn't reset timers on every read.
func (c *idleClock) touch() {
	now := time.Now()
	last := c.last.Load()
	if now.UnixNano()-last < int64(c.idle/10) || !c.last.CompareAndSwap(last, now.UnixNano()) {
		return
	}
	c.extend(now)
}

func (c *idleClock) extend(now time.Time) {
	c.last.Store(now.UnixNano())
	for _, conn := range c.conns {
		_ = conn.SetDeadline(now.Add(c.idle)) // fails only on a closed conn, which the copy reports
	}
}

type clockedReader struct {
	r     io.Reader
	clock *idleClock
}

func (r clockedReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if n > 0 {
		r.clock.touch()
	}
	return n, err
}

package egress

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"
)

// Serve runs the proxy on ln and /metrics + /healthz on adminLn until ctx ends
// or a listener fails. On ctx end it stops accepting, gives open transfers up to
// drain to finish, then cuts them. It owns both listeners.
func (p *Proxy) Serve(ctx context.Context, ln, adminLn net.Listener, drain time.Duration) error {
	admin := http.NewServeMux()
	admin.Handle("GET /metrics", p.report.metricsHandler())
	admin.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	// No Read/WriteTimeout on the proxy: they would cap the length of a transfer.
	proxySrv := &http.Server{Handler: p, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
	adminSrv := &http.Server{Handler: admin, ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 30 * time.Second}

	failed := make(chan error, 2)
	serve := func(name string, srv *http.Server, l net.Listener) {
		if err := srv.Serve(l); !errors.Is(err, http.ErrServerClosed) {
			failed <- fmt.Errorf("egress: %s listener: %w", name, err)
		}
	}
	go serve("proxy", proxySrv, limitedListener{Listener: ln, limit: p.limit, rejected: func(ip string) {
		p.report.record(ctx, event{decision: decisionOverloaded, client: ip})
	}})
	go serve("admin", adminSrv, adminLn)

	var result error
	select {
	case <-ctx.Done():
	case result = <-failed:
	}

	drainCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), drain)
	defer cancel()
	if err := proxySrv.Shutdown(drainCtx); err != nil {
		_ = proxySrv.Close() // out of time: cut plain HTTP transfers
	}
	stopAbort := context.AfterFunc(drainCtx, p.abort)
	p.tunnels.Wait()
	stopAbort()
	p.abort()
	_ = adminSrv.Close() // last, so the drain stays observable
	return result
}

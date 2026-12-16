package egress

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

// startServe runs the proxy the way the binary does and opens one tunnel to a
// raw TCP upstream. The destination is an IP literal, so no TLS is expected.
func startServe(t *testing.T, idle, drain time.Duration) (client, upstream net.Conn, stop context.CancelFunc, served <-chan error) {
	t.Helper()
	p, _ := newTestProxy(t, ModeObserve)
	p.tunnelIdle = idle
	listen := func() net.Listener {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		return ln
	}
	dest, ln, admin := listen(), listen(), listen()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.Serve(ctx, ln, admin, drain) }()

	client, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("dial proxy: %v", err)
	}
	if _, err := fmt.Fprintf(client, "CONNECT 127.0.0.1:%s HTTP/1.1\r\nHost: x\r\n\r\n", portOf(t, dest.Addr().String())); err != nil {
		t.Fatalf("connect: %v", err)
	}
	if upstream, err = dest.Accept(); err != nil {
		t.Fatalf("accept: %v", err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(client), nil)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("connect response: %v %v", resp, err)
	}
	for _, c := range []net.Conn{client, upstream} {
		_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	}
	t.Cleanup(func() { cancel(); _ = client.Close(); _ = upstream.Close(); _ = dest.Close() })
	return client, upstream, cancel, done
}

// In a long transfer one side says nothing: the client during a download, the
// destination during an upload. Neither may be cut while bytes still flow.
func TestTunnel_OneWayTrafficKeepsItOpen(t *testing.T) {
	const idle = 300 * time.Millisecond
	for _, upload := range []bool{false, true} {
		t.Run(fmt.Sprintf("upload=%v", upload), func(t *testing.T) {
			client, upstream, _, _ := startServe(t, idle, time.Second)
			from, to := upstream, client
			if upload {
				from, to = client, upstream
			}
			go func() {
				for range 20 { // four idle windows in total
					_, _ = from.Write([]byte("x"))
					time.Sleep(idle / 5)
				}
				_ = from.(*net.TCPConn).CloseWrite()
			}()
			got, err := io.ReadAll(to)
			if err != nil || len(got) != 20 {
				t.Fatalf("received %d bytes (%v), want 20", len(got), err)
			}
			// The silent side must still be able to answer, as after an upload.
			_, _ = to.Write([]byte("done"))
			_ = to.(*net.TCPConn).CloseWrite()
			if got, err := io.ReadAll(from); err != nil || string(got) != "done" {
				t.Fatalf("reply = %q, %v", got, err)
			}
		})
	}
}

func TestTunnel_ClosesWhenIdle(t *testing.T) {
	client, _, _, _ := startServe(t, 100*time.Millisecond, time.Second)
	start := time.Now()
	_, _ = client.Read(make([]byte, 1))
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("idle tunnel stayed open for %s", d)
	}
}

func TestTunnel_HalfCloseKeepsTheOtherDirection(t *testing.T) {
	client, upstream, _, _ := startServe(t, 5*time.Second, time.Second)
	_, _ = client.Write([]byte("request"))
	if err := client.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatalf("half-close: %v", err)
	}
	if got, err := io.ReadAll(upstream); err != nil || string(got) != "request" {
		t.Fatalf("upstream got %q, %v", got, err)
	}
	_, _ = upstream.Write([]byte("response"))
	_ = upstream.Close()
	if got, err := io.ReadAll(client); err != nil || string(got) != "response" {
		t.Fatalf("client got %q, %v", got, err)
	}
}

func TestServe_DrainsOpenTunnels(t *testing.T) {
	client, upstream, stop, served := startServe(t, 5*time.Second, 5*time.Second)
	stop()
	time.Sleep(100 * time.Millisecond)
	select {
	case err := <-served:
		t.Fatalf("Serve returned with a tunnel open: %v", err)
	default:
	}
	_, _ = upstream.Write([]byte("tail"))
	_ = upstream.Close()
	if got, err := io.ReadAll(client); err != nil || string(got) != "tail" {
		t.Fatalf("client got %q, %v", got, err)
	}
	_ = client.Close()
	if err := <-served; err != nil {
		t.Fatalf("serve: %v", err)
	}
}

func TestServe_CutsTunnelsWhenDrainExpires(t *testing.T) {
	_, _, stop, served := startServe(t, time.Minute, 100*time.Millisecond)
	stop()
	select {
	case err := <-served:
		if err != nil {
			t.Fatalf("serve: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after the drain budget")
	}
}

// Connections that never send a request must count too, or a job could hold
// thousands of them without ever reaching the HTTP handler.
func TestServe_LimitsSilentConnections(t *testing.T) {
	p, logs := newTestProxy(t, ModeEnforce)
	p.limit = newLimiter(100, 3)
	var lns [2]net.Listener
	for i := range lns {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		lns[i] = ln
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.Serve(ctx, lns[0], lns[1], time.Second) }()
	defer func() { cancel(); <-done }()

	dial := func() net.Conn {
		c, err := net.Dial("tcp", lns[0].Addr().String())
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c
	}
	closedByProxy := func(c net.Conn) bool {
		_ = c.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
		_, err := c.Read(make([]byte, 1))
		return !errors.Is(err, os.ErrDeadlineExceeded)
	}
	silent := []net.Conn{dial(), dial(), dial()}
	for i, c := range silent {
		if closedByProxy(c) {
			t.Fatalf("connection %d is within the cap but was closed", i)
		}
	}
	if !closedByProxy(dial()) {
		t.Fatal("a connection over the cap stayed open")
	}
	if got := testutil.ToFloat64(p.report.requests.WithLabelValues(string(decisionOverloaded))); got != 1 {
		t.Fatalf("overloaded count = %v, want 1", got)
	}
	if s := logs.String(); !containsAll(s, "decision=overloaded", "client=127.0.0.1") {
		t.Fatalf("the client was not logged: %s", s)
	}
	_ = silent[0].Close()
	time.Sleep(100 * time.Millisecond)
	if closedByProxy(dial()) {
		t.Fatal("closing a connection must free its slot")
	}
}

package egress

import (
	"bufio"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		if !strings.Contains(s, sub) {
			return false
		}
	}
	return true
}

// trickle writes one byte per call, so the hello arrives in many TCP segments.
type trickle struct{ net.Conn }

func (c trickle) Write(p []byte) (int, error) {
	for i := range p {
		if _, err := c.Conn.Write(p[i : i+1]); err != nil {
			return i, err
		}
	}
	return len(p), nil
}

// One server, many names: CONNECT to a listed host must not be a way to reach an
// unlisted one that shares its address.
func TestProxy_ChecksTLSServerName(t *testing.T) {
	tests := []struct {
		name     string
		mode     Mode
		connect  string
		sni      string
		slow     bool
		hidden   string // real name, sent encrypted (ECH) behind sni
		wantPass bool
		decision decision // recorded after "allowed"; empty = none
	}{
		{name: "same name", mode: ModeEnforce, connect: "a.example.com", sni: "a.example.com", wantPass: true},
		{name: "same name, different case", mode: ModeEnforce, connect: "a.example.com", sni: "A.Example.com", wantPass: true},
		{name: "same name, fragmented hello", mode: ModeEnforce, connect: "a.example.com", sni: "a.example.com", slow: true, wantPass: true},
		{name: "another listed name", mode: ModeEnforce, connect: "a.example.com", sni: "b.example.com", wantPass: true},
		{name: "unlisted name", mode: ModeEnforce, connect: "a.example.com", sni: "evil.example.net", decision: decisionNameMismatch},
		{name: "no name", mode: ModeEnforce, connect: "a.example.com", sni: "", decision: decisionNameMismatch},
		{name: "unlisted name, observing", mode: ModeObserve, connect: "a.example.com", sni: "evil.example.net", wantPass: true, decision: decisionNameMismatch},
		{name: "hidden name behind a listed one", mode: ModeEnforce, connect: "a.example.com", sni: "b.example.com", hidden: "evil.example.net", decision: decisionEncryptedName},
		{name: "hidden name behind a listed one, observing", mode: ModeObserve, connect: "a.example.com", sni: "b.example.com", hidden: "evil.example.net", wantPass: true, decision: decisionEncryptedName},
		{name: "hidden name, destination listed by IP", mode: ModeEnforce, connect: "127.0.0.1", sni: "b.example.com", hidden: "evil.example.net", wantPass: true},
		{name: "destination listed by IP", mode: ModeEnforce, connect: "127.0.0.1", sni: "anything.example.net", wantPass: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reached := make(chan string, 1)
			echKey, echConfigs := newECHKey(t, tt.sni)
			upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reached <- r.TLS.ServerName
				_, _ = io.WriteString(w, "hello")
			}))
			upstream.TLS = &tls.Config{EncryptedClientHelloKeys: []tls.EncryptedClientHelloKey{echKey}} //nolint:gosec // test server
			upstream.StartTLS()
			defer upstream.Close()
			port := portOf(t, upstream.Listener.Addr().String())
			p, logs := newTestProxy(t, tt.mode, "a.example.com:"+port, "b.example.com:"+port, "127.0.0.1:"+port)
			front := httptest.NewServer(p)
			defer front.Close()

			raw := openTunnel(t, front, tt.connect+":"+port)
			var conn net.Conn = raw
			if tt.slow {
				conn = trickle{raw}
			}
			cfg := &tls.Config{ServerName: tt.sni, InsecureSkipVerify: true} //nolint:gosec // test client
			wantName := strings.ToLower(tt.sni)
			if tt.hidden != "" {
				cfg.ServerName, cfg.EncryptedClientHelloConfigList = tt.hidden, echConfigs
				cfg.MinVersion = tls.VersionTLS13
				wantName = tt.hidden
			}
			tlsConn := tls.Client(conn, cfg)
			err := tlsConn.Handshake()
			if err == nil {
				_, err = io.WriteString(tlsConn, "GET / HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n")
			}
			if tt.wantPass {
				if err != nil {
					t.Fatalf("handshake: %v", err)
				}
				if resp, err := http.ReadResponse(bufio.NewReader(tlsConn), nil); err != nil || resp.StatusCode != http.StatusOK {
					t.Fatalf("response: %v %v", resp, err)
				}
				if got := <-reached; !strings.EqualFold(got, wantName) {
					t.Fatalf("the destination was asked for %q, want %q", got, wantName)
				}
			} else {
				if err == nil || !strings.Contains(err.Error(), "unrecognized name") {
					t.Fatalf("err = %v, want an unrecognized name alert", err)
				}
				select {
				case got := <-reached:
					t.Fatalf("the destination was asked for %q", got)
				default:
				}
			}
			for _, d := range []decision{decisionNameMismatch, decisionNotTLS, decisionEncryptedName} {
				want := 0.0
				if d == tt.decision {
					want = 1
				}
				if got := testutil.ToFloat64(p.report.requests.WithLabelValues(string(d))); got != want {
					t.Errorf("%s count = %v, want %v", d, got, want)
				}
			}
			if tt.decision != "" && tt.sni != "" && !containsAll(logs.String(), "host=a.example.com", "sni="+tt.sni) {
				t.Errorf("the log must name both hosts: %s", logs)
			}
		})
	}
}

// newECHKey builds a server key and the matching client config list, as a shared
// provider would publish in DNS (ECHConfigList, RFC 9849 section 4).
func newECHKey(t *testing.T, publicName string) (tls.EncryptedClientHelloKey, []byte) {
	t.Helper()
	if publicName == "" {
		publicName = "unused.example.com"
	}
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("ech key: %v", err)
	}
	be := binary.BigEndian
	pub := key.PublicKey().Bytes()
	body := []byte{1}                    // config_id
	body = be.AppendUint16(body, 0x0020) // DHKEM(X25519, HKDF-SHA256)
	body = be.AppendUint16(body, uint16(len(pub)))
	body = append(body, pub...)
	body = append(body, 0, 4, 0, 1, 0, 1)         // one suite: HKDF-SHA256, AES-128-GCM
	body = append(body, 0, byte(len(publicName))) // maximum_name_length, public_name
	body = append(body, publicName...)
	body = append(body, 0, 0) // no extensions
	config := be.AppendUint16(nil, extEncryptedClientHello)
	config = be.AppendUint16(config, uint16(len(body)))
	config = append(config, body...)
	list := append(be.AppendUint16(nil, uint16(len(config))), config...)
	return tls.EncryptedClientHelloKey{Config: config, PrivateKey: key.Bytes()}, list
}

func openTunnel(t *testing.T, front *httptest.Server, dest string) net.Conn {
	t.Helper()
	c, err := net.Dial("tcp", front.Listener.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	_, _ = fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: x\r\n\r\n", dest)
	if resp, err := http.ReadResponse(bufio.NewReader(c), nil); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("connect: %v %v", resp, err)
	}
	return c
}

func TestProxy_TunnelWithoutTLS(t *testing.T) {
	tests := []struct {
		name      string
		mode      Mode
		send      string
		wantReply bool
		wantCount float64
	}{
		{"plain data refused", ModeEnforce, "GET / HTTP/1.1\r\nHost: evil.example.net\r\n\r\n", false, 1},
		{"short data refused", ModeEnforce, "x", false, 1},
		{"silence refused", ModeEnforce, "", false, 0},
		{"plain data observed", ModeObserve, "ping", true, 1},
		{"server speaks first, observed", ModeObserve, "", true, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dest, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatalf("listen: %v", err)
			}
			defer func() { _ = dest.Close() }()
			received := make(chan string, 1)
			go func() {
				c, err := dest.Accept()
				if err != nil {
					return
				}
				defer func() { _ = c.Close() }()
				_, _ = io.WriteString(c, "banner")
				buf := make([]byte, len(tt.send))
				n, _ := io.ReadFull(c, buf)
				received <- string(buf[:n])
			}()
			port := portOf(t, dest.Addr().String())
			p, _ := newTestProxy(t, tt.mode, "a.example.com:"+port)
			p.helloWait = 200 * time.Millisecond
			front := httptest.NewServer(p)
			defer front.Close()

			c := openTunnel(t, front, "a.example.com:"+port)
			_, _ = io.WriteString(c, tt.send)
			reply, err := io.ReadAll(c)
			if errors.Is(err, net.ErrClosed) {
				t.Fatalf("read: %v", err)
			}
			if got := string(reply) == "banner"; got != tt.wantReply {
				t.Fatalf("reply = %q, want relayed = %v", reply, tt.wantReply)
			}
			wantReceived := ""
			if tt.wantReply {
				wantReceived = tt.send
			}
			if got := <-received; got != wantReceived {
				t.Fatalf("destination received %q, want %q", got, wantReceived)
			}
			if got := testutil.ToFloat64(p.report.requests.WithLabelValues(string(decisionNotTLS))); got != tt.wantCount {
				t.Fatalf("not_tls count = %v, want %v", got, tt.wantCount)
			}
		})
	}
}

func TestProxy_PlainHTTPUsesTheCheckedHost(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, r.Host)
	}))
	defer upstream.Close()
	dest := "a.example.com:" + portOf(t, upstream.Listener.Addr().String())
	p, _ := newTestProxy(t, ModeEnforce, dest)
	req := httptest.NewRequest(http.MethodGet, "http://"+dest+"/", nil)
	req.Host = "evil.example.net"
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, req)
	if rec.Body.String() != dest {
		t.Fatalf("destination saw Host %q, want %q", rec.Body, dest)
	}
}

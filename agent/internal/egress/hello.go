package egress

import (
	"bytes"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"slices"
	"time"
)

// extEncryptedClientHello is the ECH extension (RFC 9849). It can hold a second,
// hidden server name that the provider follows instead of the visible one.
const extEncryptedClientHello uint16 = 0xfe0d

var errHelloRead = errors.New("egress: client hello read")

// clientHello is what a client sent first on a tunnel.
type clientHello struct {
	isTLS      bool
	serverName string
	hasECH     bool   // carries an Encrypted ClientHello extension
	consumed   []byte // every byte read, to be replayed to the destination
}

// readClientHello reads up to and including the TLS ClientHello, if that is what
// the client sends. Nothing is decrypted: the hello travels in clear text.
// crypto/tls does the parsing, so fragmented and oversized hellos are handled
// and bounded there.
func readClientHello(r io.Reader) clientHello {
	var buf bytes.Buffer
	var hello clientHello
	// The handshake always fails, by design: either the callback stops it once
	// the hello is parsed, or the input wasn't a valid hello.
	_ = tls.Server(readOnlyConn{r: io.TeeReader(r, &buf)}, &tls.Config{
		GetConfigForClient: func(info *tls.ClientHelloInfo) (*tls.Config, error) {
			hello.isTLS, hello.serverName = true, info.ServerName
			hello.hasECH = slices.Contains(info.Extensions, extEncryptedClientHello)
			return nil, errHelloRead
		},
	}).Handshake()
	hello.consumed = buf.Bytes()
	return hello
}

// readOnlyConn feeds crypto/tls and swallows the alert it writes on failure.
// Deadlines are set on the real connection by the caller.
type readOnlyConn struct{ r io.Reader }

func (c readOnlyConn) Read(p []byte) (int, error)     { return c.r.Read(p) }
func (readOnlyConn) Write(p []byte) (int, error)      { return len(p), nil }
func (readOnlyConn) Close() error                     { return nil }
func (readOnlyConn) LocalAddr() net.Addr              { return nil }
func (readOnlyConn) RemoteAddr() net.Addr             { return nil }
func (readOnlyConn) SetDeadline(time.Time) error      { return nil }
func (readOnlyConn) SetReadDeadline(time.Time) error  { return nil }
func (readOnlyConn) SetWriteDeadline(time.Time) error { return nil }

// tlsUnrecognizedName is a fatal unrecognized_name alert, so the client reports
// a name problem instead of a dropped connection.
var tlsUnrecognizedName = []byte{0x15, 0x03, 0x01, 0x00, 0x02, 0x02, 0x70}

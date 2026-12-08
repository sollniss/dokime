// This file contains the server of a fake upstream and the transports that
// connect to it on an in-process network.

package httpenv

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sollniss/dokime/ext"
)

// fakeServer is the server of a fake upstream and the transports that
// connect to it.
type fakeServer struct {
	// h1 is the transport for the requests that need HTTP/1.1. Without HTTP/2,
	// h1 is nil.
	main, h1 *http.Transport
}

// newFakeServer creates and starts the server of a fake upstream on an
// endpoint of the network of the session tree. The cleanup of the test closes
// the server. The contexts of the handlers derive from base, so they end with
// the session of the top-level test.
func newFakeServer(
	base context.Context, t testing.TB, n ext.Network, ep ext.Endpoint, handler http.Handler, fakes fakeUpstreamConfig,
) *fakeServer {
	// The clients keep no TLS sessions, so the server sends no session
	// tickets. A ticket takes time and crypto randomness after the handshake.
	//
	// The transport of Go uses HTTP/1.1 for a WebSocket upgrade, so a server
	// that offers only HTTP/2 rejects that request in the TLS handshake.
	serverTLS := &tls.Config{
		GetCertificate:         ext.GetTestCertificate,
		SessionTicketsDisabled: true,
		NextProtos:             []string{"h2", alpnHTTP1},
	}
	if fakes.noHTTP2 {
		serverTLS.NextProtos = []string{alpnHTTP1}
	}
	srv := newInProcessServer(t, ep, handler)
	srv.Config.BaseContext = func(net.Listener) context.Context { return base }
	srv.Start()
	main := srv.Client().Transport.(*http.Transport) //nolint:errcheck // Start sets an *http.Transport.
	withClientDefaults(main)
	// The client checks the certificate for the host of the request, as a
	// real client does. The server gives a certificate for each host.
	main.TLSClientConfig = &tls.Config{RootCAs: ext.TestCertPool(), MinVersion: tls.VersionTLS12}
	main.ForceAttemptHTTP2 = !fakes.noHTTP2
	main.DialContext = ep.Dial
	// The endpoint tracks the connection below TLS, so the TLS connection
	// writes its close_notify alert before the tracker counts the connection
	// as closed. The transport adds "h2" to its TLS settings on the first
	// request, so the dial reads the settings at each call.
	main.DialTLSContext = tlsDialer(
		ep, serverTLS, main.TLSHandshakeTimeout, func() *tls.Config { return main.TLSClientConfig },
	)
	n.TrackIdle(main)
	core := &fakeServer{main: main}
	if !fakes.noHTTP2 {
		h1 := http1Transport(main)
		h1.DialTLSContext = tlsDialer(
			ep, serverTLS, h1.TLSHandshakeTimeout, func() *tls.Config { return h1.TLSClientConfig },
		)
		core.h1 = h1
		t.Cleanup(core.h1.CloseIdleConnections)
		n.TrackIdle(core.h1)
	}
	return core
}

// withClientDefaults gives a transport the limits and timeouts of
// [http.DefaultTransport], the transport of most applications. For example,
// a request with "Expect: 100-continue" waits up to 1 second for the
// server before it sends the body.
func withClientDefaults(tr *http.Transport) {
	def, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		// A test replaced the default transport. These are the values of
		// net/http.
		def = &http.Transport{
			MaxIdleConns:          100,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: time.Second,
		}
	}
	tr.MaxIdleConns = def.MaxIdleConns
	tr.IdleConnTimeout = def.IdleConnTimeout
	tr.TLSHandshakeTimeout = def.TLSHandshakeTimeout
	tr.ExpectContinueTimeout = def.ExpectContinueTimeout
}

// tlsDialer returns the TLS dial function of a transport to the endpoint. The
// client checks the certificate for the host of the address. The handshake
// has a timeout, as the handshake of a transport without a dial function
// has.
func tlsDialer(
	ep ext.Endpoint, server *tls.Config, timeout time.Duration, client func() *tls.Config,
) func(ctx context.Context, network, address string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		c, err := ep.DialTLS(ctx, network, address, server)
		if err != nil {
			return nil, err
		}
		cfg := client().Clone()
		if host, _, splitErr := net.SplitHostPort(address); splitErr == nil {
			cfg.ServerName = host
		}
		tc := tls.Client(c, cfg)
		if hsErr := handshake(ctx, tc, timeout); hsErr != nil {
			_ = c.Close()
			return nil, hsErr
		}
		return tc, nil
	}
}

// handshake runs the TLS handshake. If it takes longer than the timeout, it
// fails with the error of net/http.
func handshake(ctx context.Context, tc *tls.Conn, timeout time.Duration) error {
	if timeout <= 0 {
		return tc.HandshakeContext(ctx)
	}
	hsCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	err := tc.HandshakeContext(hsCtx)
	if err != nil && ctx.Err() == nil && errors.Is(hsCtx.Err(), context.DeadlineExceeded) {
		return tlsHandshakeTimeoutError{}
	}
	return err
}

// tlsHandshakeTimeoutError is the error of net/http for a TLS handshake that
// took too long.
type tlsHandshakeTimeoutError struct{}

func (tlsHandshakeTimeoutError) Timeout() bool   { return true }
func (tlsHandshakeTimeoutError) Temporary() bool { return true }
func (tlsHandshakeTimeoutError) Error() string   { return "net/http: TLS handshake timeout" }

func (core *fakeServer) transportFor(r *http.Request) http.RoundTripper {
	if core.h1 != nil && isWebSocketUpgrade(r) {
		return core.h1
	}
	return core.main
}

// http1Transport returns a copy of a transport that uses only HTTP/1.1. The TLS
// dial of the original transport offers HTTP/2 for each connection, so the copy
// starts TLS itself on the connection under the TLS dial.
func http1Transport(main *http.Transport) *http.Transport {
	cfg := main.TLSClientConfig.Clone()
	cfg.NextProtos = []string{alpnHTTP1}
	dialTLS := main.DialTLSContext
	tr := main.Clone()
	tr.ForceAttemptHTTP2 = false
	tr.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	tr.TLSClientConfig = cfg
	if dialTLS == nil {
		return tr
	}
	tr.DialTLSContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := dialTLS(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		// This connection did not start its handshake yet, so the
		// connection under it is free for a new TLS client.
		if tc, ok := c.(*tls.Conn); ok {
			return tls.Client(tc.NetConn(), cfg), nil
		}
		return c, nil
	}
	return tr
}

func isWebSocketUpgrade(r *http.Request) bool {
	return isUpgrade(r) && strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
}

// isUpgrade reports whether the request asks for an upgrade to any protocol.
func isUpgrade(r *http.Request) bool {
	if r.Header.Get("Upgrade") == "" {
		return false
	}
	for token := range strings.SplitSeq(r.Header.Get("Connection"), ",") {
		if strings.EqualFold(strings.TrimSpace(token), "upgrade") {
			return true
		}
	}
	return false
}

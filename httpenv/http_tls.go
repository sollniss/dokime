// This file contains the TLS of the app server for [WithTLS].

package httpenv

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"

	"github.com/sollniss/dokime/ext"
)

// alpnHTTP1 is the ALPN protocol name of HTTP/1.1.
const alpnHTTP1 = "http/1.1"

// configureServerTLS prepares the server of the app for [WithTLS], before the
// server starts.
//
// The test client keeps no TLS sessions, so the server sends no session
// tickets. A ticket takes time and crypto randomness after the handshake.
//
// Without Certificates, the server gets each certificate from GetCertificate,
// also for a client that dials an IP address and sends no name. In a bubble,
// httptest starts TLS and fills an empty Certificates with its own
// certificate, so the bubble server keeps the test certificate there.
func configureServerTLS(srv *httptest.Server, http2, bubble bool) {
	srv.TLS = &tls.Config{
		GetCertificate:         ext.GetTestCertificate,
		SessionTicketsDisabled: true,
		NextProtos:             []string{alpnHTTP1},
	}
	if bubble {
		srv.TLS.Certificates = []tls.Certificate{ext.TestCertificate()}
	}
	if http2 {
		// A WebSocket upgrade needs HTTP/1.1.
		srv.TLS.NextProtos = []string{"h2", alpnHTTP1}
		srv.EnableHTTP2 = true
	}
}

// startTLS starts a server from configureServerTLS, as [httptest.Server.StartTLS]
// does. StartTLS parses the RSA key of httptest for each server, also if the
// server has its own certificate. That takes about 0.2 ms and 20 KB for each
// test. The client of startTLS trusts only the certificate of dokime.
func startTLS(srv *httptest.Server) {
	addr := srv.Listener.Addr().String()
	srv.Listener = tls.NewListener(srv.Listener, srv.TLS)
	srv.Start()
	srv.URL = "https://" + addr
	tr := srv.Client().Transport.(*http.Transport) //nolint:errcheck // Start sets an *http.Transport.
	tr.TLSClientConfig = &tls.Config{RootCAs: testCertPool()}
	tr.ForceAttemptHTTP2 = srv.EnableHTTP2
	// Start sends the requests for example.com on port 80 to the server.
	// StartTLS sends the requests for example.com on port 443 to the server.
	var dialer net.Dialer
	tr.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if address == "example.com:443" || strings.HasSuffix(address, ".example.com:443") {
			address = addr
		}
		return dialer.DialContext(ctx, network, address)
	}
}

// testCertPool holds the certificate of the TLS servers of dokime.
//
//nolint:gochecknoglobals // A pool of a constant certificate.
var testCertPool = sync.OnceValue(ext.TestCertPool)

// configureClientTLS prepares the test client of the app for [WithTLS], after
// the server started.
//
// With HTTP/2, an upgrade request goes through a second transport with
// HTTP/1.1, because HTTP/2 has no upgrade. The transport of Go uses HTTP/1.1 on
// its own only for a WebSocket upgrade.
func configureClientTLS(app *httpAppBase, bubble bool, tracker *transportTracker) {
	base := app.client.Transport.(*http.Transport) //nolint:errcheck // httptest uses an *http.Transport.
	if bubble {
		// The in-process network of httptest sets the URL for plain HTTP.
		app.server.URL = "https://example.com"
	}
	if base.ForceAttemptHTTP2 {
		h1 := http1Transport(base)
		tracker.idle(h1)
		app.client.Transport = upgradeSplit{main: base, h1: h1}
	}
}

// upgradeSplit sends an upgrade request through the HTTP/1.1 transport and
// every other request through the main transport.
type upgradeSplit struct {
	main, h1 *http.Transport
}

func (u upgradeSplit) RoundTrip(r *http.Request) (*http.Response, error) {
	if isUpgrade(r) {
		return u.h1.RoundTrip(r)
	}
	return u.main.RoundTrip(r)
}

// CloseIdleConnections closes the idle connections of both transports.
func (u upgradeSplit) CloseIdleConnections() {
	u.main.CloseIdleConnections()
	u.h1.CloseIdleConnections()
}

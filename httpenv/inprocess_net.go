// This file contains the server of [WithInProcessTransport] outside a
// bubble. The in-process network of [httptest.NewTestServer] needs a TLS
// setup, so this server starts faster.

package httpenv

import (
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"testing"

	"github.com/sollniss/dokime/ext"
)

// newInProcessServer creates the server of an app on the in-process
// listener ln, with the behavior of [httptest.NewTestServer]. It does not start
// the server.
func newInProcessServer(t testing.TB, ln net.Listener, handler http.Handler) *httptest.Server {
	cfg := &http.Server{Handler: panicReporter{t: t, h: handler}} //nolint:gosec // httptest sets no timeouts either.
	// NewUnstartedServer opens a loopback listener at once.
	srv := &httptest.Server{
		Listener: ln,
		Config:   cfg,
	}
	t.Cleanup(srv.Close)
	return srv
}

// startInProcessServer starts a server from newInProcessServer. Its client
// connects through the in-process listener for each address.
func startInProcessServer(srv *httptest.Server, withTLS bool) {
	ep := srv.Listener.(ext.Endpoint) //nolint:errcheck // newHTTPApp gives an endpoint.
	if withTLS {
		startTLS(srv)
	} else {
		srv.Start()
	}
	srv.Client().Transport.(*http.Transport).DialContext = ep.Dial //nolint:errcheck // Start sets an *http.Transport.
}

// panicReporter fails the test for a panic in the handler, with the text of
// [httptest.NewTestServer]. [http.ErrAbortHandler] then stops the handler, so
// the server logs nothing.
type panicReporter struct {
	t testing.TB
	h http.Handler
}

func (p panicReporter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	defer func() {
		if err := recover(); err != nil {
			if err != http.ErrAbortHandler { //nolint:errorlint // panicReporter compares the panic value directly, as http.Server does.
				const size = 64 << 10
				buf := make([]byte, size)
				buf = buf[:runtime.Stack(buf, false)]
				p.t.Errorf("httptest: panic in server handler: %v\n%s", err, buf)
			}
			panic(http.ErrAbortHandler)
		}
	}()
	if p.h != nil {
		p.h.ServeHTTP(w, r)
	} else {
		w.WriteHeader(http.StatusInternalServerError)
	}
}

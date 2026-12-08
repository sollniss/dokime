package httpenv

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/ext"
)

// serverAtTimeout is the time that an app of [ServerAt] waits for the server
// to accept connections.
const serverAtTimeout = 10 * time.Second

// ServerAt returns a handler for the HTTP server of an application that
// serves HTTP itself, at the base URL. Use it for an application that has no
// [http.Handler] to give to dokime. [NewApp] accepts it. The factory of an
// environment can also return it:
//
//	env, err := httpenv.New(func(t *testing.T, c *dokime.FactoryContext) http.Handler {
//		addr := httpenv.FreeAddr()
//		srv := myapp.New(myapp.Config{Listen: addr, DBDriver: "dokime"})
//		go srv.Run()
//		t.Cleanup(srv.Stop)
//		return httpenv.ServerAt("http://" + addr)
//	}, sqlstore.WithDB(db))
//
// The app does not serve the handler. It sends the requests of the test to
// the URL, and it waits up to 10 seconds until the server accepts
// connections. The server can also run in another process.
//
// dokime does not see the inside of the server of the application. dokime
// controls only the client of the test. So the requests have no session
// header. The handlers of the application get no session in their context.
// Without the session, dokime finds the test that runs now:
//
//   - The driver of sqlstore.RegisterDriver, [dokime.WithGlobal], and
//     [dokime.WithLogOutput] use the test that runs now. So the tests must not
//     call t.Parallel.
//   - The application can send its calls through the transport of the
//     session, for example with WithGlobal. Then the fake upstreams, their
//     assertions and rules, and network faults work.
//   - A response has no span, so [ResponseBase.Span] and [ResponseBase.Calls]
//     fail the test. Check the calls of the session instead.
//   - [WithTLS], [WithInProcessTransport], [WithDetachedServerContext], and a
//     bubble change the server of dokime, so they fail the test.
//
// The handler of ServerAt forwards a request to the URL, so
// [AppOf.Handler] works as a proxy.
func ServerAt(baseURL string) http.Handler {
	at := &serverAt{url: strings.TrimSuffix(baseURL, "/")}
	u, err := url.Parse(at.url)
	switch {
	case err != nil:
		at.err = err
	case defaultPorts[u.Scheme] == "":
		at.err = fmt.Errorf("the URL %q must start with http:// or https://", baseURL)
	case u.Host == "":
		at.err = fmt.Errorf("the URL %q has no host", baseURL)
	default:
		at.host = u.Host
		if u.Port() == "" {
			at.host = net.JoinHostPort(u.Hostname(), defaultPorts[u.Scheme])
		}
		at.proxy = httputil.NewSingleHostReverseProxy(u)
	}
	return at
}

// defaultPorts are the ports of the URL schemes of [ServerAt].
//
//nolint:gochecknoglobals // A constant table.
var defaultPorts = map[string]string{schemeHTTP: "80", schemeHTTPS: "443"}

// FreeAddr returns a loopback address with a free TCP port, for example
// "127.0.0.1:41234", for the server of an application with [ServerAt].
// Another process can take the port before the application listens on it.
// If no port is free, FreeAddr panics.
func FreeAddr() string {
	var lc net.ListenConfig
	l, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		panic(fmt.Sprintf("httpenv: FreeAddr: %v", err))
	}
	defer l.Close()
	return l.Addr().String()
}

// serverAt is the handler of [ServerAt].
type serverAt struct {
	url string
	// host is the host and the port of the server.
	host  string
	err   error
	proxy http.Handler
}

func (at *serverAt) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if at.err != nil {
		http.Error(w, "httpenv: ServerAt: "+at.err.Error(), http.StatusBadGateway)
		return
	}
	at.proxy.ServeHTTP(w, r)
}

// newServerAtApp creates the app of a [ServerAt] handler. It sends the
// requests to the server of the application with a client of its own.
func newServerAtApp(s *dokime.Core, at *serverAt, cfg *AppConfig, jar http.CookieJar) *httpAppBase {
	r := s.Reporter()
	r.Helper()
	switch {
	case at.err != nil:
		r.Fatalf("httpenv: ServerAt: %s", at.err.Error())
	case s.InBubble():
		r.Fatalf("httpenv: ServerAt needs a real network, so it does not work in a synctest bubble")
	case cfg.tls, cfg.inProcess, cfg.detachedServerContext:
		r.Fatalf("httpenv: ServerAt: WithTLS, WithInProcessTransport, and WithDetachedServerContext " +
			"do not work, because the application serves HTTP itself")
	}
	if err := waitForServer(s.Context(), at.host); err != nil {
		r.Fatalf("httpenv: ServerAt: the server at %s does not accept connections: %s", at.url, err.Error())
	}
	app := &httpAppBase{
		url:             at.url,
		handler:         at,
		hooks:           cfg.hooks,
		defaultOpts:     cfg.defaultOpts,
		failureRenderer: cfg.failureRenderer,
		s:               s,
		// Only a server of dokime removes the session header. Without this
		// setting, the application sees the header.
		noSessionHeader: true,
	}
	inTree := s.ID() != ""
	if inTree {
		egressOf(s).adoptRenderer(cfg.failureRenderer)
	}
	tr := http.DefaultTransport.(*http.Transport).Clone() //nolint:errcheck,forcetypeassert // The default transport of Go.
	if inTree {
		(&transportTracker{n: ext.NetworkFor(s)}).track(tr)
	}
	app.client = &http.Client{Transport: tr, Jar: jar}
	app.client.CheckRedirect = checkRedirect(nil)
	noHeader := *cfg
	noHeader.noSessionHeader = true
	wrapClientTransport(app, &noHeader, &connSessions{})
	return app
}

// waitForServer waits until host accepts a TCP connection, for up to
// [serverAtTimeout].
func waitForServer(ctx context.Context, host string) error {
	ctx, cancel := context.WithTimeout(ctx, serverAtTimeout)
	defer cancel()
	var d net.Dialer
	for {
		c, err := d.DialContext(ctx, "tcp", host)
		if err == nil {
			return c.Close()
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(10 * time.Millisecond): //nolint:mnd // A short poll interval.
		}
	}
}

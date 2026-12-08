package httpexpect

import (
	"bytes"
	"io"
	"net/http"
	"testing"

	"github.com/gavv/httpexpect/v2"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
)

// App embeds [httpenv.App] and adds an [*httpexpect.Expect] for the
// [*testing.T] of the current test. Keep App as a value in a session, so each
// sub-session and each [dokime.SessionBase.Concurrent] worker gets its own Expect.
type App struct {
	httpenv.App

	expect *httpexpect.Expect
}

// NewApp creates an [App] around ha. Call NewApp in the factory of a custom
// session.
func NewApp(ha httpenv.App) App {
	return App{App: ha}
}

// Bind implements [dokime.Binder]. It binds the embedded [httpenv.App] to the
// session and creates a new Expect for the test of the session.
func (a *App) Bind(t *testing.T, c *dokime.FactoryContext) {
	a.App.Bind(t, c)
	a.expect = NewExpect(t, c, a.App)
}

// Transport contains the methods that [NewExpect] needs. [httpenv.App] and
// each [httpenv.AppOf] type implement Transport.
type Transport interface {
	Client() *http.Client
	BaseURL() string
}

// NewExpect creates a new [*httpexpect.Expect] from t, the session of c, and
// the HTTP client and the base URL of the given [Transport]. Each request of
// the Expect has the context of the session, so the application gets the
// session of the test. Tests in a bubble need no more configuration. If your
// own type wraps a [httpenv.AppOf], call NewExpect in the [dokime.Binder] hook
// of that type. Keep the type as a value in the session, as for [App].
func NewExpect(t *testing.T, c *dokime.FactoryContext, app Transport) *httpexpect.Expect {
	return httpexpect.WithConfig(httpexpect.Config{
		TestName: t.Name(),
		BaseURL:  app.BaseURL(),
		Client:   bufferedClient(app.Client()),
		Context:  dokime.CoreOf(c).Context(),
		// This reporter does not call t.FailNow, so Expect works on worker
		// goroutines, for example inside Concurrent.
		Reporter: httpexpect.NewAssertReporter(t),
	})
}

// bufferedClient returns a copy of the client that reads each response body to
// the end and closes it. httpexpect does not close a body that the test did
// not read. Then the network of the session finds an open connection and
// fails the test.
//
// The copy is an [*http.Client], because the redirect options of httpexpect
// work only with an [*http.Client].
func bufferedClient(c *http.Client) *http.Client {
	cc := *c
	next := cc.Transport
	if next == nil {
		next = http.DefaultTransport
	}
	cc.Transport = httpenv.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		resp, err := next.RoundTrip(r)
		// The body of a protocol upgrade is the connection itself.
		if err != nil || resp.StatusCode == http.StatusSwitchingProtocols {
			return resp, err
		}
		data, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			return nil, err
		}
		resp.Body = io.NopCloser(bytes.NewReader(data))
		return resp, nil
	})
	return &cc
}

// HTTPExpect returns the [*httpexpect.Expect] for the [*testing.T] and the base
// URL of the current test.
func (a *App) HTTPExpect() *httpexpect.Expect {
	return a.expect
}

// Session is the per-test handle that each test body of [New] gets.
type Session struct {
	dokime.SessionBase[*Session]

	App App
}

// Environment is the environment type that creates [*Session] values.
type Environment = dokime.EnvironmentOf[*Session]

// New creates an [Environment] with [*Session] as the session type.
func New(
	factory func(t *testing.T, c *dokime.FactoryContext) http.Handler,
	opts ...dokime.EnvironmentOption,
) (*Environment, error) {
	return dokime.NewCustomEnvironment(
		func(t *testing.T, c *dokime.FactoryContext) *Session {
			// SessionBase keeps its zero value. NewCustomEnvironment sets it.
			return &Session{App: NewApp(httpenv.NewApp(c, factory(t, c)))}
		},
		opts...,
	)
}

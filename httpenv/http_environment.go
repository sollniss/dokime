package httpenv

import (
	"net/http"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/ext"
)

// Environment is the HTTP environment. It is a [dokime.EnvironmentOf] with
// test bodies that receive a [*Session].
type Environment = dokime.EnvironmentOf[*Session]

// Session is the session type for HTTP tests. It embeds [dokime.SessionBase]
// and adds the app that wraps the application.
type Session struct {
	dokime.SessionBase[*Session]
	CallsAs[*DefaultResponse]

	// App is the [App] that wraps the application. If [Run] or
	// [RunInBubble] runs without a handler, App is the zero app. The
	// zero app panics when you use it.
	App App
}

// newSession creates the default HTTP session for the given Core
// and binds the app to the new session.
func newSession(core *dokime.Core, app App) *Session {
	if app.server != nil || app.url != "" {
		app.s = core
	}
	return &Session{
		SessionBase: dokime.NewSessionBase[*Session](core),
		s:           ext.NewSessionRef(core),
		App:         app,
	}
}

// Request returns an empty request template, as [AppOf.Request] does.
func (s *Session) Request() Request { return Request{} }

// New creates a new HTTP environment, usually once in TestMain. The factory
// runs for each test and returns the [http.Handler] of the application, which
// the test reaches through [Session.App]. If an option is invalid, New returns
// an error.
func New(
	factory func(t *testing.T, c *dokime.FactoryContext) http.Handler,
	opts ...dokime.EnvironmentOption,
) (*Environment, error) {
	return dokime.NewCustomEnvironment(func(t *testing.T, c *dokime.FactoryContext) *Session {
		// NewCustomEnvironment binds SessionBase, CallsAs, and the app to the
		// session and to each copy.
		var app App
		if factory != nil {
			app = newDefaultApp(newHTTPAppWithOpts(dokime.CoreOf(c), factory(t, c)))
		}
		return &Session{App: app}
	}, opts...)
}

// The compiler checks that these options are [dokime.EnvironmentOption] values.
func _() {
	_ = []dokime.EnvironmentOption{
		dokime.WithRebind[*Session](nil),
		WithDefaultSendOptions(),
		WithFailureRenderer(nil),
		WithCookieJar(nil),
		WithTransportWrapper(nil),
		WithDetachedServerContext(),
		WithoutSessionHeader(),
		WithTLS(),
		WithBeforeRequest[any](nil),
		WithAfterRequest[any](nil),
	}
}

// Run runs an HTTP test with the given handler, in an environment that Run
// creates from the options. If the handler is nil, [Session.App] is the zero
// app. If an option is invalid, Run panics.
func Run(t *testing.T, handler http.Handler, fn func(s *Session), opts ...dokime.EnvironmentOption) {
	t.Helper()
	mustHTTPEnvironment(handler, opts).Run(t, fn)
}

// RunInBubble is [Run] inside a [testing/synctest] bubble, as
// [dokime.EnvironmentOf.RunInBubble] does. To move the clock of the bubble,
// use [dokime.SessionBase.Advance].
func RunInBubble(t *testing.T, handler http.Handler, fn func(s *Session), opts ...dokime.EnvironmentOption) {
	t.Helper()
	mustHTTPEnvironment(handler, opts).RunInBubble(t, fn)
}

// mustHTTPEnvironment creates the environment of [Run] and [RunInBubble].
func mustHTTPEnvironment(handler http.Handler, opts []dokime.EnvironmentOption) *Environment {
	var factory func(*testing.T, *dokime.FactoryContext) http.Handler
	if handler != nil {
		factory = func(*testing.T, *dokime.FactoryContext) http.Handler { return handler }
	}
	env, err := New(factory, opts...)
	if err != nil {
		panic(err)
	}
	return env
}

// SessionOf is the session type for HTTP tests with mixins of your
// own for the request and the response. The recorded calls of the session
// have the response type R, as the responses of the app do.
type SessionOf[Q RequestMixin, R ResponseMixin] struct {
	dokime.SessionBase[*SessionOf[Q, R]]
	CallsAs[R]

	// App is the [AppOf] that wraps the application.
	App AppOf[Q, R]
}

// ResponseSession is the [SessionOf] for a response type of your own
// with the default request type.
type ResponseSession[R ResponseMixin] = SessionOf[*DefaultRequest[R], R]

// NewWithResponse is [New] for a response type of your own. The session type
// is [ResponseSession]. If R does not embed [ResponseBase] correctly,
// NewWithResponse returns an error.
func NewWithResponse[R ResponseMixin](
	factory func(t *testing.T, c *dokime.FactoryContext) http.Handler,
	opts ...dokime.EnvironmentOption,
) (*dokime.EnvironmentOf[*ResponseSession[R]], error) {
	return NewOf[*DefaultRequest[R], R](factory, opts...)
}

// NewOf is [New] for a request type and a response type of your own.
// The session type is [SessionOf]. If Q or R does not embed its base
// correctly, NewOf returns an error.
func NewOf[Q RequestMixin, R ResponseMixin](
	factory func(t *testing.T, c *dokime.FactoryContext) http.Handler,
	opts ...dokime.EnvironmentOption,
) (*dokime.EnvironmentOf[*SessionOf[Q, R]], error) {
	if err := checkMixins[Q, R](); err != nil {
		return nil, err
	}
	return dokime.NewCustomEnvironment(
		func(t *testing.T, c *dokime.FactoryContext) *SessionOf[Q, R] {
			// NewCustomEnvironment sets SessionBase.
			return &SessionOf[Q, R]{App: NewAppOf[Q, R](c, factory(t, c))}
		},
		opts...,
	)
}

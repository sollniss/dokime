package httpenv

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"reflect"
	"runtime/trace"
	"slices"
	"strings"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/ext"
)

// AppOption changes the configuration of an [App] that [NewApp]
// creates. An external package implements it with [AppOptionFunc].
type AppOption interface {
	ApplyHTTPApp(*AppConfig) error
}

// Option is an [AppOption] that is also a [dokime.EnvironmentOption]. You can
// give it to [NewApp] and to every function that creates an environment. An
// environment applies the option to every app that the environment creates.
// An external package creates an Option with [AppOptionFunc].
type Option interface {
	AppOption
	dokime.EnvironmentOption
}

// The options of type [Option].
func _() {
	_ = []Option{
		WithDefaultSendOptions(),
		WithFailureRenderer(nil),
		WithCookieJar(nil),
		WithTransportWrapper(nil),
		WithDetachedServerContext(),
		WithoutSessionHeader(),
		WithInProcessTransport(),
		WithTLS(),
		WithBeforeRequest[any](nil),
		WithAfterRequest[any](nil),
	}
}

// AppConfig is the configuration that [AppOption.ApplyHTTPApp] receives. All
// its fields are unexported.
type AppConfig struct {
	hooks                 hooks
	defaultOpts           []SendOption
	jar                   http.CookieJar
	freshJar              bool
	failureRenderer       FailureRenderer
	transportWrappers     []func(http.RoundTripper) http.RoundTripper
	detachedServerContext bool
	noSessionHeader       bool
	inProcess             bool
	tls                   bool
}

// AppOptionFunc is a function that changes the configuration of an HTTP
// app. It implements [Option]. Return [Option], not AppOptionFunc, so that the
// option can implement more option interfaces later.
type AppOptionFunc func(*AppConfig) error

// ApplyHTTPApp implements [AppOption].
func (fn AppOptionFunc) ApplyHTTPApp(c *AppConfig) error {
	return fn(c)
}

// Apply implements [dokime.EnvironmentOption].
func (fn AppOptionFunc) Apply(c *dokime.EnvironmentConfig) error {
	o := ext.Config[httpAppOptions](c)
	o.opts = append(o.opts, fn)
	return ext.AddPart(c, httpPart())
}

type httpAppOptions struct{ opts []AppOption }

func envHTTPAppOpts(s *dokime.Core) []AppOption {
	if o, ok := dokime.EnvValue[*httpAppOptions](s); ok {
		return o.opts
	}
	return nil
}

type httpPartKey struct{}

func httpPart() ext.Part {
	return ext.Part{
		Key: httpPartKey{},
		Validate: func(cfg *dokime.EnvironmentConfig, session reflect.Type) error {
			return checkHookSessions(ext.Config[httpAppOptions](cfg).opts, session)
		},
	}
}

type hooks struct {
	beforeRequest []func(*httpAppBase, *http.Request)
	afterRequest  []func(*httpAppBase, *http.Request, *Response)
	// sessionTypes holds the session types that the hooks take.
	sessionTypes []reflect.Type
}

// checkHookSessions returns an error if a request hook in the options takes a
// session type other than st. The options only record configuration data, so
// it is safe to apply the options again for each app.
func checkHookSessions(opts []AppOption, st reflect.Type) error {
	cfg := &AppConfig{}
	for _, opt := range opts {
		if err := opt.ApplyHTTPApp(cfg); err != nil {
			return err
		}
	}
	return checkHookSessionTypes(cfg.hooks.sessionTypes, st)
}

// checkHookSessionTypes returns an error for a hook session type that is not
// st or *Session. hookSession can give every session as a *Session.
func checkHookSessionTypes(types []reflect.Type, st reflect.Type) error {
	for _, ht := range types {
		if ht == st || ht == reflect.TypeFor[*Session]() {
			continue
		}
		return fmt.Errorf(
			"httpenv: request hook takes a %s, but the environment builds a %s; type the hook "+
				"to %s or to *httpenv.Session, or build the environment with NewCustomEnvironment "+
				"for %s", ht, st, st, ht,
		)
	}
	return nil
}

// WithDefaultSendOptions registers the default options of type [SendOption].
// Every [RequestBase.Expect] and [RequestBase.Stream] call puts them before
// its own options.
func WithDefaultSendOptions(opts ...SendOption) Option {
	return AppOptionFunc(func(c *AppConfig) error {
		c.defaultOpts = append(c.defaultOpts, opts...)
		return nil
	})
}

// WithFailureRenderer registers a [FailureRenderer] for the app. The failure
// renderer writes the part of the failure message about the failed call. The
// sub-sessions use the same failure renderer. If you give nil, the app uses
// the default failure renderer.
func WithFailureRenderer(r FailureRenderer) Option {
	return AppOptionFunc(func(c *AppConfig) error {
		c.failureRenderer = r
		return nil
	})
}

// WithCookieJar registers a cookie jar on the HTTP client of the app. If you
// give nil, each test gets a new cookie jar in memory. If you give a cookie
// jar, every test of the environment shares that cookie jar. The sub-sessions of a
// test share the cookie jar of the test.
func WithCookieJar(jar http.CookieJar) Option {
	return AppOptionFunc(func(c *AppConfig) error {
		c.jar = jar
		c.freshJar = jar == nil
		return nil
	})
}

// WithDetachedServerContext gives the handlers of the app a detached server
// context, which does not end with the test. The request context still holds
// the session. The shutdown of the server still waits for the handlers.
func WithDetachedServerContext() Option {
	return AppOptionFunc(func(c *AppConfig) error {
		c.detachedServerContext = true
		return nil
	})
}

// WithoutSessionHeader removes the internal session header of httpenv from
// inbound requests, so the request bytes on the network are exact. The app
// then attributes requests to sessions by connection, so the server of
// [WithTLS] uses only HTTP/1.1.
func WithoutSessionHeader() Option {
	return AppOptionFunc(func(c *AppConfig) error {
		c.noSessionHeader = true
		return nil
	})
}

// WithInProcessTransport serves the application on an in-process transport,
// without a socket. Only [AppOf.Client] reaches the server.
// [AppOf.BaseURL] returns "http://example.com". The client sends requests for
// all hosts to the application, also a redirect to another host.
func WithInProcessTransport() Option {
	return AppOptionFunc(func(c *AppConfig) error {
		c.inProcess = true
		return nil
	})
}

// WithTLS serves the application with TLS and HTTP/2, as a server that
// terminates TLS itself does. [AppOf.Client] trusts the test certificate of the
// server. With [WithoutSessionHeader], the server uses only HTTP/1.1.
func WithTLS() Option {
	return AppOptionFunc(func(c *AppConfig) error {
		c.tls = true
		return nil
	})
}

// WithBeforeRequest registers a hook that runs before every HTTP request. The
// hook receives the session and the outgoing *[http.Request], so the hook can
// change the request. The hook gets the session that sends the request, also
// for requests through [AppOf.Client].
//
// S must be *[Session] or the session type of the environment. Otherwise the
// environment constructor returns an error. With [NewApp], the option causes a
// panic. A request from the session factory causes a panic in the hook,
// because the session does not exist yet.
func WithBeforeRequest[S any](fn func(S, *http.Request)) Option {
	return AppOptionFunc(func(c *AppConfig) error {
		c.hooks.beforeRequest = append(c.hooks.beforeRequest, func(app *httpAppBase, r *http.Request) {
			fn(hookSession[S](app), r)
		})
		c.hooks.sessionTypes = append(c.hooks.sessionTypes, reflect.TypeFor[S]())
		return nil
	})
}

// WithAfterRequest registers a hook that runs after every HTTP request. The
// hook receives the session, the outgoing *[http.Request], and the [Response]
// with the full body. The hook runs after all response interceptors. The rules
// for S are the same as for [WithBeforeRequest].
//
// For a stream, the hook runs only when [StreamResponse.Collect] completes the
// body. For a request through [AppOf.Client], the transport buffers the full
// body. To skip the hooks for such a request, use [ContextWithoutHooks].
func WithAfterRequest[S any](fn func(S, *http.Request, *Response)) Option {
	return AppOptionFunc(func(c *AppConfig) error {
		c.hooks.afterRequest = append(c.hooks.afterRequest, func(app *httpAppBase, r *http.Request, resp *Response) {
			fn(hookSession[S](app), r, resp)
		})
		c.hooks.sessionTypes = append(c.hooks.sessionTypes, reflect.TypeFor[S]())
		return nil
	})
}

// hookSession resolves the session that a request hook with the type S
// receives.
func hookSession[S any](app *httpAppBase) S {
	if reflect.TypeFor[S]() == reflect.TypeFor[*Session]() {
		return any(newSession(app.s, newDefaultApp(app))).(S) //nolint:errcheck // S is *Session.
	}
	s, ok := ext.TypedSession[S](app.s)
	if !ok {
		// newHTTPAppWithOpts checked the hook type when it created the app, so
		// the only cause is that the session does not exist yet.
		panic(fmt.Sprintf(
			"httpenv: request hook takes a %s, but the request was sent before the session "+
				"existed, from inside the session factory; send it from the test body or a "+
				"helper's BeforeEach instead", reflect.TypeFor[S](),
		))
	}
	return s
}

// httpAppBase holds the transport parts that every [AppOf] type
// shares. Every copy of the app shares every field except s.
type httpAppBase struct {
	// server is the server of the app, or nil for [ServerAt]. Then the field
	// url is the base URL.
	server *httptest.Server
	url    string
	client *http.Client

	handler         http.Handler
	hooks           hooks
	defaultOpts     []SendOption
	skipHooks       bool
	failureRenderer FailureRenderer
	s               *dokime.Core
	// noSessionHeader is true with [WithoutSessionHeader]. Then a send has no
	// span, because only the headers send the span ID to the handler.
	noSessionHeader bool
}

func newHTTPAppWithOpts(s *dokime.Core, handler http.Handler, opts ...AppOption) *httpAppBase {
	cfg := &AppConfig{}
	for _, opt := range envHTTPAppOpts(s) {
		if err := opt.ApplyHTTPApp(cfg); err != nil {
			panic(err)
		}
	}
	for _, opt := range opts {
		if err := opt.ApplyHTTPApp(cfg); err != nil {
			panic(err)
		}
	}
	// The environment checked only its own options, not the options of the app.
	if st := ext.SessionType(s); st != nil {
		if err := checkHookSessionTypes(cfg.hooks.sessionTypes, st); err != nil {
			panic(err)
		}
	}
	return newHTTPApp(s, handler, cfg)
}

// newHTTPApp creates the base app, its server, and its HTTP client.
func newHTTPApp(s *dokime.Core, handler http.Handler, cfg *AppConfig) *httpAppBase {
	jar := cfg.jar
	if cfg.freshJar {
		j, err := cookiejar.New(nil)
		if err != nil {
			panic(fmt.Errorf("httpenv: WithCookieJar: %w", err))
		}
		jar = j
	}
	if at, ok := handler.(*serverAt); ok {
		return newServerAtApp(s, at, cfg, jar)
	}
	app := &httpAppBase{
		handler:         handler,
		hooks:           cfg.hooks,
		defaultOpts:     cfg.defaultOpts,
		failureRenderer: cfg.failureRenderer,
		s:               s,
		noSessionHeader: cfg.noSessionHeader,
	}
	// The assertions on calls to upstreams use the failure renderer of the app.
	// A session that no environment created has no session tree.
	inTree := s.ID() != ""
	if inTree {
		egressOf(s).adoptRenderer(cfg.failureRenderer)
	}
	// app.handler keeps the handler of the application, so Handler() does not
	// return the wrapper.
	conns := &connSessions{}
	serveHandler := handler
	if inTree {
		ext.TreeValue(s, newAppConns).add(conns)
		serveHandler = attachSessionContext(s, conns, !cfg.noSessionHeader, handler)
	}
	// Inside a bubble, newHTTPApp does not start the server. The first call to
	// Client starts it on the in-process network of httptest, which works with
	// the fake clock.
	inProcess := cfg.inProcess && !s.InBubble() && inTree
	app.server = newAppServer(s, cfg, inProcess, serveHandler)
	// The contexts of the handlers derive from the base context of the
	// session. After the AfterEach hooks of the test, the session cancels the
	// base context, so handler work that is not complete does not delay the
	// shutdown. With WithDetachedServerContext, the handlers get the values of
	// the base context, but not the cancellation of the base context.
	base := ext.BaseContext(s)
	if cfg.detachedServerContext {
		base = context.WithoutCancel(base)
	}
	app.server.Config.BaseContext = func(net.Listener) context.Context {
		return base
	}
	if cfg.tls {
		configureServerTLS(app.server, !cfg.noSessionHeader, s.InBubble())
	}
	switch {
	case s.InBubble():
	case inProcess:
		startInProcessServer(app.server, cfg.tls)
	case cfg.tls:
		startTLS(app.server)
	default:
		app.server.Start()
	}
	app.client = app.server.Client()
	// The network already tracks the dials of an endpoint.
	var tracker *transportTracker
	if inTree {
		tracker = &transportTracker{n: ext.NetworkFor(s), endpoint: inProcess}
	}
	tracker.track(app.client.Transport.(*http.Transport)) //nolint:errcheck // httptest uses an *http.Transport.
	if cfg.tls {
		configureClientTLS(app, s.InBubble(), tracker)
	}
	app.client.Jar = jar
	app.client.CheckRedirect = checkRedirect(app.client.CheckRedirect)
	wrapClientTransport(app, cfg, conns)
	return app
}

// newAppServer creates the server of the app for the network of the session.
func newAppServer(s *dokime.Core, cfg *AppConfig, inProcess bool, handler http.Handler) *httptest.Server {
	switch {
	case inProcess:
		// The endpoint has no name and no host, so the address of the server
		// is "example.com", as on the in-process network of httptest.
		ep, err := ext.NetworkFor(s).Listen("")
		if err != nil {
			panic(err)
		}
		return newInProcessServer(s.T(), ep, handler)
	case cfg.tls && !s.InBubble():
		// startTLS needs a server without a test, because the server of
		// NewTestServer opens its listener only in Start.
		srv := httptest.NewUnstartedServer(panicReporter{t: s.T(), h: handler})
		s.T().Cleanup(srv.Close)
		return srv
	default:
		return httptest.NewTestServer(s.T(), handler)
	}
}

// Bind implements [dokime.Binder].
func (a *httpAppBase) Bind(_ *testing.T, s *dokime.FactoryContext) { a.s = dokime.CoreOf(s) }

// mustBeBound panics for the zero value of the app.
func (a *httpAppBase) mustBeBound() {
	if (a.server == nil && a.url == "") || a.s == nil {
		panic("httpenv: the app is not built: the session has no App " +
			"(build it with NewApp in the session factory, or run the environment with a handler)")
	}
}

// Handler returns the HTTP handler of the application.
func (a AppOf[Q, R]) Handler() http.Handler {
	return a.handler
}

// Client returns the [*http.Client] that [AppOf.Send] uses.
//
// The [WithBeforeRequest] and [WithAfterRequest] hooks also apply to requests
// that you send through this client. The interceptors of
// [WithDefaultSendOptions] do not apply to this client.
func (a AppOf[Q, R]) Client() *http.Client {
	return a.client
}

// BaseURL returns the base URL for requests that you send through
// [AppOf.Client]. By default, the URL has a loopback address. Inside a bubble
// or with [WithInProcessTransport], the URL is "http://example.com". With
// [WithTLS], the URL starts with "https".
func (a AppOf[Q, R]) BaseURL() string {
	a.mustBeBound()
	return a.baseURL()
}

// baseURL returns the base URL of the server of the app.
func (a *httpAppBase) baseURL() string {
	if a.server != nil {
		return a.server.URL
	}
	return a.url
}

// SendOption is an option for the send of a request. You give it to
// [RequestBase.Expect] or [RequestBase.Stream]. To implement SendOption, embed
// [BaseSendOption]. An option can also implement [SendInterceptor].
type SendOption interface {
	sendOption() // Unexported. An external package must embed [BaseSendOption].
}

// The options of type [SendOption].
func _() {
	_ = []SendOption{
		NoRedirects(),
	}
}

// BaseSendOption is the base type for your own [SendOption] implementations.
type BaseSendOption struct{}

func (BaseSendOption) sendOption() {}

// SendOptionOf returns the last option of type T in the given options. If the
// options have no option of type T, SendOptionOf returns false. An option of
// the call comes after the defaults from [WithDefaultSendOptions], so the
// option of the call wins.
func SendOptionOf[T SendOption](opts []SendOption) (T, bool) {
	for _, o := range slices.Backward(opts) {
		if v, ok := o.(T); ok {
			return v, true
		}
	}
	var zero T
	return zero, false
}

// NoRedirects returns a [SendOption] for a send that does not follow a
// redirect, so the test gets the redirect response.
func NoRedirects() SendOption { return noRedirectsOpt{} }

type noRedirectsOpt struct{ BaseSendOption }

// maxRedirects is the limit of net/http for a client without a CheckRedirect
// function.
const maxRedirects = 10

// checkRedirect returns the CheckRedirect function of the app client. For a
// send without [NoRedirects], the function calls prev, or applies the default
// limit of net/http.
func checkRedirect(prev func(*http.Request, []*http.Request) error) func(*http.Request, []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if sendFlagsOf(req.Context())&sendNoRedirects != 0 {
			return http.ErrUseLastResponse
		}
		if prev != nil {
			return prev(req, via)
		}
		if len(via) >= maxRedirects {
			return fmt.Errorf("stopped after %d redirects", maxRedirects)
		}
		return nil
	}
}

// SendContext is the context of 1 send for the interceptors of its options.
// An interceptor can use it until the send ends. An interceptor also receives
// the test as its first argument.
type SendContext struct {
	req     Request
	httpReq *http.Request
	opts    []SendOption
}

// Request returns the [Request] value of the send.
func (c *SendContext) Request() Request { return c.req }

// HTTPRequest returns the [http.Request] of the send, with the changes of the
// [WithBeforeRequest] hooks.
func (c *SendContext) HTTPRequest() *http.Request { return c.httpReq }

// Options returns all options of the send: first the defaults from
// [WithDefaultSendOptions], then the options of the call. Do not change the
// slice. To find 1 option, use [SendOptionOf].
func (c *SendContext) Options() []SendOption { return c.opts }

// SendInterceptor is an optional interface for [SendOption] values that take
// part in a send. [SendInterceptor.InterceptSend] runs after all
// [WithBeforeRequest] hooks, in the order of the options. InterceptSend can
// read and change the request of [SendContext.HTTPRequest] before the app sends
// it. The returned [SendSteps] run later in the same send.
//
// All sends share the option value. To keep state for 1 send, keep it in the
// closures of the returned steps.
type SendInterceptor interface {
	SendOption
	InterceptSend(t *testing.T, c *SendContext) SendSteps
}

// SendSteps holds the steps that 1 [SendInterceptor] runs later in 1 send.
// A nil step does nothing, so the zero value runs no steps.
type SendSteps struct {
	// OnHeaders reads the status and the headers of the [Response] when they
	// arrive, before the send reads the body. The body is not complete, so
	// OnHeaders must not read it and must not wait for it. For a stream,
	// OnHeaders runs before the caller gets the stream, also if the body never
	// completes. The OnHeaders steps run in the reverse order of the options.
	OnHeaders func(t *testing.T, resp *Response)
	// OnComplete reads the [Response] when the body completes. OnComplete
	// runs before the [WithAfterRequest] hooks. The OnComplete steps run in the
	// reverse order of the options. For a stream, they run only when
	// [StreamResponse.Collect] completes the body.
	OnComplete func(t *testing.T, resp *Response)
}

// buildHTTPRequest builds an [http.Request] that is ready to send. For a path
// that does not start with "/", buildHTTPRequest panics, because this fault is
// in the test code.
func (a *httpAppBase) buildHTTPRequest(ctx context.Context, req Request, resolved string) *http.Request {
	if req.err != nil {
		a.s.Reporter().Fatalf("httpenv: build request: %s", req.err.Error())
	}
	if !strings.HasPrefix(req.path, "/") {
		panic(fmt.Sprintf("httpenv: request path must start with '/': got %q", req.path))
	}

	var body io.Reader = http.NoBody
	switch {
	case req.bodyOpen != nil:
		body = a.openBodyStream(req)
	default:
		if b := req.body(); b != nil {
			body = bytes.NewReader(b)
		}
	}
	baseURL := a.baseURL()
	if err := req.checkPathParams(resolved); err != nil {
		a.s.Reporter().Fatalf("httpenv: build request: %s", err.Error())
	}
	reqPath, pathErr := req.pathWithQuery(resolved)
	if pathErr != nil {
		a.s.Reporter().Fatalf("httpenv: build request: %s", pathErr.Error())
	}
	httpReq, err := http.NewRequestWithContext(ctx, req.method, baseURL+reqPath, body)
	if err != nil {
		a.s.Reporter().Fatalf("httpenv: new request: %s", err.Error())
	}
	if req.bodyOpen != nil {
		sizeBodyStream(httpReq, req)
	}
	if len(req.headers) > 0 {
		// The builder copies share their value slices. The hooks can change
		// the sent headers, so the request gets a deep copy.
		h := req.headers.Clone()
		// The Go transport ignores a "Host" header entry.
		if vs, ok := h["Host"]; ok {
			httpReq.Host = vs[0]
			delete(h, "Host")
		}
		httpReq.Header = h
	}
	if req.host != "" {
		httpReq.Host = req.host
	}
	return httpReq
}

func (a *httpAppBase) openBodyStream(req Request) io.Reader {
	a.s.Reporter().Helper()
	r, err := req.bodyOpen()
	if err != nil {
		a.s.Reporter().Fatalf("httpenv: build request: open body stream: %s", err.Error())
	}
	if r == nil {
		a.s.Reporter().Fatal("httpenv: build request: BodyStream open returned a nil reader")
	}
	return r
}

// sizeBodyStream sets the length of a stream body on the request, and the
// function that opens the body again for a redirect. For the size -1, the
// client sends the body chunked.
func sizeBodyStream(httpReq *http.Request, req Request) {
	if req.bodySize >= 0 {
		httpReq.ContentLength = req.bodySize
	}
	if httpReq.GetBody != nil {
		return
	}
	open := req.bodyOpen
	httpReq.GetBody = func() (io.ReadCloser, error) {
		r, err := open()
		if err != nil {
			return nil, err
		}
		if rc, ok := r.(io.ReadCloser); ok {
			return rc, nil
		}
		return io.NopCloser(r), nil
	}
}

// exchange sends an HTTP request to the handler and returns the [*Response].
// The response is never nil.
//
// If stream is false, the response has the full body in a buffer, and the
// second result is nil. If stream is true, exchange returns the response when
// its head arrives. The OnComplete steps need the full body, so the second
// result is then a function that runs them after the body is complete.
//
// The [WithBeforeRequest] hooks run first, so every interceptor sees the
// headers that the hooks added. The interceptors run from the first option to
// the last option. The steps of OnHeaders run when the head arrives, before the
// body. The OnHeaders steps and the OnComplete steps run in the reverse order.
// The [WithAfterRequest] hooks run last.
func (a *httpAppBase) exchange(req Request, stream bool, opts []SendOption) (*Response, func(*Response)) {
	a.s.Reporter().Helper()
	if len(a.defaultOpts) > 0 {
		opts = slices.Concat(a.defaultOpts, opts)
	}

	// The span ID goes to the handler in the span header, so the outbound calls
	// of the handler get the tag of this send.
	resolved := req.resolvedPath()
	var span *dokime.Span
	if !a.noSessionHeader {
		span = a.s.StartSpan("Request", req.Method(), resolved)
	}
	httpReq := a.buildHTTPRequest(a.sendContext(opts, span), req, resolved)

	a.runBeforeHooks(httpReq)

	t := a.s.T()
	steps := interceptSend(t, req, httpReq, opts)
	resp := a.roundTrip(httpReq, req, span)
	runOnHeaders(t, steps, resp)

	if !stream {
		resp.readFullBody()
		runOnComplete(t, steps, resp)
		// The client has the whole response. The task of a stream send ends
		// with the session.
		switch {
		case span == nil:
		case resp != nil && resp.Raw != nil:
			if trace.IsEnabled() {
				span.TraceExchange(strings.TrimPrefix(resp.dumpForFailure(), "\n--- failed exchange ---\n"))
			}
			span.EndStatus(resp.Raw.Status)
		default:
			span.End()
		}
		a.runAfterHooks(httpReq, resp)
		return resp, nil
	}
	return resp, func(resp *Response) {
		runOnComplete(t, steps, resp)
		a.runAfterHooks(httpReq, resp)
	}
}

// interceptSend calls the [SendInterceptor] options in their order and returns
// their steps for the rest of the send. An interceptor cannot skip, replace,
// or repeat the send. A [WithTransportWrapper] RoundTripper controls the
// network level.
func interceptSend(t *testing.T, req Request, httpReq *http.Request, opts []SendOption) []SendSteps {
	// All interceptors of the send share 1 context.
	var sc *SendContext
	var steps []SendSteps
	for _, o := range opts {
		si, ok := o.(SendInterceptor)
		if !ok {
			continue
		}
		if sc == nil {
			sc = &SendContext{req: req, httpReq: httpReq, opts: opts}
		}
		steps = append(steps, si.InterceptSend(t, sc))
	}
	return steps
}

// runOnHeaders runs the OnHeaders steps in the reverse order of their options.
// If a step stops the test, nothing reads the body after it, so runOnHeaders
// closes the body.
func runOnHeaders(t *testing.T, steps []SendSteps, resp *Response) {
	completed := false
	defer func() {
		if !completed {
			_ = resp.Raw.Body.Close()
		}
	}()
	for _, st := range slices.Backward(steps) {
		if st.OnHeaders != nil {
			st.OnHeaders(t, resp)
		}
	}
	completed = true
}

// runOnComplete runs the OnComplete steps in the reverse order of their
// options.
func runOnComplete(t *testing.T, steps []SendSteps, resp *Response) {
	for _, st := range slices.Backward(steps) {
		if st.OnComplete != nil {
			st.OnComplete(t, resp)
		}
	}
}

// sendContext returns the context of the request of a send. The context has the
// mark of [ContextWithoutHooks], because the send runs the hooks itself.
func (a *httpAppBase) sendContext(opts []SendOption, span *dokime.Span) context.Context {
	flags := sendNoHooks
	if _, ok := SendOptionOf[noRedirectsOpt](opts); ok {
		flags |= sendNoRedirects
	}
	return ext.RequestContext(a.s.Context(), a.s, span, flags)
}

// roundTrip sends the request with the client of the app. It returns when the
// head of the response arrives. The body then stays open.
func (a *httpAppBase) roundTrip(httpReq *http.Request, req Request, span *dokime.Span) *Response {
	//nolint:bodyclose // readFullBody or, for a stream send, the StreamResponse closes the body.
	httpRes, err := a.client.Do(httpReq)
	if err != nil {
		a.s.Reporter().Fatalf("httpenv: send request: %s", err.Error())
	}
	resp := newHeadResponse(a.s.Reporter(), req, httpRes, a.failureRenderer)
	resp.span = span
	resp.serverAt = a.server == nil
	return resp
}

// runBeforeHooks runs the [WithBeforeRequest] hooks. A hook gets a copy of the
// app that skips the hooks, so a request that the hook sends does not run the
// hooks again.
func (a *httpAppBase) runBeforeHooks(httpReq *http.Request) {
	if len(a.hooks.beforeRequest) == 0 || a.skipHooks {
		return
	}
	hookApp := *a
	hookApp.skipHooks = true
	for _, hook := range a.hooks.beforeRequest {
		hook(&hookApp, httpReq)
	}
}

// runAfterHooks runs the [WithAfterRequest] hooks, as runBeforeHooks does.
func (a *httpAppBase) runAfterHooks(httpReq *http.Request, resp *Response) {
	if len(a.hooks.afterRequest) == 0 || a.skipHooks {
		return
	}
	hookApp := *a
	hookApp.skipHooks = true
	for _, hook := range a.hooks.afterRequest {
		hook(&hookApp, httpReq, resp)
	}
}

// AppOf is the HTTP app with 2 type parameters: Q, a
// request-builder mixin, and R, a response-assertion mixin. Its builders return
// a Q value. [RequestBase.Expect] binds the response into an R value. To add
// your own builder and assertion methods, embed extension types into Q and R:
//
//	type MyReq struct {
//		httpenv.RequestBase[*MyReq, *MyResp]
//		// AuthExt adds builder methods,
//		// for example WithBearer.
//		authx.AuthExt[*MyReq]
//	}
//
//	type MyResp struct {
//		httpenv.ResponseBase[*MyResp]
//		// JSONExt adds response assertions,
//		// for example JSON.
//		jsonq.JSONExt[*MyResp]
//	}
//
// Hold the app by value in a session, so that each copy binds to its own
// session. A call on the zero value panics.
type AppOf[Q RequestMixin, R ResponseMixin] struct {
	httpAppBase
}

// App is the default HTTP app, with a request mixin and a response mixin
// that have no extensions.
type App = AppOf[*DefaultRequest[*DefaultResponse], *DefaultResponse]

// NewApp creates an [App] for a factory that creates a session with
// more than 1 app. The session must be the [dokime.FactoryContext] that the
// factory received. The options apply only to this app.
func NewApp(s dokime.Session, handler http.Handler, opts ...AppOption) App {
	core := dokime.CoreOf(s)
	return newDefaultApp(newHTTPAppWithOpts(core, handler, opts...))
}

// NewAppOf creates an [AppOf] for the factory of a
// custom session. If an extension field of the mixins Q and R has a wrong
// configuration, NewAppOf panics.
func NewAppOf[Q RequestMixin, R ResponseMixin](
	s dokime.Session, handler http.Handler, opts ...AppOption,
) AppOf[Q, R] {
	return newAppOf[Q, R](newHTTPAppWithOpts(dokime.CoreOf(s), handler, opts...))
}

func newAppOf[Q RequestMixin, R ResponseMixin](base *httpAppBase) AppOf[Q, R] {
	if err := checkMixins[Q, R](); err != nil {
		panic(err.Error())
	}
	return AppOf[Q, R]{httpAppBase: *base}
}

// checkMixins returns an error if Q or R does not embed its base correctly.
func checkMixins[Q RequestMixin, R ResponseMixin]() error {
	if err := ext.CheckComposite[Q, RequestBase[Q, R], RequestMixinBase[Q]](); err != nil {
		return err
	}
	return ext.CheckComposite[R, ResponseBase[R], ext.MixinBase[R]]()
}

// newDefaultApp wraps a base app as the default [App]. The default mixins are
// always correct, so newDefaultApp does not validate them.
func newDefaultApp(base *httpAppBase) App {
	if base == nil {
		return App{}
	}
	return App{httpAppBase: *base}
}

// Request returns an empty request template. To bind the template into a
// builder, use [AppOf.Send].
func (a AppOf[Q, R]) Request() Request { return Request{} }

// Send binds an existing [Request] into a new Q builder. Nothing runs until you
// call [RequestBase.Expect] or [RequestBase.Stream].
func (a AppOf[Q, R]) Send(req Request) Q {
	return a.newReq(req)
}

// newReq creates a new builder of type Q and binds it to a copy of this app.
func (a AppOf[Q, R]) newReq(req Request) Q {
	a.mustBeBound()
	var base *RequestBase[Q, R]
	q := ext.Compose(func(b *RequestBase[Q, R], self Q) *RequestMixinBase[Q] {
		b.bind(req, &a.httpAppBase, self)
		base = b
		return &b.RequestMixinBase
	})
	// The 2 frames between trackUnsent and the test are newReq and the app
	// method that the test called, for example GET or Send.
	base.trackUnsent(2)
	return q
}

// GET returns a builder for a GET request to the given path.
func (a AppOf[Q, R]) GET(path string) Q { return a.newReq(NewRequest().GET(path)) }

// POST returns a builder for a POST request to the given path.
func (a AppOf[Q, R]) POST(path string) Q { return a.newReq(NewRequest().POST(path)) }

// PUT returns a builder for a PUT request to the given path.
func (a AppOf[Q, R]) PUT(path string) Q { return a.newReq(NewRequest().PUT(path)) }

// PATCH returns a builder for a PATCH request to the given path.
func (a AppOf[Q, R]) PATCH(path string) Q { return a.newReq(NewRequest().PATCH(path)) }

// DELETE returns a builder for a DELETE request to the given path.
func (a AppOf[Q, R]) DELETE(path string) Q { return a.newReq(NewRequest().DELETE(path)) }

// HEAD returns a builder for a HEAD request to the given path.
func (a AppOf[Q, R]) HEAD(path string) Q { return a.newReq(NewRequest().HEAD(path)) }

// OPTIONS returns a builder for an OPTIONS request to the given path.
func (a AppOf[Q, R]) OPTIONS(path string) Q { return a.newReq(NewRequest().OPTIONS(path)) }

// WithMethod returns a builder for a request with the given method to the
// given path. If the method token is invalid, the test fails when the app
// builds the request.
func (a AppOf[Q, R]) WithMethod(method, path string) Q {
	return a.newReq(NewRequest().WithMethod(method, path))
}

// With returns a copy of the app with more default options of type
// [SendOption]. The new options come after the default options of the app and
// before the options of the call. The app itself does not change.
func (a AppOf[Q, R]) With(opts ...SendOption) AppOf[Q, R] {
	a.mustBeBound()
	a.defaultOpts = slices.Concat(a.defaultOpts, opts)
	return a
}

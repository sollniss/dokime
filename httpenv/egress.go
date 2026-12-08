// This file contains the egress. The egress answers the outbound HTTP requests
// of the application with fakes and records them as calls.
//
// The egress streams each body and does not buffer it first. The call keeps a
// copy of every byte that went through the egress.

package httpenv

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/ext"
)

// registeredHTTPUpstream is a registered fake HTTP upstream of the
// environment.
type registeredHTTPUpstream struct {
	host    string
	name    string
	handler http.Handler
}

// registeredUpstreams returns the names of the upstreams of the environment of
// s for a failure message, or "none".
func registeredUpstreams(s dokime.Session) string {
	if names := ext.UpstreamNames(s); len(names) > 0 {
		return strings.Join(names, ", ")
	}
	return "none"
}

// WithUpstream registers a fake upstream for a host. The handler serves
// every outbound request that the application sends to the host through the
// client of [EgressClientFor]. The host is the host of the request URL, with
// the port if the URL has a port other than the default port of its scheme. A
// host with a port serves each URL that reaches that port. For example,
// "api.example:80" serves "http://api.example" and "https://api.example:80".
// As with DNS, the case of the host does not matter. An "https" URL uses TLS
// and HTTP/2, and the client checks the certificate for the host.
//
// An HTTP upstream and an upstream of another protocol with the same name
// cause an error.
func WithUpstream(
	host string,
	handler http.Handler,
	opts ...dokime.UpstreamOption,
) dokime.EnvironmentOption {
	return dokime.EnvironmentOptionFunc(func(c *dokime.EnvironmentConfig) error {
		if host == "" {
			return errors.New("httpenv: WithUpstream: host must not be empty")
		}
		if handler == nil {
			return fmt.Errorf("httpenv: WithUpstream: handler must not be nil for host %q", host)
		}
		name, err := httpUpstreamName(host, opts)
		if err != nil {
			return err
		}
		u := registeredHTTPUpstream{host: registeredHost(host), name: name, handler: handler}
		ec := ext.Config[egressConfig](c)
		if ec.upstreams == nil {
			ec.upstreams = make(map[string]registeredHTTPUpstream)
		}
		if other, dup := overlappingUpstream(ec.upstreams, u.host); dup {
			if other == u.host {
				return fmt.Errorf("httpenv: WithUpstream: duplicate upstream host %q", u.host)
			}
			return fmt.Errorf("httpenv: WithUpstream: upstream host %q overlaps the upstream host %q", u.host, other)
		}

		// The handle in the generic registry is the base URL, not a client,
		// because the application sends all requests through 1 client. The
		// options of the caller come after the defaults, so a WithMatcher of
		// the caller replaces the HTTP patterns.
		regOpts := []dokime.UpstreamOption{dokime.WithMatcher(parseHTTPPattern)}
		if u.name != u.host {
			regOpts = append(regOpts, dokime.WithAliases(u.host))
		}
		reg := dokime.WithUpstream(u.name,
			func(_ *testing.T, _ *dokime.UpstreamContext) (string, error) { return "https://" + u.host, nil },
			append(regOpts, opts...)...,
		)
		if err = reg.Apply(c); err != nil {
			return err
		}
		ec.upstreams[u.host] = u
		return nil
	})
}

// httpUpstreamName returns the name of the HTTP upstream for the host: the
// name of a [dokime.WithName] option, or the host.
func httpUpstreamName(host string, opts []dokime.UpstreamOption) (string, error) {
	uc := dokime.NewUpstreamConfig()
	for _, opt := range opts {
		if n, ok := opt.(dokime.NameOption); ok && n == dokime.WithName("") {
			return "", errors.New("httpenv: WithName: the name of an HTTP upstream must not be empty")
		}
		if err := opt.ApplyUpstream(uc); err != nil {
			return "", err
		}
	}
	if name := uc.Name(); name != "" {
		return name, nil
	}
	return host, nil
}

// The compiler checks that these options are [dokime.EnvironmentOption] values.
func _() {
	_ = []dokime.EnvironmentOption{
		WithUpstream("", nil),
		WithEgressFallback(nil),
		WithoutUpstreamTLS(),
		WithoutUpstreamHTTP2(),
	}
}

// WithEgressFallback sets the egress fallback: the transport that receives
// each unmatched request. Without this option, an unmatched request fails
// the test. With [http.DefaultTransport], the test is not deterministic. Also,
// the network stops the fake clock of a bubble.
func WithEgressFallback(rt http.RoundTripper) dokime.EnvironmentOption {
	return dokime.EnvironmentOptionFunc(func(c *dokime.EnvironmentConfig) error {
		if rt == nil {
			return errors.New("httpenv: WithEgressFallback: transport must not be nil")
		}
		ext.Config[egressConfig](c).fallback = rt
		return nil
	})
}

// WithoutUpstreamTLS configures the fake upstreams to answer an "https"
// request without TLS. The fake upstreams are the upstreams of [WithUpstream]
// and the handlers of egress rules.
//
// The TLS handshakes use crypto/rand. With [dokime.WithDeterministicCrypto],
// this option thus changes the values that the application gets from
// crypto/rand.
func WithoutUpstreamTLS() dokime.EnvironmentOption {
	return dokime.EnvironmentOptionFunc(func(c *dokime.EnvironmentConfig) error {
		ext.Config[egressConfig](c).fakes.plainHTTP = true
		return nil
	})
}

// WithoutUpstreamHTTP2 configures the fake upstreams to answer an "https"
// request with HTTP/1.1. The fake upstreams are the upstreams of
// [WithUpstream] and the handlers of egress rules.
func WithoutUpstreamHTTP2() dokime.EnvironmentOption {
	return dokime.EnvironmentOptionFunc(func(c *dokime.EnvironmentConfig) error {
		ext.Config[egressConfig](c).fakes.noHTTP2 = true
		return nil
	})
}

// HTTPCall is the exchange of an HTTP call. Get it from a [dokime.Call] with
// [dokime.ExchangeOf] or [dokime.MustExchangeOf].
type HTTPCall struct {
	// Host is the host of the request URL. If the application used a port,
	// Host includes the port.
	Host string
	// Method is the HTTP method that the application sent.
	Method string
	// Path is the path and the query string of the URL.
	Path string
	// Request is the [Request] value of the call. Its body is the body of
	// the application as it was read, as a logging [http.RoundTripper]
	// around the client of the application sees it. Any reader counts: a
	// function of [EgressRule.Wrap], the transport to a fake upstream, or
	// the egress fallback. The bodies from GetBody have the same bytes, so
	// the body is the longest part that a reader read. A body that a layer
	// puts in place of the body of the application is not in the record.
	// The handler of the fake upstream sees what the server received.
	// [Request.BodyBytes] waits for a reader to reach EOF or for all request
	// bodies to end. This is independent of the response.
	Request Request
	// Response is the [http.Response] of the call. If the call failed in the
	// transport, Response is nil. The Body of Response reads the copy of the
	// response body from the start.
	Response *http.Response
	// scheme is the scheme of the request URL.
	scheme string
	// body is the recorder of the response body, or nil.
	body *recordedBody
	// duplex holds the connection of a 101 Switching Protocols response.
	duplex *duplexBody
	es     *egressState
	// queryOnce guards query. Patterns with a query parse the query string
	// of the call once, on the first match.
	queryOnce sync.Once
	query     lazyQuery
}

// DescribeDetail implements [dokime.CallDetail]. If complete is false and the
// application still reads the body, the detail has the part of the body that
// the application read so far.
func (c *HTTPCall) DescribeDetail(complete bool) string {
	if c.Response == nil {
		return ""
	}
	return c.responseView(nil, complete).dumpForFailure()
}

// Body returns the response body that the application received. The test
// watches the exchange from outside, so Body never reads the body for the
// application. If the application still reads the body, Body waits until the
// application read it to its end, closed it, or the context of its request
// ended. If the application closed the body or its context ended before the
// end of the body, the client hung up, as a real client does. Then Body
// returns only the bytes that the application read. If the application keeps
// the body open and its context never ends, Body blocks. If the call failed
// in the transport, Body returns nil.
func (c *HTTPCall) Body() []byte {
	if c.body == nil {
		return nil
	}
	return c.body.complete()
}

// Upgraded reports whether the upstream switched protocols for the call,
// with a 101 Switching Protocols response. For such a call, use
// [HTTPCall.Transcript], not [HTTPCall.Body].
func (c *HTTPCall) Upgraded() bool { return c.duplex != nil }

// Transcript returns the bytes that the application sent and received on the
// connection of an upgraded call so far. In the transcript, ">>" marks the
// bytes that the application sent and "<<" marks the bytes that the
// application received. For a call without an upgrade, Transcript returns
// nil. Do not change the slice.
func (c *HTTPCall) Transcript() []byte {
	if c.duplex == nil {
		return nil
	}
	return c.duplex.tr.bytes()
}

// DescribeCall implements [dokime.CallDescriber].
func (c *HTTPCall) DescribeCall() string {
	out := c.Method + " " + c.Host + c.Path
	if c.Response != nil {
		out += " -> " + c.Response.Status
	}
	return out
}

// CallStatus returns the status of the response, for example
// "503 Service Unavailable". If the call failed in the transport, it returns
// "". It implements [dokime.CallStatuser].
func (c *HTTPCall) CallStatus() string {
	if c.Response == nil {
		return ""
	}
	return c.Response.Status
}

// responseView creates a [Response] view of the call for the test t. If
// complete is false, the view holds only the part of the body that the
// recorder has now. The failure output thus does not block.
func (c *HTTPCall) responseView(t dokime.TestingT, complete bool) *Response {
	resp := &Response{
		T:       t,
		Request: c.Request,
		Raw:     c.Response,
		call:    true,
	}
	if c.es != nil {
		resp.renderer = c.es.failureRenderer()
	}
	if complete {
		resp.Body = c.Body()
	} else {
		var whole bool
		resp.Body, whole = c.bodySoFar()
		resp.setStreaming(!whole)
	}
	if c.body != nil {
		resp.cut, resp.cutErr = c.body.cutBy()
	}
	return resp
}

// queryValues returns the parsed query string of the call. The call can be in
// more than 1 call set at the same time, so the parse runs once under a lock.
func (c *HTTPCall) queryValues() *lazyQuery {
	c.queryOnce.Do(func() {
		_, raw, _ := strings.Cut(c.Path, "?")
		c.query.raw = raw
		c.query.values()
	})
	return &c.query
}

// recordResponse puts the response of the call into the exchange. After a 101
// Switching Protocols response, the body is the connection of the new
// protocol, so the exchange records both directions in a transcript.
func (c *HTTPCall) recordResponse(resp *http.Response) {
	// A RoundTripper can return a response without a body. http.Client reads
	// it as an empty body.
	if resp.Body == nil {
		resp.Body = http.NoBody
	}

	recorded := *resp
	// The application can change the header map of its response, so the call
	// keeps a copy of the header of the upstream. The transport fills the
	// trailer map when the body ends, so the call shares that map.
	recorded.Header = resp.Header.Clone()
	if rw, ok := resp.Body.(io.ReadWriteCloser); ok && resp.StatusCode == http.StatusSwitchingProtocols {
		d := &duplexBody{rw: rw}
		resp.Body = d
		recorded.Body = http.NoBody
		c.Response = &recorded
		c.duplex = d
		return
	}
	if resp.Body == http.NoBody {
		// The body is empty and ended, so the application need not close it.
		c.Response = &recorded
		return
	}
	body := newResponseBody(resp.Request.Context(), resp.Body, resp.ContentLength, resp.ProtoMajor)
	resp.Body = body.reader()
	recorded.Body = body.observer()
	c.Response = &recorded
	c.body = body
}

// bodySoFar returns the part of the response body that the recorder copied so
// far.
// The second result reports whether that part is the full body. bodySoFar
// never waits.
func (c *HTTPCall) bodySoFar() ([]byte, bool) {
	if c.duplex != nil {
		return c.duplex.tr.bytes(), false
	}
	if c.body == nil {
		return nil, true
	}
	return c.body.bytes(), c.body.finished()
}

// egressDispatch holds the state of 1 call of [egressTransport.RoundTrip].
type egressDispatch struct {
	t         *egressTransport
	req       *http.Request
	rules     []*EgressRule
	upstreams map[string]registeredHTTPUpstream
	fallback  http.RoundTripper
	// session is the session that caused the request. Only the rules of that
	// session and of the parents of that session, up to the top-level test,
	// apply. Sibling sub-sessions thus do not see the rules of each other.
	session *dokime.Core
}

// answer answers a request from the rules before the index below, then from
// the upstream and the egress fallback. The next function of a rule continues
// from the index of that rule, so a layer can reach only the layers below it.
func (d *egressDispatch) answer(r *http.Request, below int) (*http.Response, error) {
	query := lazyQuery{raw: r.URL.RawQuery}
	for i := below - 1; i >= 0; i-- {
		rule := d.rules[i]
		if !ext.Within(d.session, rule.owner) ||
			!rule.matchesParts(
				r.URL.Scheme, r.Method, canonicalHost(r.URL.Scheme, r.URL.Host), requestPath(r), &query,
			) || !rule.claim() {
			continue
		}
		// Copy d here, so only a call that a rule answers allocates.
		next := new(egressDispatch)
		*next = *d
		// The closure gets a copy of i. A closure with i itself moves i to
		// the heap for each call.
		layer := i
		return rule.respond(d.t.es, r, func(nr *http.Request) (*http.Response, error) {
			return next.answer(nr, layer)
		})
	}
	if up, ok := lookupUpstream(d.upstreams, r.URL.Scheme, r.URL.Host); ok {
		return d.t.es.serve(up.host, up.handler, r)
	}
	if d.fallback != nil {
		return d.fallback.RoundTrip(r)
	}
	closeRequestBody(r)
	return nil, d.t.unmatched(r)
}

// egressTransport is the [http.RoundTripper] of [EgressClientFor].
type egressTransport struct {
	es *egressState
}

// traceProtocol names the protocol of an outbound call in the execution trace.
const traceProtocol = "http"

// RoundTrip sends an outbound request to the first layer that can answer the
// request. The layers are the egress rules from newest to oldest, the
// registered upstream for the host, and the egress fallback.
//
// If no layer can answer, RoundTrip fails the test with Errorf. RoundTrip does
// not stop the test, because it runs on a goroutine of the application.
func (t *egressTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	es := t.es
	d := egressDispatch{t: t, req: req, session: dokime.CoreOf(ext.RequestSession(req.Context(), es.root))}
	var sent *sentBody
	if req.Body != nil && req.Body != http.NoBody {
		sent = newSentBody(req.ContentLength)
		d.req = sent.layerRequest(req)
	}
	// The rules are copy-on-write, so the slice needs no copy. The settings
	// are immutable after the creation of the environment.
	es.mu.Lock()
	d.rules = es.rules
	es.mu.Unlock()
	d.upstreams, d.fallback = es.cfg.upstreams, es.cfg.fallback

	// The call belongs to the upstream of the host, even if a rule answers it,
	// so the assertions on that upstream still see the call.
	host := canonicalHost(req.URL.Scheme, req.URL.Host)
	var name string
	if up, ok := lookupUpstream(d.upstreams, req.URL.Scheme, req.URL.Host); ok {
		name = up.name
	}
	traceName := name
	if traceName == "" {
		traceName = req.URL.Host
	}
	// The context of the request tells which span caused the call.
	op := es.rec.StartCall(req.Context(), dokime.CallStart{Protocol: traceProtocol, Upstream: traceName})

	resp, err := d.answer(d.req, len(d.rules))
	if resp != nil {
		// A layer can put a copy of the request in resp.Request. A real
		// transport returns the request of the application.
		resp.Request = req
	}

	// A real transport returns the response as soon as the head arrives and
	// sends the rest of the body after that, so the record of the request
	// body can grow after RoundTrip returns.
	if sent != nil {
		sent.roundTripReturned()
	}
	payload := &HTTPCall{
		Host:    req.URL.Host,
		Method:  req.Method,
		Path:    pathWithQuery(req),
		Request: requestFromHTTP(req, sent),
		scheme:  req.URL.Scheme,
		es:      es,
	}
	if resp != nil {
		payload.recordResponse(resp)
	}

	op.End(dokime.Call{
		Upstream: name,
		Target:   host,
		Op:       req.Method,
		Route:    requestPath(req),
		Display:  payload.Path,
		Err:      err,
		Exchange: payload,
	})

	if err != nil {
		return nil, err
	}
	return resp, nil
}

// unmatched fails the test for an unmatched request and returns the error
// that the application gets.
func (t *egressTransport) unmatched(req *http.Request) error {
	rt := t.reporter(req)
	rt.Helper()
	registered := registeredUpstreams(t.es.root)
	rt.Errorf(
		"httpenv: egress: unmatched outbound request %s %s://%s%s\n"+
			"registered upstreams: %s\n"+
			"Register one with httpenv.WithUpstream(%q, handler), program a single "+
			"response with s.Egress().On(...), or allow the call through with "+
			"httpenv.WithEgressFallback(http.DefaultTransport).",
		req.Method, req.URL.Scheme, req.URL.Host, pathWithQuery(req),
		registered, canonicalHost(req.URL.Scheme, req.URL.Host),
	)
	return fmt.Errorf("httpenv: egress: no upstream registered for host %q", req.URL.Host)
}

// reporter returns the test handle for a failure of an outbound request. The
// application got its client from the root session, so the client cannot tell
// which sub-session caused the request. reporter uses the session in the context
// of the request. If the context has no session, reporter uses the recorder.
func (t *egressTransport) reporter(req *http.Request) interface {
	Helper()
	Errorf(format string, args ...any)
} {
	if sess, ok := dokime.SessionFromContext(req.Context()); ok {
		return dokime.CoreOf(sess).Reporter()
	}
	return t.es.rec
}

// canonicalHost returns the host of a URL as it selects a server: in lower
// case and without the default port of the scheme. DNS names ignore case, and
// a URL with the default port reaches the same server as a URL without a
// port.
func canonicalHost(scheme, host string) string {
	host = strings.TrimSuffix(host, ":")
	switch scheme {
	case schemeHTTPS:
		host = strings.TrimSuffix(host, ":443")
	case schemeHTTP:
		host = strings.TrimSuffix(host, ":80")
	}
	return strings.ToLower(host)
}

// The schemes of the URLs of HTTP.
const (
	schemeHTTP  = "http"
	schemeHTTPS = "https"
)

// registeredHost returns the host of [WithUpstream] in lower case. The
// registration has no scheme, so registeredHost keeps the port. Only the
// match with a request URL can drop a default port. See [lookupUpstream].
func registeredHost(host string) string {
	return strings.ToLower(strings.TrimSuffix(host, ":"))
}

// lookupUpstream returns the registered upstream for the scheme and the host
// of a request URL. A registered host with the default port of the scheme
// serves the URL without a port, as both reach the same port.
func lookupUpstream(
	upstreams map[string]registeredHTTPUpstream, scheme, host string,
) (registeredHTTPUpstream, bool) {
	if len(upstreams) == 0 {
		return registeredHTTPUpstream{}, false
	}
	host = canonicalHost(scheme, host)
	if up, ok := upstreams[host]; ok {
		return up, true
	}
	if _, port := splitPort(host); port == "" {
		if def := defaultPort(scheme); def != "" {
			up, ok := upstreams[host+":"+def]
			return up, ok
		}
	}
	return registeredHTTPUpstream{}, false
}

// overlappingUpstream returns a registered host that serves a URL that host
// serves too. A host without a port serves the URLs of the host with a
// default port.
func overlappingUpstream(upstreams map[string]registeredHTTPUpstream, host string) (string, bool) {
	candidates := []string{host}
	switch bare, port := splitPort(host); port {
	case "":
		candidates = append(candidates, host+":"+defaultPort(schemeHTTP), host+":"+defaultPort(schemeHTTPS))
	case defaultPort(schemeHTTP), defaultPort(schemeHTTPS):
		candidates = append(candidates, bare)
	}
	for _, c := range candidates {
		if _, ok := upstreams[c]; ok {
			return c, true
		}
	}
	return "", false
}

// defaultPort returns the default port of a scheme, or "".
func defaultPort(scheme string) string {
	switch scheme {
	case schemeHTTPS:
		return "443"
	case schemeHTTP:
		return "80"
	}
	return ""
}

// splitPort splits a host into the name and the port. The port is "" for a
// host without a port. An IPv6 address has brackets, so its colons are not a
// port.
func splitPort(host string) (name, port string) {
	i := strings.LastIndexByte(host, ':')
	if i < 0 || i < strings.LastIndexByte(host, ']') {
		return host, ""
	}
	return host[:i], host[i+1:]
}

// requestPath returns the escaped path of the request, or "/" for an empty
// path. Every pattern path starts with "/", so an empty path matches no
// pattern, not even "* /*".
func requestPath(req *http.Request) string {
	if path := req.URL.EscapedPath(); path != "" {
		return path
	}
	return "/"
}

func pathWithQuery(req *http.Request) string {
	path := requestPath(req)
	if req.URL.RawQuery != "" {
		return path + "?" + req.URL.RawQuery
	}
	return path
}

// requestFromHTTP creates the [Request] value of an outbound request, so
// the [FailureRenderer] renders egress failures as failures of inbound requests.
// body is the copy of the request body, or nil for a request without a body.
func requestFromHTTP(req *http.Request, body *sentBody) Request {
	return Request{
		method:  req.Method,
		path:    req.URL.String(),
		host:    req.URL.Host,
		sent:    body,
		headers: req.Header.Clone(),
	}
}

// EgressOf is the handle of a session for the egress. Use it to add egress
// rules and to read the calls of outbound HTTP requests. R is the response
// type of the calls. A session that embeds [CallsAs] returns an EgressOf with
// its own response type.
type EgressOf[R ResponseMixin] struct {
	s *dokime.Core
}

// Egress is the egress handle with the response type [*DefaultResponse].
type Egress = EgressOf[*DefaultResponse]

// On adds an egress rule for the outbound requests that match the pattern and
// returns the rule. The egress tries the rules from newest to oldest, before
// the registered upstreams. A rule without a response gives a transport error.
//
// A pattern has the form "METHOD target", for example "GET /v1/customers/*".
// The target is optional. It is a full URL or a path. The method can be "*".
// A full URL matches only its scheme, "http" or "https". Its host matches as
// for [WithUpstream].
//
// A trailing "*" in the path matches a prefix. A query string limits the
// pattern to requests with each "key=value" pair, and with each key without
// "=", for example "GET /v1/search?q=shoes&page". The request can have more
// parameters and values. A comma does not separate values. If the pattern has
// a fragment, On panics.
func (e *EgressOf[R]) On(pattern string) *EgressRule {
	e.s.Reporter().Helper()
	r, err := parseEgressPattern(pattern)
	if err != nil {
		panic(err.Error())
	}
	r.owner = e.s.ID()
	egressOf(e.s).addRule(r)
	return r
}

// Calls returns the calls that match the pattern, for all hosts. The patterns
// are the same as for [EgressOf.On]. For assertions on 1 upstream, use
// [HTTPUpstreamOf.Calls].
func (e *EgressOf[R]) Calls(pattern string) *HTTPCallSetOf[R] {
	e.s.Reporter().Helper()
	m, err := parseHTTPPattern(pattern)
	if err != nil {
		panic(err.Error())
	}
	return newHTTPCallSet[R](e.s.CallsMatching("egress", m))
}

// EgressRule is an egress rule: a response for the outbound requests that
// match a pattern. [EgressOf.On] creates the rule. A rule can give results that
// a fake [http.Handler] cannot give.
type EgressRule struct {
	method     string // "" matches any method
	scheme     string // "" matches any scheme
	host       string // "" matches any host, see canonicalHost
	path       string
	pathPrefix bool
	// query holds the conditions of the query string of the pattern. A
	// request must meet each condition.
	query []queryCond
	// owner is the ID of the session that added the rule.
	// [dokime.SessionBase.Concurrent] workers share the ID of their parent, so
	// CleanupSubSession removes the rule with the sub-session.
	owner string

	mu      sync.Mutex
	handler http.Handler
	err     error
	wrap    func(req *http.Request, next RoundTripFunc) (*http.Response, error)
	// limit is the maximum number of calls that the rule answers. 0 means no
	// limit.
	limit int
	used  int
}

func parseEgressPattern(pattern string) (*EgressRule, error) {
	method, target, ok := strings.Cut(strings.TrimSpace(pattern), " ")
	if !ok {
		// A pattern without a target matches every target, as the patterns
		// of the stores do: "*" or "POST".
		target = "/*"
	}
	target = strings.TrimSpace(target)
	// A method with "/" or ":" is a target without a method, for example
	// "/v1/charges".
	if method == "" || target == "" || strings.ContainsAny(method, "/:") {
		return nil, fmt.Errorf(
			"httpenv: egress: invalid pattern %q: want \"METHOD target\", \"METHOD\", or \"*\", "+
				"e.g. \"POST /v1/charges\"",
			pattern,
		)
	}

	// A client never sends a fragment, so a fragment in the pattern can never
	// match.
	if strings.Contains(target, "#") {
		return nil, fmt.Errorf(
			"httpenv: egress: invalid pattern %q: a request has no fragment; remove the part from \"#\"",
			pattern,
		)
	}

	r := &EgressRule{}
	if path, rawQuery, hasQuery := strings.Cut(target, "?"); hasQuery {
		conds, err := parseQueryConds(rawQuery)
		if err != nil {
			return nil, fmt.Errorf("httpenv: egress: invalid pattern %q: %w", pattern, err)
		}
		target, r.query = path, conds
	}
	if method != "*" {
		r.method = strings.ToUpper(method)
	}

	// A target that starts with "/" is a path, also if the path holds "://",
	// for example "/proxy/https://example.com".
	if i := strings.Index(target, "://"); i >= 0 && !strings.HasPrefix(target, "/") {
		r.scheme = strings.ToLower(target[:i])
		if r.scheme != schemeHTTP && r.scheme != schemeHTTPS {
			return nil, fmt.Errorf(
				"httpenv: egress: invalid pattern %q: the scheme must be \"http\" or \"https\"", pattern,
			)
		}
		rest := target[i+3:]
		host, path, found := strings.Cut(rest, "/")
		r.host = canonicalHost(r.scheme, host)
		if found {
			target = "/" + path
		} else {
			target = "/"
		}
	}
	if !strings.HasPrefix(target, "/") {
		return nil, fmt.Errorf(
			"httpenv: egress: invalid pattern %q: target must be an absolute URL or start with \"/\"",
			pattern,
		)
	}
	if strings.HasSuffix(target, "*") {
		r.pathPrefix = true
		target = strings.TrimSuffix(target, "*")
	}
	r.path = target
	return r, nil
}

// parseHTTPPattern parses the pattern of an egress rule into a
// [dokime.CallMatcher].
func parseHTTPPattern(pattern string) (dokime.CallMatcher, error) {
	r, err := parseEgressPattern(pattern)
	if err != nil {
		return nil, err
	}
	return httpMatcher{rule: r, pattern: pattern}, nil
}

type httpMatcher struct {
	rule    *EgressRule
	pattern string
}

func (m httpMatcher) MatchCall(c *dokime.Call) bool {
	// All protocols share the recorder, so a path pattern can match a gRPC
	// route without this check.
	call, ok := c.Exchange.(*HTTPCall)
	if !ok {
		return false
	}
	return m.rule.matchesParts(call.scheme, c.Op, c.Target, c.Route, call.queryValues())
}

func (m httpMatcher) String() string { return m.pattern }

// Respond configures the rule to answer with a status and a body. The rule
// sends the body unchanged. If the response needs a Content-Type, use
// [EgressRule.Handle].
func (r *EgressRule) Respond(status int, body string) *EgressRule {
	return r.Handle(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
}

// queryCond is 1 condition of the query string of a pattern. A pair
// "key=value" needs the value among the values of the key. A key without "="
// needs only the key.
type queryCond struct {
	key, value string
	anyValue   bool
}

// parseQueryConds parses the query string of a pattern.
func parseQueryConds(rawQuery string) ([]queryCond, error) {
	var conds []queryCond
	for pair := range strings.SplitSeq(rawQuery, "&") {
		if pair == "" {
			continue
		}
		key, value, hasValue := strings.Cut(pair, "=")
		k, err := url.QueryUnescape(key)
		if err != nil {
			return nil, fmt.Errorf("query key %q: %w", key, err)
		}
		v, err := url.QueryUnescape(value)
		if err != nil {
			return nil, fmt.Errorf("query value %q: %w", value, err)
		}
		conds = append(conds, queryCond{key: k, value: v, anyValue: !hasValue})
	}
	return conds, nil
}

// lazyQuery parses a query string on the first use, as [url.URL.Query] does.
// A lazyQuery is for 1 goroutine.
type lazyQuery struct {
	raw    string
	parsed bool
	v      url.Values
}

func (q *lazyQuery) values() url.Values {
	if !q.parsed {
		q.v, _ = url.ParseQuery(q.raw)
		q.parsed = true
	}
	return q.v
}

// matchQuery reports whether the query string meets each condition. The
// query can have more parameters than the conditions name.
func matchQuery(conds []queryCond, query *lazyQuery) bool {
	if len(conds) == 0 {
		return true
	}
	q := query.values()
	for _, c := range conds {
		values, ok := q[c.key]
		if !ok || (!c.anyValue && !slices.Contains(values, c.value)) {
			return false
		}
	}
	return true
}

// RespondJSON configures the rule to answer with a status and the value v as
// JSON, with the Content-Type application/json. If RespondJSON cannot encode
// v, it panics.
func (r *EgressRule) RespondJSON(status int, v any) *EgressRule {
	body, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("httpenv: egress: RespondJSON: marshal %T: %s", v, err.Error()))
	}
	return r.Handle(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write(body)
	}))
}

// Handle configures the rule to answer with a handler. The egress serves the
// handler on an in-process network. Use Handle for a stream response, or for
// headers that [EgressRule.Respond] cannot set. If h is nil, Handle panics.
func (r *EgressRule) Handle(h http.Handler) *EgressRule {
	if h == nil {
		panic("httpenv: egress: Handle: h must not be nil")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.handler, r.err, r.wrap = h, nil, nil
	return r
}

// ReturnError configures the rule to fail in the transport, as for a
// connection failure. The [http.Client] of the application returns a
// [url.Error] that wraps err.
func (r *EgressRule) ReturnError(err error) *EgressRule {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.handler, r.err, r.wrap = nil, err, nil
	return r
}

// Wrap configures the rule to answer with fn. next gives the answer that the
// request gets without this rule. Like an [http.RoundTripper], fn must close
// any request body it does not forward, even on error. It may read and close
// that body after returning. fn runs on the goroutine of the application, so
// the state that fn shares with the test must be safe for concurrent use.
//
// If fn is nil, Wrap panics.
func (r *EgressRule) Wrap(fn func(req *http.Request, next RoundTripFunc) (*http.Response, error)) *EgressRule {
	if fn == nil {
		panic("httpenv: egress: Wrap: fn must not be nil")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.handler, r.err, r.wrap = nil, nil, fn
	return r
}

// Times limits the rule to the next n calls that match the rule. Later calls go
// to the layers below. If n is less than 1, Times panics.
func (r *EgressRule) Times(n int) *EgressRule {
	if n <= 0 {
		panic(fmt.Sprintf("httpenv: egress: Times: n must be positive, got %d", n))
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.limit = n
	return r
}

// matchesParts reports whether a request matches the rule. host is the host
// from [canonicalHost].
func (r *EgressRule) matchesParts(scheme, method, host, path string, query *lazyQuery) bool {
	if r.method != "" && !strings.EqualFold(r.method, method) {
		return false
	}
	if r.scheme != "" && r.scheme != scheme {
		return false
	}
	if r.host != "" && r.host != host {
		return false
	}
	if r.pathPrefix {
		if !strings.HasPrefix(path, r.path) {
			return false
		}
	} else if path != r.path {
		return false
	}
	return matchQuery(r.query, query)
}

// RoundTripFunc sends an outbound request. It is the type of the next function
// of [EgressRule.Wrap]. RoundTripFunc implements [http.RoundTripper].
type RoundTripFunc func(*http.Request) (*http.Response, error)

// RoundTrip calls f and returns its result.
func (f RoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// claim reports whether the rule can answer 1 more call. If the rule can, claim
// counts the call.
func (r *EgressRule) claim() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.limit > 0 && r.used >= r.limit {
		return false
	}
	r.used++
	return true
}

// respond returns the result that the rule gives for the request. If the rule
// has no response, or if the function of Wrap returns neither a response nor an
// error, respond returns an error.
func (r *EgressRule) respond(es *egressState, req *http.Request, next RoundTripFunc) (*http.Response, error) {
	r.mu.Lock()
	handler, err, wrap := r.handler, r.err, r.wrap
	r.mu.Unlock()
	switch {
	case err != nil:
		closeRequestBody(req)
		return nil, err
	case wrap != nil:
		resp, wrapErr := wrap(req, next)
		if resp == nil && wrapErr == nil {
			return nil, fmt.Errorf(
				"httpenv: egress: Wrap for %q returned neither a response nor an error", r.describe(),
			)
		}
		return resp, wrapErr
	case handler != nil:
		// The fake of the rule stays after the first call. For each request,
		// it serves the handler that the rule has at that time.
		return es.serve(r, http.HandlerFunc(r.serveHTTP), req)
	default:
		closeRequestBody(req)
		return nil, fmt.Errorf(
			"httpenv: egress: rule for %q has no response attached; "+
				"call Respond, RespondJSON, Handle, or ReturnError on it",
			r.describe(),
		)
	}
}

// closeRequestBody is for built-in error paths that do not hand the body to a transport.
func closeRequestBody(req *http.Request) {
	if req.Body != nil {
		_ = req.Body.Close()
	}
}

// serveHTTP serves a request with the current handler of the rule. If the rule
// has no handler now, the test changed the rule during the call, so serveHTTP
// answers with 502 Bad Gateway.
func (r *EgressRule) serveHTTP(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	handler := r.handler
	r.mu.Unlock()
	if handler == nil {
		http.Error(w, "httpenv: egress: the rule has no handler now", http.StatusBadGateway)
		return
	}
	handler.ServeHTTP(w, req)
}

func (r *EgressRule) describe() string {
	method := r.method
	if method == "" {
		method = "*"
	}
	path := r.path
	if r.pathPrefix {
		path += "*"
	}
	if r.host != "" {
		return method + " " + r.host + path
	}
	return method + " " + path
}

// HTTPUpstreamOf is the handle of a session for a registered fake HTTP
// upstream. R is the response type of the calls. A session that embeds
// [CallsAs] returns an HTTPUpstreamOf with its own response type.
type HTTPUpstreamOf[R ResponseMixin] struct {
	s    *dokime.Core
	name string
	host string
}

// HTTPUpstream is the upstream handle with the response type
// [*DefaultResponse].
type HTTPUpstream = HTTPUpstreamOf[*DefaultResponse]

// Host returns the host of this upstream.
func (u *HTTPUpstreamOf[R]) Host() string { return u.host }

// Name returns the name of the upstream. If the test did not use
// [dokime.WithName], the name is the host.
func (u *HTTPUpstreamOf[R]) Name() string { return u.name }

// BaseURL returns "https://<host>". Give this URL to an application that takes
// the URL of the upstream instead of a client.
func (u *HTTPUpstreamOf[R]) BaseURL() string { return "https://" + u.host }

// Calls returns the calls to this upstream that match the pattern.
func (u *HTTPUpstreamOf[R]) Calls(pattern string) *HTTPCallSetOf[R] {
	u.s.Reporter().Helper()
	m, err := parseHTTPPattern(pattern)
	if err != nil {
		panic(err.Error())
	}
	return newHTTPCallSet[R](u.s.Upstream[string](u.name).CallsMatching(m))
}

// EgressClientFor returns the [*http.Client] to give to the application. The
// egress records every call through this client. Each request goes to the
// egress rules, then the upstreams of [WithUpstream], then the transport of
// [WithEgressFallback]. An unmatched request fails the test.
//
// The client is not [AppOf.Client], which sends requests to the application.
// All sessions of a top-level test share the client.
func EgressClientFor(s dokime.Session) *http.Client {
	core := dokime.CoreOf(s)
	return &egressOf(core).client
}

// EgressFor returns the egress handle of the session s. It works with every
// [dokime.Session]. The calls of the handle have the response type
// [*DefaultResponse]. [CallsAs.Egress] keeps the response type of a custom
// session.
func EgressFor(s dokime.Session) *Egress {
	core := dokime.CoreOf(s)
	return &Egress{s: core}
}

// UpstreamFor returns the handle of the session s for a fake HTTP upstream of
// [WithUpstream]. UpstreamFor finds the upstream by its host or by its name. If
// no such upstream exists, UpstreamFor panics. The handle works as for
// [EgressFor]. [CallsAs.HTTPUpstream] keeps the response type of a custom
// session.
func UpstreamFor(s dokime.Session, hostOrName string) *HTTPUpstream {
	core := dokime.CoreOf(s)
	core.Reporter().Helper()
	return httpUpstream[*DefaultResponse](core, hostOrName)
}

// httpUpstream is [UpstreamFor] for the response type R.
func httpUpstream[R ResponseMixin](s *dokime.Core, hostOrName string) *HTTPUpstreamOf[R] {
	s.Reporter().Helper()
	name, ok := ext.UpstreamName(s, hostOrName)
	if !ok {
		// The registry knows the host in the form of registeredHost.
		name, ok = ext.UpstreamName(s, registeredHost(hostOrName))
	}
	if !ok {
		panic(fmt.Sprintf(
			"httpenv: HTTPUpstream: no upstream registered as %q; registered: %s",
			hostOrName, registeredUpstreams(s),
		))
	}
	host := name
	if h, found := egressOf(s).httpHost(name); found {
		host = h
	}
	return &HTTPUpstreamOf[R]{s: s, name: name, host: host}
}

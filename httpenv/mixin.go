package httpenv

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/assertion"
	"github.com/sollniss/dokime/ext"
)

// RequestMixin is the type constraint for the builder types of
// [AppOf]. Only a type that embeds [RequestBase] implements it.
type RequestMixin interface {
	isRequestMixin()
}

// RequestMixinBase is the base of a request mixin: the request value and the
// composite request value. A request mixin embeds *RequestMixinBase[Self],
// changes Request, and returns Owner:
//
//	type AuthExt[Self httpenv.RequestMixin] struct {
//		*httpenv.RequestMixinBase[Self]
//	}
//
//	func (e *AuthExt[Self]) WithBearer(tok string) Self {
//		e.Request = e.Request.
//			Header("Authorization", "Bearer "+tok)
//		return e.Owner
//	}
//
// In a composite request type, write the field as q.RequestBase.Request,
// because the base and the mixin both have the field.
type RequestMixinBase[Self RequestMixin] struct {
	// Request is the request value that the builder builds.
	Request Request

	// Owner is the composite request value.
	Owner Self

	session *dokime.Core
}

// Session returns the session that sends the request, or nil for a request
// without a session. A mixin uses it to read the state of the test. For the
// methods of the session core, use [dokime.CoreOf].
func (b *RequestMixinBase[Self]) Session() dokime.Session {
	if b.session == nil {
		return nil
	}
	return b.session
}

// RequestBase has the builder methods that all request types share. Each
// request struct must embed RequestBase[*Self, R]. Self is the composite
// request type. R is the response type that [RequestBase.Expect] returns. An
// extension type embeds *[RequestMixinBase][Self] instead.
type RequestBase[Self RequestMixin, R ResponseMixin] struct {
	RequestMixinBase[Self]

	app  *httpAppBase
	name string
	// sent is true after the first send of the builder. It is nil if
	// trackUnsent did not register the builder.
	sent *atomic.Bool
}

func (b *RequestBase[Self, R]) markSent() {
	if b.sent != nil {
		b.sent.Store(true)
	}
}

// trackUnsent fails the test at its end if the test never sent the request of
// the builder. Such a test usually has no [RequestBase.Expect] call. Without
// the check, the test passes. skip is the number of stack frames between
// trackUnsent and the line that created the builder.
//
// trackUnsent keeps only the program counter, so the check resolves the file
// and the line only for an unsent builder.
func (b *RequestBase[Self, R]) trackUnsent(skip int) {
	rec := &builtRequest{method: b.Request.method, path: b.Request.path}
	// Skip runtime.Callers, trackUnsent, and the given frames.
	runtime.Callers(skip+2, rec.pc[:])
	b.sent = &rec.sent

	ext.SessionValue(b.app.s, newBuiltRequestList).add(rec)
}

// newBuiltRequestList creates the list of the builders of the session s. At
// the end of the test, the cleanup fails the test for each builder that the
// test never sent.
func newBuiltRequestList(s *dokime.Core) *builtRequestList {
	list := &builtRequestList{}
	t := s.T()
	t.Cleanup(func() {
		// A test that failed or that Go skipped can stop before the send.
		if t.Failed() || t.Skipped() {
			return
		}
		list.mu.Lock()
		defer list.mu.Unlock()
		for _, r := range list.recs {
			if r.sent.Load() {
				continue
			}
			file, line := r.source()
			t.Errorf(
				"httpenv: the request %s %s from %s:%d was never sent: call Expect or Stream on the builder",
				r.method, r.path, file, line,
			)
		}
	})
	return list
}

// builtRequest is the record of a builder for trackUnsent.
type builtRequest struct {
	// sent is the target of the sent field of the builder.
	sent         atomic.Bool
	method, path string
	// pc is the program counter of the line that created the builder.
	pc [1]uintptr
}

func (r *builtRequest) source() (string, int) {
	frame, _ := runtime.CallersFrames(r.pc[:]).Next()
	return filepath.Base(frame.File), frame.Line
}

// builtRequestList holds the builders of a session. Workers of [dokime.SessionBase.Concurrent]
// create builders on their own goroutines, so a mutex guards the list.
type builtRequestList struct {
	mu   sync.Mutex
	recs []*builtRequest
}

// add appends the record of a new builder. If the list is full, add first
// removes the records of the sent builders. If more than half of the records
// stay, the list grows to twice its capacity. Each call thus takes constant
// time in the mean.
func (l *builtRequestList) add(rec *builtRequest) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if n := cap(l.recs); len(l.recs) == n {
		kept := slices.DeleteFunc(l.recs, func(r *builtRequest) bool { return r.sent.Load() })
		if len(kept) > n/2 {
			kept = slices.Grow(kept, n)
		}
		l.recs = kept
	}
	l.recs = append(l.recs, rec)
}

func (b *RequestBase[Self, R]) isRequestMixin() {}

func (b *RequestBase[Self, R]) bind(req Request, app *httpAppBase, self Self) {
	b.Request = req
	b.app = app
	b.Owner = self
	b.session = app.s
}

// WithName gives the request a readable name. Every failure message of the
// assertion chain of this request starts with this name.
func (b *RequestBase[Self, R]) WithName(name string) Self {
	b.name = name
	return b.Owner
}

// Header returns the request with the given header set to the given values.
// Without a value, Header removes the header. See [Request.Header].
func (b *RequestBase[Self, R]) Header(key string, values ...string) Self {
	b.Request = b.Request.Header(key, values...)
	return b.Owner
}

// Headers returns the request with all given headers added.
func (b *RequestBase[Self, R]) Headers(m map[string]string) Self {
	b.Request = b.Request.Headers(m)
	return b.Owner
}

// Query returns the request with the given query parameter set to the given
// values. Without a value, Query removes the parameter. See [Request.Query].
func (b *RequestBase[Self, R]) Query(key string, values ...string) Self {
	b.Request = b.Request.Query(key, values...)
	return b.Owner
}

// QueryParams returns the request with all given query parameters set. See
// [Request.QueryParams].
func (b *RequestBase[Self, R]) QueryParams[M Values](m M) Self {
	b.Request = b.Request.QueryParams(m)
	return b.Owner
}

// QueryString returns the request with the parameters of the given query
// string set. Each parameter overrides all values of a parameter with the
// same name.
func (b *RequestBase[Self, R]) QueryString(query string) Self {
	b.Request = b.Request.QueryString(query)
	return b.Owner
}

// PathParam returns the request with a value for the "{key}" parts of the
// path. The app encodes the value for a URL path. See [Request.PathParam].
func (b *RequestBase[Self, R]) PathParam(key, value string) Self {
	b.Request = b.Request.PathParam(key, value)
	return b.Owner
}

// Cookie returns the request with the given cookie in the Cookie header. The
// cookie replaces a cookie with the same name.
func (b *RequestBase[Self, R]) Cookie(name, value string) Self {
	b.Request = b.Request.Cookie(name, value)
	return b.Owner
}

// Cookies returns the request with each given cookie in the Cookie header.
func (b *RequestBase[Self, R]) Cookies(m map[string]string) Self {
	b.Request = b.Request.Cookies(m)
	return b.Owner
}

// BasicAuth returns the request with an HTTP Basic Authorization header.
func (b *RequestBase[Self, R]) BasicAuth(username, password string) Self {
	b.Request = b.Request.BasicAuth(username, password)
	return b.Owner
}

// Host returns the request with a new value for the Host header and for the
// authority of the request.
func (b *RequestBase[Self, R]) Host(host string) Self {
	b.Request = b.Request.Host(host)
	return b.Owner
}

// JSON returns the request with the body set to the given value encoded as
// JSON.
func (b *RequestBase[Self, R]) JSON(v any) Self {
	b.Request = b.Request.JSON(v)
	return b.Owner
}

// Body returns the request with the body set to the given value, as
// [Request.Body] does. A string or a []byte stays as it is. Body encodes every
// other value with [json.Marshal] or with the given marshaller.
func (b *RequestBase[Self, R]) Body(v any, marshaller ...func(any) ([]byte, error)) Self {
	b.Request = b.Request.Body(v, marshaller...)
	return b.Owner
}

// RawBody returns the request with the body set to the given bytes.
func (b *RequestBase[Self, R]) RawBody(data []byte) Self {
	b.Request = b.Request.RawBody(data)
	return b.Owner
}

// BodyStream returns the request with a body stream. See
// [Request.BodyStream].
func (b *RequestBase[Self, R]) BodyStream(open func() (io.Reader, error), size ...int64) Self {
	b.Request = b.Request.BodyStream(open, size...)
	return b.Owner
}

// Text returns the request with the body set to the given string. Text also
// sets Content-Type to "text/plain; charset=utf-8".
func (b *RequestBase[Self, R]) Text(s string) Self {
	b.Request = b.Request.Text(s)
	return b.Owner
}

// FormData returns the request with a URL-encoded form body. FormData also
// sets Content-Type to application/x-www-form-urlencoded. See
// [Request.FormData].
func (b *RequestBase[Self, R]) FormData[M Values](values M) Self {
	b.Request = b.Request.FormData(values)
	return b.Owner
}

// FormField returns the request with the given field set in a URL-encoded
// form body. Without a value, FormField removes the field. See
// [Request.FormField].
func (b *RequestBase[Self, R]) FormField(key string, values ...string) Self {
	b.Request = b.Request.FormField(key, values...)
	return b.Owner
}

// MultipartForm returns the request with a multipart/form-data body that
// contains the given fields.
func (b *RequestBase[Self, R]) MultipartForm(fields ...MultipartField) Self {
	b.Request = b.Request.MultipartForm(fields...)
	return b.Owner
}

// With applies each given function to the request in the given order and
// returns the request. If a function is nil, the send fails the test and stops
// it.
func (b *RequestBase[Self, R]) With(fns ...func(Request) Request) Self {
	for _, fn := range fns {
		if fn == nil {
			b.Request.err = errors.Join(b.Request.err, errors.New("httpenv: With: function must not be nil"))
			continue
		}
		b.Request = fn(b.Request)
	}
	return b.Owner
}

// Expect sends the request and binds the response into a new R value.
func (b *RequestBase[Self, R]) Expect(opts ...SendOption) R {
	b.app.s.Reporter().Helper()
	b.markSent()
	resp, _ := b.app.exchange(b.Request, false, opts)
	return bindResponse[R](resp, b.names())
}

// Stream sends the request and returns the response when its head arrives. The
// test reads the body from the [StreamResponse] while the handler writes it.
func (b *RequestBase[Self, R]) Stream(opts ...SendOption) *StreamResponse[R] {
	b.app.s.Reporter().Helper()
	b.markSent()
	resp, finish := b.app.exchange(b.Request, true, opts)
	stream := newStreamResponse[R](resp, b.names())
	stream.finish = finish
	b.app.s.T().Cleanup(stream.Close)
	return stream
}

// Upgrade sends a request that asks the server to switch protocols. Upgrade
// returns the response when its head arrives. See [Upgraded].
func (b *RequestBase[Self, R]) Upgrade(opts ...SendOption) *Upgraded {
	b.app.s.Reporter().Helper()
	b.markSent()
	resp, finish := b.app.exchange(b.Request, true, opts)
	up := newUpgraded(resp, b.names(), finish)
	b.app.s.T().Cleanup(up.Close)
	return up
}

// names returns the names for the failure chain of a send from this builder.
func (b *RequestBase[Self, R]) names() []string {
	if b.name != "" {
		return []string{b.name}
	}
	return nil
}

// DefaultRequest is the builder without extensions. R is the response type, so
// an app can have response assertions of its own with the default builder.
type DefaultRequest[R ResponseMixin] struct {
	RequestBase[*DefaultRequest[R], R]
}

// ResponseMixin is the type constraint for the response types of
// [AppOf]. Only a type that embeds [ResponseBase] implements it.
type ResponseMixin interface {
	isResponseMixin()
}

// ResponseBase has the assertion methods that all response types share. Each
// response struct must embed ResponseBase[*Self]. The assertions on a response
// share 1 failure [assertion.Chain], so after a failed assertion, the later
// assertions do nothing.
type ResponseBase[Self ResponseMixin] struct {
	defaultSent

	// Response is the response value.
	Response *Response

	// Owner is the composite response. The methods of a mixin return it.
	Owner Self
	// Chain is the failure chain that all assertions on the response share.
	Chain *assertion.Chain

	// mixin is the base for the mixins of all protocols.
	mixin ext.MixinBase[Self]
}

func (b *ResponseBase[Self]) bind(resp *Response, chain *assertion.Chain, self Self) {
	b.Response = resp
	b.Owner = self
	b.Chain = chain
	b.defaultSent = defaultSent{resp: resp, chain: chain}
	b.mixin = ext.MixinBase[Self]{Payload: &resp.Payload, Owner: self, Chain: chain}
}

func (b *ResponseBase[Self]) isResponseMixin() {}

// Span returns the span of the request: the unit of work that the handler
// did for this request. The assertions of the span see only the outbound calls
// of this request.
//
// If the response has no span, Span fails the test and stops it. A response
// from an outbound call, from a hook, or from an app with
// [WithoutSessionHeader] has no span.
func (b *ResponseBase[Self]) Span() *SpanOf[Self] {
	b.Response.T.Helper()
	switch {
	case b.Response.serverAt:
		b.Response.T.Fatalf("httpenv: Span: this response has no span: the app of ServerAt " +
			"sends to a server that is not a server of dokime, so dokime cannot attribute " +
			"the calls of the application to a request. Check the calls of the session instead")
		return nil
	case b.Response.span == nil:
		b.Response.T.Fatalf("httpenv: Span: this response has no span: dokime attributes outbound calls " +
			"only to a request from Send with the session header")
		return nil
	}
	return &SpanOf[Self]{Span: b.Response.span, t: b.Response.T}
}

// Calls returns the HTTP calls of this request that match the pattern. It is
// short for Span().Calls(pattern). The pattern has the form of
// [EgressOf.Calls].
func (b *ResponseBase[Self]) Calls(pattern string) *HTTPCallSetOf[Self] {
	b.Response.T.Helper()
	return b.Span().Calls(pattern)
}

// Status checks that the response has the given HTTP status code.
func (b *ResponseBase[Self]) Status(want int) Self {
	b.Response.T.Helper()
	checkStatus(b.Chain, b.Response, want)
	return b.Owner
}

// Header checks that the response header has the given value.
func (b *ResponseBase[Self]) Header(key, want string) Self {
	b.Response.T.Helper()
	checkHeader(b.Chain, b.Response, key, want)
	return b.Owner
}

// ContentType checks that the Content-Type header has the given media type,
// for example "application/json". ContentType ignores the parameters of the
// header and the case of the media type. To compare the full header value, use
// [ResponseBase.Header].
func (b *ResponseBase[Self]) ContentType(mediaType string) Self {
	b.Response.T.Helper()
	checkContentType(b.Chain, b.Response, mediaType)
	return b.Owner
}

// checkContentType is the ContentType assertion of [ResponseBase] and
// [StreamResponse].
func checkContentType(chain *assertion.Chain, resp *Response, want string) {
	if chain.Failed() {
		return
	}
	header := resp.Raw.Header.Get("Content-Type")
	got, _, err := mime.ParseMediaType(header)
	if err != nil {
		got = header
	}
	if !strings.EqualFold(got, strings.TrimSpace(want)) {
		resp.T.Helper()
		chain.Derive(fmt.Sprintf("ContentType(%s)", want)).Failf(
			"assert", "expected media type %q, got Content-Type %q", want, header,
		)
	}
}

// checkStatus is the Status assertion of [ResponseBase] and [StreamResponse].
func checkStatus(chain *assertion.Chain, resp *Response, want int) {
	if chain.Failed() {
		return
	}
	if got := resp.Raw.StatusCode; got != want {
		resp.T.Helper()
		chain.Derive(fmt.Sprintf("Status(%d)", want)).Failf(
			"assert", "expected %d, got %d", want, got,
		)
	}
}

// checkHeader is the Header assertion of [ResponseBase] and [StreamResponse].
func checkHeader(chain *assertion.Chain, resp *Response, key, want string) {
	if chain.Failed() {
		return
	}
	if got := resp.Raw.Header.Get(key); got != want {
		resp.T.Helper()
		chain.Derive(fmt.Sprintf("Header(%s)", key)).Failf(
			"assert", "expected %q, got %q", want, got,
		)
	}
}

// Body returns the bytes of the response body. Do not change the slice,
// because the failure message reads from the same underlying array.
func (b *ResponseBase[Self]) Body() []byte { return b.Response.Body }

// String returns the response body as a string.
func (b *ResponseBase[Self]) String() string { return b.Response.String() }

// Raw returns the [*http.Response] of the response.
func (b *ResponseBase[Self]) Raw() *http.Response { return b.Response.Raw }

// Match returns the matches of the regular expression in the response body,
// as a [assertion.MatchSet]. Its assertions return the response:
//
//	resp.Match(`id=\d+`).Count(2)
//	token := resp.Match(`token=(\w+)`).First().Group(1)
//
// If the expression is not valid, Match panics.
func (b *ResponseBase[Self]) Match(expr string) *assertion.MatchSet[Self] {
	return assertion.NewMatchSet(b.Owner, b.Chain, b.Response.Body, expr)
}

// As decodes the response body into the given value. The default decode
// function is [json.Unmarshal].
//
// If the decode fails, or if an assertion on this response failed before, As
// fails the test and stops it. Without the stop, the code after As reads zero
// values.
func (b *ResponseBase[Self]) As(dest any, unmarshaller ...func([]byte, any) error) Self {
	b.Response.T.Helper()
	b.Chain.Decode("As", func() error {
		u := json.Unmarshal
		if len(unmarshaller) > 0 {
			u = unmarshaller[0]
		}
		if err := u(b.Response.Body, dest); err != nil {
			return fmt.Errorf("failed to parse response body into %T: %w", dest, err)
		}
		return nil
	})
	return b.Owner
}

// CheckFunc is an assertion on an HTTP response that you give to
// [ResponseBase.Check]. It returns an error if the response is incorrect. An
// assertion that reads only the body is a [assertion.PayloadCheck], which works
// with every protocol.
type CheckFunc = func(*Response) error

// Check calls each given function in the given order. A function is a
// [CheckFunc] or a [assertion.PayloadCheck]. All functions of 1 call have the
// same type. If a function returns an error, Check fails the test with the
// message of the error and calls no more functions.
func (b *ResponseBase[Self]) Check[F CheckFunc | assertion.PayloadCheck](fns ...F) Self {
	b.Response.T.Helper()
	switch fns := any(fns).(type) {
	case []CheckFunc:
		b.Chain.Check(b.Response, fns...)
	case []assertion.PayloadCheck:
		b.Chain.Check(&b.Response.Payload, fns...)
	}
	return b.Owner
}

// DefaultResponse is the response without extensions. To check the body,
// decode the body into a Go value with [ResponseBase.As]. For assertions with
// a JSON path, embed the mixin from [github.com/sollniss/dokime/x/jsonq].
type DefaultResponse struct {
	ResponseBase[*DefaultResponse]
}

// bindResponse creates a new composite response R over a new failure chain.
func bindResponse[R ResponseMixin](resp *Response, names []string) R {
	return bindResponseChain[R](resp, assertion.NewChain(resp.T, names...).WithDetail(detailOf(resp)))
}

// bindResponseChain creates a new composite response R over the given chain.
// The assertions on R thus share the failure state with earlier assertions on
// the chain.
func bindResponseChain[R ResponseMixin](resp *Response, chain *assertion.Chain) R {
	return ext.Compose(func(b *ResponseBase[R], self R) *ext.MixinBase[R] {
		b.bind(resp, chain, self)
		return &b.mixin
	})
}

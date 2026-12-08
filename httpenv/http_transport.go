// This file contains the transport chain of the client of an App.

package httpenv

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"slices"
	"sync"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/ext"
)

// WithTransportWrapper wraps the HTTP transport of the app with your own
// [http.RoundTripper]. The wrapper that you register first sees the request
// first. The wrappers see the headers that the [WithBeforeRequest] hooks add.
func WithTransportWrapper(wrap func(base http.RoundTripper) http.RoundTripper) Option {
	return AppOptionFunc(func(c *AppConfig) error {
		if wrap == nil {
			return errors.New("httpenv: WithTransportWrapper: wrap function must not be nil")
		}
		c.transportWrappers = append(c.transportWrappers, wrap)
		return nil
	})
}

// wrapClientTransport sets the transport chain on the client of the app. A
// request goes through the parts of the chain in this order:
//
//   - hooksTransport. The chain contains it only if the app has hooks.
//   - The wrappers from WithTransportWrapper, in the order of the options.
//   - sessionPropagator.
//   - The transport that the client had before this function.
func wrapClientTransport(app *httpAppBase, cfg *AppConfig, conns *connSessions) {
	rt := app.client.Transport
	if rt == nil {
		rt = http.DefaultTransport
	}
	rt = &sessionPropagator{base: rt, noHeader: cfg.noSessionHeader, conns: conns}
	// Wrap in the reverse order, so the first registered wrapper gets the
	// request first.
	for i, wrap := range slices.Backward(cfg.transportWrappers) {
		rt = wrap(rt)
		if rt == nil {
			panic(fmt.Sprintf(
				"httpenv: WithTransportWrapper: wrapper %d returned a nil RoundTripper", i),
			)
		}
	}
	if len(cfg.hooks.beforeRequest) > 0 || len(cfg.hooks.afterRequest) > 0 {
		rt = &hooksTransport{base: rt, app: app}
	}
	app.client.Transport = rt
}

// sendFlags are the marks of an HTTP send in the request context. The type has
// 1 byte, so the context holds it without an allocation.
type sendFlags uint8

const (
	// sendNoHooks marks a request of a send. The send runs the hooks itself,
	// so hooksTransport must not run them again.
	sendNoHooks sendFlags = 1 << iota
	sendNoRedirects
)

func sendFlagsOf(ctx context.Context) sendFlags {
	f, _ := ext.RequestValue[sendFlags](ctx)
	return f
}

// ContextWithoutHooks returns a context for a request that you send through
// [AppOf.Client]. For this request, the client does not run the
// [WithBeforeRequest] and [WithAfterRequest] hooks. Use it for a stream
// response, because a [WithAfterRequest] hook causes the transport to buffer
// the full body.
func ContextWithoutHooks(ctx context.Context) context.Context {
	return ext.RequestContext(ctx, nil, nil, sendFlagsOf(ctx)|sendNoHooks)
}

// hooksTransport runs the [WithBeforeRequest] and [WithAfterRequest] hooks of
// the app for requests that [httpAppBase.exchange] did not create. An external
// request holds no state of a send, so the hooks receive the session that the
// app had when newHTTPApp created the app.
type hooksTransport struct {
	base http.RoundTripper
	app  *httpAppBase
}

func (h *hooksTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if sendFlagsOf(r.Context())&sendNoHooks != 0 {
		return h.base.RoundTrip(r)
	}

	// A request that a hook sends does not run the hooks again.
	hookApp := *h.app
	hookApp.skipHooks = true

	for _, hook := range h.app.hooks.beforeRequest {
		hook(&hookApp, r)
	}

	res, err := h.base.RoundTrip(r)
	if err != nil || len(h.app.hooks.afterRequest) == 0 {
		return res, err
	}

	// After a 101 Switching Protocols response, the body is the connection of
	// the new protocol. A read to its end waits until the connection closes,
	// so the hooks get the response without a body.
	if res.StatusCode == http.StatusSwitchingProtocols {
		resp := &Response{
			T:        hookApp.s.Reporter(),
			Request:  Request{},
			Raw:      res,
			renderer: hookApp.failureRenderer,
		}
		resp.setUpgraded()
		for _, hook := range h.app.hooks.afterRequest {
			hook(&hookApp, r, resp)
		}
		return res, nil
	}

	body, readErr := readBody(res)
	_ = res.Body.Close()
	if readErr != nil {
		return nil, fmt.Errorf("httpenv: hooks transport: read response body: %w", readErr)
	}
	res.Body = io.NopCloser(bytes.NewReader(body))
	resp := &Response{
		T:        hookApp.s.Reporter(),
		Request:  Request{},
		Body:     body,
		Raw:      res,
		renderer: hookApp.failureRenderer,
	}
	for _, hook := range h.app.hooks.afterRequest {
		hook(&hookApp, r, resp)
	}
	// A hook can read Raw.Body, so set a new reader for the external caller.
	res.Body = io.NopCloser(bytes.NewReader(body))
	return res, nil
}

// sessionHeader holds the ID of the session that sends a request through the
// test client. The handler wrapper on the server removes the header before the
// handler of the application runs.
const sessionHeader = "Dokime-Session"

// spanHeader holds the ID of the [dokime.Span] of a request that the test
// sends, under the same rules as sessionHeader.
const spanHeader = "Dokime-Span"

// withSessionHeaders returns a copy of h with the session and span headers
// that are not "". The copy shares the value slices of h. Their capacity is
// their length, so an append to the copy does not change h.
func withSessionHeaders(h http.Header, session, span string) http.Header {
	c := make(http.Header, len(h)+2) //nolint:mnd // The session header and the span header.
	for k, vs := range h {
		c[k] = slices.Clip(vs)
	}
	vals := [...]string{session, span}
	if session != "" {
		c[sessionHeader] = vals[0:1:1]
	}
	if span != "" {
		c[spanHeader] = vals[1:2:2]
	}
	return c
}

// sessionPropagator is the last part of the transport chain of every app
// client. It tells the server in 2 ways which session sent a request:
//
//   - The session header works with every HTTP version.
//   - Without the session header, the connection map records the local address
//     of the connection. This way works only because HTTP/1.1 serves only 1
//     request on a connection at a time.
//
// If the context of a request holds no session, sessionPropagator does not
// change the request.
type sessionPropagator struct {
	base     http.RoundTripper
	noHeader bool
	conns    *connSessions
}

// connSessions maps the address of a client connection to the session that
// sent the last request on that connection. Each app has its own map, because
// the in-process listeners of 2 apps give the same addresses to their
// connections.
type connSessions struct {
	m sync.Map // Local address string to the session ID string.
}

// record sets the session of a connection. If the map already holds this
// session for the address, record does not write, so a reused connection needs
// no allocation.
func (c *connSessions) record(addr, id string) {
	if v, ok := c.m.Load(addr); ok && v == id {
		return
	}
	c.m.Store(addr, id)
}

// forget removes the connections of a session, so a later request on such a
// connection does not get a session that ended.
func (c *connSessions) forget(id string) {
	c.m.Range(func(addr, v any) bool {
		if v == id {
			c.m.CompareAndDelete(addr, id)
		}
		return true
	})
}

// appConns holds the connection maps of all apps of a session tree. At the
// end of a sub-session, it removes the connections of the sub-session from each map.
type appConns struct {
	mu   sync.Mutex
	maps []*connSessions
}

func newAppConns(*dokime.Core) *appConns { return &appConns{} }

// CleanupSubSession implements [ext.SubSessionCleaner].
func (a *appConns) CleanupSubSession(child dokime.Session) {
	a.mu.Lock()
	maps := slices.Clone(a.maps)
	a.mu.Unlock()
	for _, c := range maps {
		c.forget(dokime.CoreOf(child).ID())
	}
}

func (a *appConns) add(c *connSessions) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.maps = append(a.maps, c)
}

func (c *connSessions) lookup(addr string) (string, bool) {
	v, ok := c.m.Load(addr)
	if !ok {
		return "", false
	}
	return v.(string), true //nolint:errcheck // The map holds only strings.
}

func (p *sessionPropagator) RoundTrip(r *http.Request) (*http.Response, error) {
	id, spanID := ext.IDs(r.Context())
	if id == "" {
		return p.base.RoundTrip(r)
	}
	var sent *http.Request
	if p.noHeader {
		trace := &httptrace.ClientTrace{
			GotConn: func(info httptrace.GotConnInfo) {
				if info.Conn != nil {
					p.conns.record(info.Conn.LocalAddr().String(), id)
				}
			},
		}
		sent = r.WithContext(httptrace.WithClientTrace(r.Context(), trace))
	} else {
		// The header map of the caller must not change.
		sent = r.WithContext(r.Context())
		sent.Header = withSessionHeaders(r.Header, id, spanID)
	}
	res, err := p.base.RoundTrip(sent)
	// A real transport returns the request of the caller in res.Request, not
	// the copy with the session headers or the trace.
	if res != nil {
		res.Request = r
	}
	return res, err
}

// takeSessionHeaders removes the session header and the span header from h
// and returns their values.
func takeSessionHeaders(h http.Header) (id, spanID string) {
	if id = h.Get(sessionHeader); id != "" {
		h.Del(sessionHeader)
	}
	if spanID = h.Get(spanHeader); spanID != "" {
		h.Del(spanHeader)
	}
	return id, spanID
}

// attachSessionContext wraps the app handler, so that the context of each
// request holds the session and the span of the request. For a request without
// the session header, the wrapper reads the session from the connection map.
// The connection map holds no span. root resolves the IDs.
func attachSessionContext(root *dokime.Core, conns *connSessions, stripHeader bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var id, spanID string
		if stripHeader {
			id, spanID = takeSessionHeaders(r.Header)
			if id != "" {
				if _, known := ext.SessionByID(root, id); known {
					conns.record(r.RemoteAddr, id)
				} else {
					id = ""
				}
			}
		}
		if id == "" {
			id, _ = conns.lookup(r.RemoteAddr)
		}
		if id != "" || spanID != "" {
			r = r.WithContext(ext.Attach(r.Context(), root, id, spanID))
		}
		defer ext.StartHandlerRegion(r.Context())()
		defer ext.LabelGoroutine(r.Context())()
		next.ServeHTTP(w, r)
	})
}

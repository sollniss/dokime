// This file contains the state of the HTTP egress: the settings of an
// environment in egressConfig, and the state of 1 session tree in
// egressState.

package httpenv

import (
	"net/http"
	"slices"
	"sync"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/ext"
)

// egressConfig holds the settings of the HTTP egress of an environment. It is
// immutable after the creation of the environment.
type egressConfig struct {
	// upstreams holds the fake upstreams of [WithUpstream] by host, because
	// HTTP selects an upstream by the host of the URL, not by the name.
	upstreams map[string]registeredHTTPUpstream
	// fallback receives the outbound requests that no rule and no upstream
	// match. If fallback is nil, an unmatched request fails the test.
	fallback http.RoundTripper
	fakes    fakeUpstreamConfig
}

// fakeUpstreamConfig holds the protocol settings of the fake upstreams of an
// environment.
type fakeUpstreamConfig struct {
	plainHTTP bool
	noHTTP2   bool
}

// egressState is the state of the HTTP egress of 1 session tree. The sub-sessions
// and the workers of a top-level test share it.
type egressState struct {
	// root is the session of the top-level test. The servers of the fakes
	// stop when the top-level test ends.
	root *dokime.Core
	// rec records the calls in the call log of all protocols, so the log has
	// 1 order for all protocols.
	rec    *dokime.Recorder
	cfg    *egressConfig
	client http.Client

	mu sync.Mutex
	// rules is copy-on-write, so a reader keeps the slice from the lock
	// without a copy.
	rules []*EgressRule
	// servers holds the servers of the fake handlers. The key is the host of a
	// registered upstream or the rule.
	servers map[any]*fakeServer
	// renderer is the failure renderer of the assertions on calls. The first
	// app of the tree that has a failure renderer sets it, because the calls
	// can have only 1 failure renderer.
	renderer FailureRenderer
}

func egressOf(s *dokime.Core) *egressState {
	return ext.TreeValue(s, newEgressState)
}

func newEgressState(s *dokime.Core) *egressState {
	cfg, ok := dokime.EnvValue[*egressConfig](s)
	if !ok {
		cfg = &egressConfig{}
	}
	es := &egressState{root: s, rec: s.Recorder(), cfg: cfg, servers: make(map[any]*fakeServer)}
	es.client.Transport = &egressTransport{es: es}
	return es
}

// CleanupSubSession removes the rules that the sub-session added. It removes
// the rules by owner, not by position, because parallel sub-sessions can end
// in any order. The calls stay, because the assertions of the parent must see
// all calls.
func (es *egressState) CleanupSubSession(child dokime.Session) {
	es.mu.Lock()
	defer es.mu.Unlock()
	es.rules = withoutRules(es.rules, func(r *EgressRule) bool { return r.owner == dokime.CoreOf(child).ID() })
}

// withoutRules returns the rules without the rules that drop selects. It
// never writes into the underlying array of the given slice, because the rule
// slices are copy-on-write.
func withoutRules[T any](rules []T, drop func(T) bool) []T {
	if !slices.ContainsFunc(rules, drop) {
		return rules
	}
	return slices.DeleteFunc(slices.Clone(rules), drop)
}

// serve answers a request with a handler that runs on the server of a fake for
// a key. The handler sees the request that the application sent.
//
// The session ID and the span ID go to the handler in headers, as over a real
// network. Nothing else from the context of the application reaches the
// handler.
func (es *egressState) serve(
	key any, handler http.Handler, req *http.Request,
) (*http.Response, error) {
	srv := es.server(key, handler)
	return srv.transportFor(req).RoundTrip(es.serverRequest(req))
}

// serverRequest returns the copy of the request that serve sends to the
// server of a fake upstream. The copy has its own header map. It shares the
// trailer map, because the application can set a trailer until the end of
// the body, and the transport sends the trailers that the map holds then.
func (es *egressState) serverRequest(req *http.Request) *http.Request {
	r := req.WithContext(req.Context())
	if es.cfg.fakes.plainHTTP {
		u := *req.URL
		u.Scheme = schemeHTTP
		r.URL = &u
	}
	// A fake that calls another upstream records that call for the same span.
	session, spanID := ext.IDs(req.Context())
	r.Header = withSessionHeaders(req.Header, session, spanID)
	return r
}

// server returns the server of a fake for a key. If the key has no server
// yet, server creates it.
func (es *egressState) server(key any, handler http.Handler) *fakeServer {
	es.mu.Lock()
	defer es.mu.Unlock()
	if srv, ok := es.servers[key]; ok {
		return srv
	}
	// The endpoint of a registered upstream has the name of the upstream, so
	// the faults of netfault for that name apply.
	var name string
	var hosts []string
	if host, ok := key.(string); ok {
		name, hosts = es.cfg.upstreams[host].name, []string{host}
	}
	n := ext.NetworkFor(es.root)
	ep, err := n.Listen(name, hosts...)
	if err != nil {
		panic(err.Error())
	}
	srv := newFakeServer(
		ext.BaseContext(es.root), es.root.T(), n, ep, attachUpstreamSession(es.root, handler), es.cfg.fakes,
	)
	es.servers[key] = srv
	return srv
}

// attachUpstreamSession wraps the handler of a fake upstream, so the request
// context of the handler holds the session from the session header. Unlike
// attachSessionContext, attachUpstreamSession does not find the session from
// the connection.
func attachUpstreamSession(root *dokime.Core, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id, spanID := takeSessionHeaders(r.Header); id != "" || spanID != "" {
			r = r.WithContext(ext.Attach(r.Context(), root, id, spanID))
		}
		defer ext.LabelGoroutine(r.Context())()
		next.ServeHTTP(w, r)
	})
}

// httpHost returns the host of the HTTP upstream with a name.
func (es *egressState) httpHost(name string) (string, bool) {
	// The upstreams are immutable after the creation of the environment.
	for host, u := range es.cfg.upstreams {
		if u.name == name {
			return host, true
		}
	}
	return "", false
}

func (es *egressState) addRule(r *EgressRule) {
	es.mu.Lock()
	defer es.mu.Unlock()
	// With slices.Clip, append allocates a new slice, so concurrent readers keep their slice.
	es.rules = append(slices.Clip(es.rules), r)
}

// adoptRenderer keeps the first failure renderer that is not nil.
func (es *egressState) adoptRenderer(r FailureRenderer) {
	if r == nil {
		return
	}
	es.mu.Lock()
	defer es.mu.Unlock()
	if es.renderer == nil {
		es.renderer = r
	}
}

func (es *egressState) failureRenderer() FailureRenderer {
	es.mu.Lock()
	defer es.mu.Unlock()
	return es.renderer
}

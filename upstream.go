// This file contains the generic registry of upstreams: the options that
// register an upstream, and the open function. The root module imports only
// the standard library, so the registry is generic over the handle type. The
// design is the same as the design of the store registry (store.go), except
// for the key. [WithUpstream] gives the reason.

package dokime

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"

	"github.com/sollniss/dokime/internal/engine"
	"github.com/sollniss/dokime/statement"
)

// Upstream returns the typed handle of the upstream with the name. If the
// handle is not open yet, Upstream opens it.
//
// If no upstream has the name, or if H is not the handle type, Upstream
// panics. If the open function of the upstream fails, Upstream fails the test
// and stops it.
func (api sessionAPI) Upstream[H any](name string) UpstreamHandle[H] {
	s := api.c
	s.t.Helper()
	u, ok := s.upstreams.lookup(name)
	if !ok {
		panic(fmt.Sprintf(
			"dokime: Upstream: no upstream registered as %q; registered: %s",
			name, s.upstreams.registry.Registered(),
		))
	}
	if want := reflect.TypeFor[H](); u.handleType != want {
		panic(fmt.Sprintf(
			"dokime: Upstream(%q): handle type mismatch: registered=%s requested=%s",
			name, u.handleType, want,
		))
	}
	raw, err := s.upstreams.handle(u)
	if err != nil {
		s.t.Fatalf("dokime: Upstream(%q): open failed: %s", name, err.Error())
		return UpstreamHandle[H]{}
	}
	h, ok := raw.(H)
	if !ok {
		panic(fmt.Sprintf(
			"dokime: Upstream(%q): opened handle is %T, expected %s",
			name, raw, reflect.TypeFor[H](),
		))
	}
	// The recorder writes the calls under the registered name, not the alias,
	// so the handle keeps that name for Calls.
	return UpstreamHandle[H]{s: s, name: u.name, Ref: h}
}

// UpstreamHandle is the typed handle of a registered upstream in 1 test.
// [Core.Upstream] returns it.
type UpstreamHandle[H any] struct {
	s    *Core
	name string
	// Ref is the handle that the adapter opened for this test. Give this value
	// to the application. Do not change it.
	Ref H
}

// Name returns the name of the upstream.
func (h UpstreamHandle[H]) Name() string { return h.name }

// Calls returns the calls to this upstream that match the pattern. The
// adapter of the upstream sets the pattern syntax with [WithMatcher].
//
// If the upstream has no pattern parser or the pattern is invalid, Calls
// panics.
func (h UpstreamHandle[H]) Calls(pattern string) *CallSet {
	h.s.t.Helper()
	u, ok := h.s.upstreams.lookup(h.name)
	if !ok {
		panic(fmt.Sprintf("dokime: Upstream: no upstream registered as %q", h.name))
	}
	if u.parse == nil {
		panic(fmt.Sprintf(
			"dokime: Upstream(%q).Calls: this upstream registered no pattern parser; "+
				"use CallsMatching with a dokime.CallMatcher", h.name,
		))
	}
	m, err := u.parse(pattern)
	if err != nil {
		panic(err.Error())
	}
	return h.CallsMatching(m)
}

// CallsMatching returns the calls to this upstream that the matcher selects.
// CallsMatching does not use the patterns of the upstream.
func (h UpstreamHandle[H]) CallsMatching(m CallMatcher) *CallSet {
	h.s.t.Helper()
	return newCallSet(h.s, h.name, m)
}

// WithUpstream registers a fake upstream with a name. The type parameter H is
// the type of the handle of the upstream in each test. The open function runs
// only when a test first calls [Core.Upstream] for this name.
//
// The lookup of an upstream uses only its name. All protocols share 1
// namespace. So an HTTP upstream and a gRPC upstream with the same name give
// an error.
func WithUpstream[H any](
	name string,
	open UpstreamOpen[H],
	opts ...UpstreamOption,
) EnvironmentOption {
	return EnvironmentOptionFunc(func(c *EnvironmentConfig) error {
		if name == "" {
			return errors.New("dokime: WithUpstream: name must not be empty")
		}
		if open == nil {
			return fmt.Errorf("dokime: WithUpstream: open must not be nil for %q", name)
		}
		uc := &UpstreamConfig{}
		for _, opt := range opts {
			if err := opt.ApplyUpstream(uc); err != nil {
				return err
			}
		}
		if uc.cfg.name != "" {
			name = uc.cfg.name
		}
		if err := engine.RegisterUpstream(&c.configState, name, uc.cfg.aliases); err != nil {
			return err
		}
		if c.base.upstreams == nil {
			c.base.upstreams = make(map[string]registeredUpstream)
		}
		c.base.upstreams[name] = registeredUpstream{
			name:       name,
			handleType: reflect.TypeFor[H](),
			// The registry keeps the open function without the type H.
			open: func(t *testing.T, c *UpstreamContext) (any, error) {
				return open(t, c)
			},
			parse: uc.cfg.parse,
		}
		return nil
	})
}

// WithMatcher sets the pattern parser that [UpstreamHandle.Calls] uses for the
// upstream. Without this option, [UpstreamHandle.Calls] panics. Use
// [UpstreamHandle.CallsMatching] with a [CallMatcher] instead.
func WithMatcher(parse func(pattern string) (CallMatcher, error)) UpstreamOption {
	return UpstreamOptionFunc(func(c *UpstreamConfig) error {
		if parse == nil {
			return errors.New("dokime: WithMatcher: parse must not be nil")
		}
		c.cfg.parse = parse
		return nil
	})
}

// UpstreamOption changes an upstream that [WithUpstream] registers. An external
// package implements this interface with its own type or with
// [UpstreamOptionFunc].
type UpstreamOption interface {
	ApplyUpstream(*UpstreamConfig) error
}

// The options of type [UpstreamOption].
func _() {
	_ = []UpstreamOption{
		WithName(""),
		WithAliases(),
		WithMatcher(nil),
	}
}

// UpstreamOptionFunc is a function that implements [UpstreamOption].
type UpstreamOptionFunc func(*UpstreamConfig) error

// ApplyUpstream calls the function with the configuration.
func (fn UpstreamOptionFunc) ApplyUpstream(c *UpstreamConfig) error { return fn(c) }

// UpstreamConfig is the value that [UpstreamOption.ApplyUpstream] changes. An
// external package cannot set the value directly. To change the value, call the
// ApplyUpstream method of an option from dokime.
type UpstreamConfig struct {
	cfg upstreamConfig
}

// NewUpstreamConfig returns an empty configuration. A protocol package that
// registers an upstream with its own function applies the options to it to
// read the name and the aliases. The package then gives the options to
// [WithUpstream] as it received them.
func NewUpstreamConfig() *UpstreamConfig { return &UpstreamConfig{} }

// Name returns the name that a [WithName] option set on this configuration,
// or "".
func (c *UpstreamConfig) Name() string { return c.cfg.name }

// Aliases returns the aliases that the [WithAliases] options added to this
// configuration.
func (c *UpstreamConfig) Aliases() []string { return c.cfg.aliases }

// UpstreamOpen creates the handle that the application uses to connect to an
// upstream in 1 test. The handle is the value that the protocol needs.
//
// The open function runs at most once in each top-level test, when the test
// first gets the upstream. The open function receives that test and an
// [UpstreamContext]. Register a cleanup with [UpstreamContext.Cleanup]. The
// cleanup runs when the top-level test ends, also if a sub-session opened the
// handle.
type UpstreamOpen[H any] func(t *testing.T, c *UpstreamContext) (H, error)

// UpstreamContext is the value that an [UpstreamOpen] receives.
type UpstreamContext struct {
	name string
	s    *Core
	rec  *Recorder
}

// Name returns the name of the upstream that the open function opens.
func (c *UpstreamContext) Name() string { return c.name }

// Session returns the root session as a [Session]. A package gets the Core of
// the session with [CoreOf].
func (c *UpstreamContext) Session() Session { return c.s.FactoryContext() }

// Cleanup registers a function that runs when the top-level test ends.
func (c *UpstreamContext) Cleanup(fn func()) { c.s.t.Cleanup(fn) }

// Recorder returns the recorder that this upstream writes its calls to.
func (c *UpstreamContext) Recorder() *Recorder { return c.rec }

type upstreamConfig struct {
	// name is the name from [WithName]. If it is not empty, it replaces the
	// name argument of WithUpstream.
	name    string
	aliases []string
	parse   func(pattern string) (CallMatcher, error)
}

// upstreamOpenFunc is the form of [UpstreamOpen] without a type parameter.
type upstreamOpenFunc func(t *testing.T, c *UpstreamContext) (any, error)

// registeredUpstream is immutable, so every test of the environment shares it.
// The engine keeps the name and the aliases, see engine.Upstreams.
type registeredUpstream struct {
	name       string
	handleType reflect.Type
	open       upstreamOpenFunc
	parse      func(pattern string) (CallMatcher, error)
}

// upstreamOpen is a call to an open function that did not end yet. The handle
// method writes the result before it closes the done channel.
type upstreamOpen struct {
	done chan struct{}
	h    any
	err  error
}

// upstreamState holds the recorder, the map of HTTP upstreams, and the open
// handles of a top-level test. All sub-sessions and [SessionBase.Concurrent] workers share
// it, because the application gets its handles only once, in the factory. A
// sub-session uses a mark to limit its assertions.
//
// All protocols share 1 recorder, so the call log has 1 order for all calls.
type upstreamState struct {
	// observers holds the observers of [WithObserver]. record calls them for
	// each call.
	observers []*Observer
	mu        sync.Mutex
	// root is the root session. The state opens upstreams with this session, so a
	// handle that a sub-session opens first stays open until the top-level test
	// ends.
	root *Core
	t    TestingT
	tb   testing.TB
	// upstreams has a key for each registered name. The registry maps the
	// names and the aliases to the registered names.
	upstreams map[string]registeredUpstream
	registry  *engine.Upstreams
	handles   map[string]any
	// opening holds the calls to open functions that did not end yet, so a
	// second goroutine waits for the first call.
	opening map[string]*upstreamOpen
	calls   []*Call

	// storeRules is copy-on-write: a change never writes into the underlying
	// array of the old slice. A reader thus keeps the slice that it read under
	// the lock, without a copy.
	storeRules []*StoreRule
}

func newUpstreamState(upstreams map[string]registeredUpstream, registry *engine.Upstreams) *upstreamState {
	return &upstreamState{
		upstreams: upstreams,
		registry:  registry,
		handles:   make(map[string]any),
		opening:   make(map[string]*upstreamOpen),
	}
}

// bindRoot gives the root session to the state. The session holds the state, so
// the state exists before the session. Only the first call has an effect.
func (st *upstreamState) bindRoot(core *Core) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.root == nil {
		st.root = core
		st.t = core.t
		st.tb = core.t.T
	}
}

// activeT returns the handle of the sub-session that runs now at the lowest level.
// The application got its handles from the root session, so the root session
// cannot tell which sub-session caused a call.
func (st *upstreamState) activeT() TestingT {
	st.mu.Lock()
	root, t := st.root, st.t
	st.mu.Unlock()
	if s := causeOf(context.Background(), root); s != nil {
		return s.t
	}
	return t
}

// lookup returns the upstream with the name or the alias. The registry and
// the upstreams do not change after the options, so lookup takes no lock.
func (st *upstreamState) lookup(name string) (registeredUpstream, bool) {
	registered, ok := st.registry.Name(name)
	if !ok {
		return registeredUpstream{}, false
	}
	u, ok := st.upstreams[registered]
	return u, ok
}

// handle returns the handle of an upstream and opens it if necessary. The open
// function runs without the lock, because an open function can get another
// upstream. If workers ask for the handle concurrently, the open function
// still runs only once.
func (st *upstreamState) handle(u registeredUpstream) (any, error) {
	st.mu.Lock()
	if h, ok := st.handles[u.name]; ok {
		st.mu.Unlock()
		return h, nil
	}
	if op, ok := st.opening[u.name]; ok {
		st.mu.Unlock()
		<-op.done
		return op.h, op.err
	}
	op := &upstreamOpen{done: make(chan struct{})}
	st.opening[u.name] = op
	st.mu.Unlock()

	// The open function can panic or stop its test with FailNow. The deferred
	// function then still releases the callers that wait. The next call runs
	// the open function again.
	returned := false
	defer func() {
		if !returned {
			op.h, op.err = nil, fmt.Errorf("the open function of upstream %q did not return", u.name)
		}
		st.mu.Lock()
		if op.err == nil {
			st.handles[u.name] = op.h
		}
		delete(st.opening, u.name)
		st.mu.Unlock()
		close(op.done)
	}()
	op.h, op.err = u.open(st.root.t.T, &UpstreamContext{
		name: u.name,
		s:    st.root,
		rec:  &Recorder{name: u.name, st: st},
	})
	returned = true
	return op.h, op.err
}

// record appends a call to the call log. The log only grows at the end. No
// code changes a recorded element. callsSince depends on this rule.
func (st *upstreamState) record(c *Call) {
	st.mu.Lock()
	if c.session == nil {
		// Without a session in the context, the call belongs to the sub-session
		// that runs now at the lowest level.
		c.session = causeOf(context.Background(), st.root)
	}
	st.calls = append(st.calls, c)
	st.mu.Unlock()
	// The observers run without the lock, so they can read the calls.
	for _, o := range st.observers {
		if o.Call != nil && c.session != nil {
			o.Call(sessionOf(c.session), c)
		}
	}
}

func (st *upstreamState) callMark() int {
	st.mu.Lock()
	defer st.mu.Unlock()
	return len(st.calls)
}

// callsSince returns the calls after a mark. The caller must not change the
// elements of the result.
func (st *upstreamState) callsSince(mark int) []*Call {
	st.mu.Lock()
	defer st.mu.Unlock()
	if mark >= len(st.calls) {
		return nil
	}
	// The part up to the current length never changes, so the caller can read
	// that part without the lock. slices.Clip makes sure that an append by the
	// caller cannot write into the calls.
	return slices.Clip(st.calls[mark:])
}

// callsBetween returns the calls from the mark from up to the mark to. If to
// is negative, the calls go up to the last call.
func (st *upstreamState) callsBetween(from, to int) []*Call {
	st.mu.Lock()
	defer st.mu.Unlock()
	if to < 0 || to > len(st.calls) {
		to = len(st.calls)
	}
	if from >= to {
		return nil
	}
	return slices.Clip(st.calls[from:to])
}

// callsOfSpan returns a copy of the list of calls that have the tag of the
// span with the ID. If withStores is false, the list has no statements of
// stores.
func (st *upstreamState) callsOfSpan(id string, withStores bool) []*Call {
	st.mu.Lock()
	defer st.mu.Unlock()
	var out []*Call
	for _, c := range st.calls {
		if c.span == id && (withStores || c.store == (storeKey{})) {
			out = append(out, c)
		}
	}
	return out
}

func (st *upstreamState) addStoreRule(r *StoreRule) {
	st.mu.Lock()
	defer st.mu.Unlock()
	// After slices.Clip, append allocates a new slice, because the rules are
	// copy-on-write.
	st.storeRules = append(slices.Clip(st.storeRules), r)
}

// matchStoreRule returns the newest rule of the store that matches the
// statement and that claims it. Only the rules of the session of the
// statement and of the parents of that session, up to the top-level test,
// apply. Sibling sub-sessions thus do not see the rules of each other. ctx is the
// context of the statement. view returns the statement as a call for the rules
// of [StoreHandle.OnMatching]. matchStoreRule calls it at most once.
func (st *upstreamState) matchStoreRule(
	ctx context.Context, store storeKey, stmt *statement.Statement, view func() *Call,
) (*StoreRule, storeRuleAction, bool) {
	// The rules are copy-on-write, so the slice needs no copy.
	st.mu.Lock()
	rules, root := st.storeRules, st.root
	st.mu.Unlock()
	if len(rules) == 0 {
		return nil, storeRuleAction{}, false
	}
	session := causeOf(ctx, root)
	var call *Call
	for _, r := range slices.Backward(rules) {
		if r.store != store || !session.within(r.owner) {
			continue
		}
		if r.m != nil && !r.m.matchStatement(stmt) {
			continue
		}
		if r.custom != nil {
			if call == nil {
				call = view()
			}
			if !r.custom.MatchCall(call) {
				continue
			}
		}
		if action, ok := r.claim(); ok {
			return r, action, true
		}
	}
	return nil, storeRuleAction{}, false
}

// removeStoreRules removes the store rules that the session with the ID owner
// added. It keeps the calls, because the assertions of the parent after a
// sub-session must see all calls.
func (st *upstreamState) removeStoreRules(owner string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.storeRules = withoutRules(st.storeRules, func(r *StoreRule) bool { return r.owner == owner })
}

// withoutRules returns the rules without the rules that drop selects. It never
// writes into the underlying array of the given slice, because the rule slices
// are copy-on-write.
func withoutRules[T any](rules []T, drop func(T) bool) []T {
	if !slices.ContainsFunc(rules, drop) {
		return rules
	}
	return slices.DeleteFunc(slices.Clone(rules), drop)
}

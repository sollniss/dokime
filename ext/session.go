// This file contains the operations of a protocol package on a session:
//
//   - The state of a protocol package in a session tree or a session.
//   - The context of a request, and the context of the server side.
//   - The sessions of a session tree.
//   - The names of the upstreams.
//
// Each function reads the engine state of the session directly.

package ext

import (
	"context"
	"reflect"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/internal/engine"
)

type engineSession = engine.Session[dokime.Core]

// stateOf returns the engine state of the session s, or nil.
func stateOf(s dokime.Session) *engineSession {
	c := dokime.CoreOf(s)
	if c == nil {
		return nil
	}
	return engine.Of(c)
}

// mustStateOf returns the engine state of the session s. If s has no core,
// mustStateOf panics with a message that names the function fn.
func mustStateOf(s dokime.Session, fn string) *engineSession {
	st := stateOf(s)
	if st == nil {
		panic("ext: " + fn + " needs a session")
	}
	return st
}

// TreeValue returns the value of type T of the session tree of s. On the
// first call for T in the tree, TreeValue stores the result of init. init
// gets the core of the top-level test, also if a sub-session asks first. So a
// cleanup that init registers runs when the top-level test ends. The
// top-level test, its sub-sessions, and its [dokime.SessionBase.Concurrent]
// workers share the value. See also [SubSessionCleaner].
//
// init must not call TreeValue for the same tree. If s has no core or is in no
// session tree, TreeValue panics.
func TreeValue[T any](s dokime.Session, init func(root *dokime.Core) *T) *T {
	st := mustStateOf(s, "TreeValue")
	vs := engine.TreeValues(st)
	if vs == nil {
		panic("ext: TreeValue needs a session of an environment")
	}
	key := reflect.TypeFor[T]()
	if v, ok := vs.Lookup(key); ok {
		return v.(*T) //nolint:errcheck // The key is the type T.
	}
	root := engine.TreeRoot(st)
	return vs.Store(key, func() any { return init(root) }).(*T) //nolint:errcheck // The key is the type T.
}

// SessionValue returns the value of type T of the session s, as [TreeValue]
// does for the tree. A sub-session has its own values. A
// [dokime.SessionBase.Concurrent] worker shares the values of its parent
// session.
//
// init must not call SessionValue for the same session. If s has no core,
// SessionValue panics.
func SessionValue[T any](s dokime.Session, init func(s *dokime.Core) *T) *T {
	st := mustStateOf(s, "SessionValue")
	vs := engine.SessionValues(st)
	key := reflect.TypeFor[T]()
	if v, ok := vs.Lookup(key); ok {
		return v.(*T) //nolint:errcheck // The key is the type T.
	}
	return vs.Store(key, func() any { return init(engine.Owner(st)) }).(*T) //nolint:errcheck // The key is the type T.
}

// AtSessionEnd adds a function that runs when the session s ends. The
// function runs after the cleanups of the session, also the cleanups of its
// session factory. It runs before the stores of the session roll back. So
// when the function runs, the application of the session already stopped. The
// stores still hold the data of the session.
//
// Use it for a check that must see all the work of the application. A
// [dokime.SessionBase.Concurrent] worker adds the function to its session.
func AtSessionEnd(s dokime.Session, fn func()) {
	engine.AtEnd(mustStateOf(s, "AtSessionEnd"), fn)
}

// BaseContext returns the context of the test of the session s, without the
// session in it. A protocol package uses it as the base context of the work
// of its servers. The session cancels it right after its AfterEach hooks, so a
// hook can still send requests. If s has no core, BaseContext panics.
func BaseContext(s dokime.Session) context.Context {
	return engine.Base(mustStateOf(s, "BaseContext"))
}

// RequestContext returns the context of 1 request of a protocol. The context
// holds the session s, the span sp, and the value v of the protocol package.
// s, sp, and v can be nil. [RequestValue] returns v.
func RequestContext(parent context.Context, s dokime.Session, sp *dokime.Span, v any) context.Context {
	// Put only a non-nil *Span into the interface. A nil *Span in a non-nil
	// interface hides the span of the parent context.
	var span engine.Span
	if sp != nil {
		span = sp
	}
	return engine.RequestContext(parent, stateOf(s), span, v)
}

// Attach returns the context of the server side for the IDs from [IDs]. The
// calls that the server side records with the context belong to that session
// and that span. The session ID resolves in the session tree of s. If the tree
// has no session with the ID, the context holds no session. If both IDs are
// "", Attach returns ctx. s can be nil: then the context holds only the span.
//
// s is the session that started the server. See [LabelGoroutine].
func Attach(ctx context.Context, s dokime.Session, session, span string) context.Context {
	return engine.Attach(ctx, stateOf(s), session, span)
}

// StartHandlerRegion starts the region "dokime.Handler" of the execution
// trace for the handler of 1 request and returns the function that ends it.
// ctx is the context from [Attach]. Call it on the goroutine of the handler,
// around the handler:
//
//	ctx = ext.Attach(ctx, s, session, span)
//	defer ext.StartHandlerRegion(ctx)()
//
// The region is in the task of the request, so a program that reads the trace
// finds the goroutine of the handler. If no trace runs, or if ctx holds no
// task of dokime, StartHandlerRegion does nothing.
func StartHandlerRegion(ctx context.Context) (end func()) {
	return engine.StartHandlerRegion(ctx)
}

// LabelGoroutine gives the goroutine of the handler of 1 request the
// [runtime/pprof] labels of the test that sent the request. It returns the
// function that sets the labels of the server again. ctx is the context from
// [Attach]. Call LabelGoroutine on the goroutine of the handler, around the
// handler. Give ctx to the handler:
//
//	ctx = ext.Attach(ctx, s, session, span)
//	defer ext.LabelGoroutine(ctx)()
//
// The goroutines of a server have the labels of the test that started the
// server. If a sub-session sent the request, the handler, its CPU time, and
// the goroutines that the handler starts get the labels of the sub-session.
// Else LabelGoroutine changes nothing.
func LabelGoroutine(ctx context.Context) (restore func()) {
	return engine.LabelGoroutine(ctx)
}

// SessionByID resolves an ID from [dokime.SessionBase.ID] to its session. Any
// session of a session tree can resolve any other session of the same tree.
// An ID from the tree of another test does not resolve.
func SessionByID(s dokime.Session, id string) (dokime.Session, bool) {
	es, ok := engine.Lookup(stateOf(s), id)
	if !ok {
		return nil, false
	}
	c := engine.Owner(es)
	if c == nil {
		return nil, false
	}
	return c, true
}

// RequestSession returns the session that caused a request with the context
// ctx. That is the session in ctx. If ctx holds no session, RequestSession
// returns the sub-session at the lowest level that runs now.
// [dokime.NewSlogHandler] uses the same session for a log record. For
// parallel sub-sessions, that is their parent session. If s is in no session
// tree, RequestSession returns s. If s has no core, RequestSession returns
// nil.
func RequestSession(ctx context.Context, s dokime.Session) dokime.Session {
	c := engine.Cause(ctx, stateOf(s))
	if c == nil {
		return nil
	}
	return c
}

// Within reports whether id is the ID of s or of a session that s descends
// from. A protocol package uses Within to apply the state of a session only
// to that session and its sub-sessions. Sibling sub-sessions then do not see
// the state of each other.
//
// A [dokime.SessionBase.Concurrent] worker is within the session that
// started it. A session in no tree has an empty id. Every session is within
// such a session. If s has no core, Within returns true.
func Within(s dokime.Session, id string) bool {
	st := stateOf(s)
	return st == nil || engine.Within(st, id)
}

// TypedSession returns the session of type S that the environment created for
// s: the value that a test body or a sub-session receives. A
// [dokime.SessionBase.Concurrent] worker has its own session.
func TypedSession[S any](s dokime.Session) (S, bool) {
	var zero S
	st := stateOf(s)
	if st == nil {
		return zero, false
	}
	v, ok := engine.Typed(st).(S)
	return v, ok
}

// SessionType returns the type of the session that the environment of s
// creates, for example *httpenv.Session. If no environment created s,
// SessionType returns nil.
func SessionType(s dokime.Session) reflect.Type {
	st := stateOf(s)
	if st == nil {
		return nil
	}
	return engine.SessionType(st)
}

// UpstreamName returns the registered name of the upstream with the name or
// the alias. If no upstream has it, UpstreamName returns false.
func UpstreamName(s dokime.Session, nameOrAlias string) (string, bool) {
	return engine.UpstreamsOf(mustStateOf(s, "UpstreamName")).Name(nameOrAlias)
}

// UpstreamNames returns the names of the upstreams of the environment of s,
// each with its aliases, for a failure message.
func UpstreamNames(s dokime.Session) []string {
	return engine.UpstreamsOf(mustStateOf(s, "UpstreamNames")).Names()
}

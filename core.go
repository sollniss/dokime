// This file contains [Core], the state of 1 session, and [Session], the
// interface of all sessions.

package dokime

import (
	"context"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sollniss/dokime/internal/engine"
)

// Core is the state of 1 test, sub-session, or worker that all transports
// share. Protocol packages get a Core with [CoreOf]. Test sessions embed
// [SessionBase] instead of Core. Factories receive a [FactoryContext].
//
// A Core belongs to the environment that created it. Do not copy it. Do not
// create one directly. Use its pointer as a key to identify the session.
type Core struct {
	// coreState is the engine state of the session. It holds these values:
	//
	//   - the ID
	//   - the session tree
	//   - the values of protocol packages
	//   - the session that the test body receives
	//
	// Package ext reads it with engine.Of.
	coreState
	// sessionAPI adds the methods for tests. It points to this Core. See the
	// type sessionAPI.
	sessionAPI

	t sessionT
	// reporter is t as a [Reporter]. The conversion of sessionT into the
	// interface allocates, so the session converts it once.
	reporter Reporter

	stores map[storeKey]registeredStore
	// storeOrder is the sorted form of the keys of stores. [NewCustomEnvironment]
	// sorts the keys once, when it creates the environment.
	storeOrder []storeKey
	links      map[linkKey]registeredLink
	// edges is the index of the links by the child type.
	edges     map[reflect.Type][]fixtureEdge
	envValues map[reflect.Type]any
	bubble    bool
	// bubbleGate lets only 1 goroutine of a bubble call synctest.Wait at a
	// time, because concurrent calls panic. newCore creates the channel inside
	// the bubble, so the bubble counts a goroutine that waits on the channel as
	// blocked.
	bubbleGate chan struct{}

	// deterministicCrypto is true if [WithDeterministicCrypto] seeded
	// crypto/rand. The source of crypto/rand is global to the process, so a
	// sub-session continues the random sequence of its parent session.
	deterministicCrypto bool

	// makeChild creates the session of type S for a sub-session or a worker.
	makeChild func(*testing.T, *Core) any
	// globals holds the set functions of [WithGlobal]. Each sub-session calls
	// them again.
	globals []func(Session) func()
	// subSessionHooks holds the hooks of the environment with the option
	// [EverySession]. Each session of [SessionBase.Run] runs them.
	subSessionHooks subSessionHooks

	// ctx is the context of the test, with the session in it. It derives from
	// the base context in the engine state. See [Core.bindContext].
	ctx context.Context
	// waitingParallel is true while a parallel sub-session of the session waits
	// for the end of the function of the test. [SessionBase.Concurrent] workers share
	// it with their session. See [Core.endSession].
	waitingParallel *atomic.Bool
	// parallel is true if the session or 1 of its parent sessions is a
	// parallel sub-session. Such a session runs at the same time as its
	// siblings, so it does not change the active session of the tree. Work
	// without a session goes to the parent of the parallel sub-sessions.
	// [SessionBase.Concurrent] workers share it with their session.
	parallel *atomic.Bool
	// fixtureCtx is the session context with the mark of
	// [ContextWithoutStoreCalls]. The store functions of fixtures get it. The
	// statements of a fixture are not a part of the work of the application,
	// so the recorder does not record them.
	fixtureCtx context.Context

	// tree is the state that all sessions of the same top-level test share.
	tree *sessionTree
	// gate orders the messages of the [Reporter] with the end of the test of
	// the session. [SessionBase.Concurrent] workers share it with their
	// session.
	gate *testGate

	parts []part

	// upstreams holds the egress state. All sessions of the same top-level
	// test share it, because the application gets its handles only once, in
	// the factory.
	upstreams *upstreamState
	// egressMark is the call count when the session started. The egress
	// assertions see only the calls after the mark.
	egressMark int

	// fc is the FactoryContext of the session: the value that a factory, a
	// Bind hook, and package ext see. Each session has 1 value, so a package
	// can compare sessions by it.
	fc *FactoryContext

	// rng is the deterministic random generator of the session. See
	// [Core.Rand].
	rng *Rand

	// observers holds the observers of [WithObserver]. All sessions of a test
	// share the slice.
	observers []*Observer

	// keys holds the values of the keys of the session. A worker shares the
	// store of its session. See [Key].
	keys *keyStore

	// helpers holds the functions that called t.Helper for the test of the
	// session. See [helperMark].
	helpers helperMarks
}

// Session is any session of dokime: the [FactoryContext] of a factory or a
// hook, the default [github.com/sollniss/dokime/httpenv.Session], or a custom
// session. Functions that need the session of a test take a Session, so a
// test, a factory, and a hook pass their session as it is. A custom session
// implements Session because it embeds [SessionBase]. To get the core of a
// Session, use [CoreOf].
type Session interface {
	core() *Core
}

// CoreOf returns the session core of the session s. If s is nil, CoreOf
// returns nil.
func CoreOf(s Session) *Core {
	if s == nil {
		return nil
	}
	return s.core()
}

func (s *Core) core() *Core { return s }

// T returns the [testing.T] of the current session.
func (api sessionAPI) T() *testing.T {
	s := api.c
	return s.t.T
}

// Reporter returns the handle for assertions and logs of the current session.
// An extension must report its failures through this handle.
//
// Fatal, Fatalf, and FailNow of the handle fail the test and stop the
// goroutine that called them. Inside [SessionBase.Concurrent], they stop only the worker.
// For Cleanup, Run, and the other APIs that control the test, use
// [Core.T].
func (api sessionAPI) Reporter() Reporter {
	s := api.c
	if s.reporter == nil {
		return s.t
	}
	return s.reporter
}

// Context returns the context of the current session. Each call returns the
// same value. [NewSlogHandler] attributes a log record with this context to
// the session.
//
// The context derives from t.Context() of the test of the session. It ends
// after the AfterEach hooks of the session, not before the cleanups as
// t.Context() does. docs/logs.md explains the contexts.
func (api sessionAPI) Context() context.Context {
	s := api.c
	return s.ctx
}

// ID returns the ID that identifies the session across a transport. The ID is
// an opaque string that is unique in the session tree of 1 top-level test. A
// transport adapter sends the ID to its server side and resolves it with
// [github.com/sollniss/dokime/ext.SessionByID]. If no environment created the
// session, the ID is empty.
func (api sessionAPI) ID() string {
	s := api.c
	return engine.ID(&s.coreState)
}

// InBubble reports whether RunInBubble created the session. InBubble does not
// detect bubbles that other packages created.
func (api sessionAPI) InBubble() bool {
	s := api.c
	return s.bubble
}

// Advance moves the fake clock forward by the given duration. Then it waits
// until every other goroutine of the bubble blocks, so the goroutines that
// waited for this time finished their work when Advance returns.
// [SessionBase.Concurrent] workers can call Advance concurrently. Their sleeps
// overlap, so the clock moves forward only once.
//
// Outside a bubble of [EnvironmentOf.RunInBubble], Advance fails the test and
// stops it.
func (api sessionAPI) Advance(d time.Duration) {
	s := api.c
	s.t.Helper()
	if !s.bubble {
		s.t.Fatal("dokime: Advance can only be used inside a bubble, from RunInBubble or httpenv.RunInBubble")
	}
	time.Sleep(d)
	s.settle()
}

// bindContext creates the contexts of the session. Each derives from
// t.Context() of the test of the session, but without the cancellation of
// t.Context():
// [Core.endSession] cancels them after the AfterEach hooks.
func (s *Core) bindContext() {
	// The contexts of the session hold its task, so start it first.
	engine.StartSessionTask(&s.coreState, traceSession, traceLogTest, s.t.Name())
	base := engine.InitBase(s.t.Context(), &s.coreState)
	s.ctx = engine.WithSession(base, &s.coreState)
	s.fixtureCtx = ContextWithoutStoreCalls(s.ctx)
	s.waitingParallel = new(atomic.Bool)
	s.parallel = new(atomic.Bool)
}

// endSessionAfterBody calls [Core.endSession] after the body. The value
// recovered is the result of recover() in the deferred function of the body:
//
//	var after func()
//	defer func() {
//		s.endSessionAfterBody(recover(), after)
//	}()
//
// After a panic of the body, the session ends and then the panic continues.
// The panic continues in a deferred call, so it also continues if an AfterEach
// hook stops the goroutine. The stack of the panic keeps the frames of the
// body, because the deferred function of the body has not returned yet.
func (s *Core) endSessionAfterBody(recovered any, after func()) {
	if recovered != nil {
		defer panic(recovered)
	}
	s.endSession(after)
}

// endSession ends the session: it calls after, if after is not nil, and then it
// cancels the contexts of the session. Call it in a deferred function at the
// start of the test body, through [Core.endSessionAfterBody].
//
// The deferred function reads after when the body returns, also after
// t.FailNow or a panic. If no parallel sub-session of the session waits,
// endSession ends the session at once. So the session of each call of
// [EnvironmentOf.Run] ends before Run returns, also if 1 test calls Run 2
// times.
//
// A parallel sub-session waits until the function of its test returns. Then
// endSession registers the end as a cleanup. It is the last cleanup that the
// body registers, so Go runs it first:
//
//   - after the end of the parallel sub-sessions
//   - before the other cleanups of the body, of the factory, and of the stores
//
// Until this cleanup runs, the session stays open. [rejectOpenSession] then
// fails a second call of [EnvironmentOf.Run] with the same test.
func (s *Core) endSession(after func()) {
	end := func() {
		defer engine.EndBase(&s.coreState)
		if after != nil {
			after()
		}
	}
	if !s.waitingParallel.Load() {
		end()
		return
	}
	t := s.t.T
	openSessions.Store(t, struct{}{})
	t.Cleanup(func() {
		openSessions.Delete(t)
		runContained(end)
	})
}

// runContained runs fn on a new goroutine and waits for it. If fn calls
// t.FailNow or t.SkipNow, only that goroutine stops. If fn panics,
// runContained panics with the same value.
//
// A test with sub-tests runs its cleanups inside the function that reports
// the test. If a cleanup stops the goroutine, Go skips the report: the test
// name and the output of a failed test then appear only with -v. A panic
// while the goroutine stops is lost. [runEach] logs the stack of a hook panic,
// so the new panic needs no stack.
func runContained(fn func()) {
	var panicVal any
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() { panicVal = recover() }()
		fn()
	}()
	<-done
	if panicVal != nil {
		panic(panicVal)
	}
}

// enterChild marks the child session as the active session. It returns a
// function that restores the parent session. In a parallel sub-session,
// enterChild does nothing, see [Core.parallel].
func (s *Core) enterChild(child *Core) func() {
	if s.tree == nil || s.parallel.Load() {
		return func() {}
	}
	engine.SetActive(&s.coreState, child)
	return func() { engine.SetActive(&s.coreState, s) }
}

// within reports whether id is the ID of s or of a session that s descends
// from. A session in no tree has an empty id. Every session is within such a
// session. A nil session is within every session.
func (s *Core) within(id string) bool {
	if s == nil {
		return true
	}
	return engine.Within(&s.coreState, id)
}

// settle calls [synctest.Wait] for only 1 goroutine of the bubble at a time.
// If 2 goroutines call Wait concurrently, Wait panics. Example: 2 workers that
// poll with Eventually.
func (s *Core) settle() {
	s.bubbleGate <- struct{}{}
	defer func() { <-s.bubbleGate }()
	synctest.Wait()
}

// sessionTree is the state of a test that all sessions of a session tree
// share. The engine state of the tree holds the values of protocol packages,
// the IDs of the sessions, and the IDs of the spans.
type sessionTree struct {
	// The engine tree holds the active session: the sub-session
	// at the lowest level that runs now. [NewSlogHandler] attributes a log
	// record without a session context to that session.

	// dialed tracks the connections that the clients of the test dial.
	dialed *engine.ConnTracker
}

// openSessions holds each test whose session stays open after its body
// returned, because a parallel sub-session of the session waits.
//
//nolint:gochecknoglobals // The tests of 1 test binary share the set.
var openSessions sync.Map // *testing.T → struct{}

// rejectOpenSession fails the test t if a session of t is still open. Without
// the check, a second call of [EnvironmentOf.Run] runs its session while
// the first session is open. The AfterEach hooks of the first session then run
// only at the end of the test.
func rejectOpenSession(t *testing.T) {
	t.Helper()
	if _, open := openSessions.Load(t); open {
		t.Fatalf("dokime: %s calls env.Run again, but its earlier session is still open: "+
			"a parallel sub-session of that session runs only after %s returns. "+
			"Call env.Run once in this test, or call each env.Run in its own t.Run.",
			t.Name(), t.Name())
	}
}

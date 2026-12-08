// This file contains the sub-sessions of [SessionBase.Run] and the workers of
// [SessionBase.Concurrent].

package dokime

import (
	"fmt"
	"maps"
	"reflect"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sollniss/dokime/internal/engine"
)

// Run starts a sub-session: a new session of type S with the given name, in
// its own sub-test. The sub-session gets a new random generator and forks of
// the stores. It gets the values of the keys of the parent session as
// [NewKey] describes. A plain t.Run starts a sub-test without a sub-session,
// so it has no store isolation and no hooks.
//
// Go does not allow t.Run inside a bubble, so Run panics inside
// [EnvironmentOf.RunInBubble]. The sub-sessions of [SessionBase.Concurrent]
// workers would run at the same time and share the forks of the stores, so Run
// in a worker fails the test and stops the worker.
func (m typedMethods[S]) Run(name string, fn func(t *testing.T, s S)) {
	m.c.t.Helper()
	if m.c.t.worker {
		m.c.t.Fatalf("dokime: Run(%q) in a Concurrent worker: the sub-sessions of workers run at "+
			"the same time and would share the forks of the stores. Call Run outside of Concurrent.", name)
	}
	sub(m.c, name, fn)
}

// Concurrent runs fn in n goroutines and returns the results in index order.
// Each goroutine receives a unique index in [0, n), the test handle t of the
// worker, and its own copy of the session. The copy shares the stores, the
// links, and the values of the keys of the parent session, but it has its own
// random generator. Concurrent blocks until all goroutines end.
//
// In fn, use the t and the session that fn receives. The t of the parent
// test must not stop the test from a worker. FailNow, Fatal, and Skip of a
// [*testing.T] must run on the test goroutine. The t of a worker fails the
// test and stops only the worker, so assertion packages can take it:
//
//	s.Concurrent(10, func(t dokime.TestingT, s *Session, i int) int {
//		require.NoError(t, transfer(s, i)) // Stops only this worker.
//		return i
//	})
//
// If a goroutine panics, Concurrent panics with the first panic value after
// all goroutines end.
//
// Workers can use the SQL store, but they must not call db.BeginTx. See [github.com/sollniss/dokime/sqlstore.WithDB].
func (m typedMethods[S]) Concurrent[T any](n int, fn func(t TestingT, s S, i int) T) []T {
	m.c.t.Helper()
	return concurrent(m.c, n, fn)
}

// sub runs fn as a sub-session of the session core. See [SessionBase.Run].
func sub[S any](core *Core, name string, fn func(*testing.T, S)) {
	core.t.Helper()
	var sharedForks []storeKey
	// Go does not call the function for a sub-test that the -run flag or the
	// -failfast flag excludes, so started stays false. If the function
	// returns, also after t.FailNow or t.SkipNow, returned is true.
	var started, returned bool
	var childCore *Core
	core.t.Run(name, func(t *testing.T) {
		t.Helper()
		started = true
		defer func() { returned = true }()
		// The first cleanup runs last. See [testGate].
		gate := newTestGate(t, core.gate)

		rng := newRNGFromSeed(seedFor(t.Name()))
		logSeedOnFailure(t, "RNG", rng)

		childCore = &Core{
			stores:              maps.Clone(core.stores),
			storeOrder:          core.storeOrder,
			links:               core.links,
			edges:               core.edges,
			bubble:              core.bubble,
			bubbleGate:          core.bubbleGate,
			deterministicCrypto: core.deterministicCrypto,
			makeChild:           core.makeChild,
			subSessionHooks:     core.subSessionHooks,
			globals:             core.globals,
			envValues:           core.envValues,
			rng:                 rng,
			tree:                core.tree,
			gate:                gate,
			parts:               core.parts,
			observers:           core.observers,
			// The application got its egress client in the factory, so the
			// child session shares the egress state and limits its assertions
			// with a mark.
			upstreams:  core.upstreams,
			egressMark: core.upstreams.callMark(),
		}
		childCore.t = sessionT{T: t, core: childCore}
		childCore.sessionAPI = sessionAPI{c: childCore}
		childCore.keys = &keyStore{core: childCore, parent: core.keys}
		childCore.reporter = childCore.t
		engine.InitChild(&childCore.coreState, childCore, &core.coreState)
		childCore.fc = &FactoryContext{s: childCore}
		childCore.bindContext()
		childCore.parallel.Store(core.parallel.Load())
		// after runs the AfterEach hooks of EverySession, see endSession.
		var after func()
		defer func() { childCore.endSessionAfterBody(recover(), after) }()
		defer core.enterChild(childCore)()
		// Remove the rules by owner, not by position, because parallel
		// sub-sessions can end in any order.
		t.Cleanup(func() {
			core.upstreams.removeStoreRules(childCore.ID())
			cleanupSubSession(core, childCore)
		})
		childParts(core, childCore)

		sharedForks = forkStores(t, childCore)

		// The checks at the end of the sub-session run after the cleanups of
		// the session of the sub-session, and before the rollback of the forks.
		t.Cleanup(func() { engine.RunEnd(&childCore.coreState) })
		child := sessionAs[S]("Sub", t, childCore)
		if hooks := childCore.subSessionHooks; len(hooks.after) > 0 || len(childCore.observers) > 0 {
			// The hooks run after the deferred restore of the parent session, also
			// in a cleanup after parallel sub-sessions. So they mark the
			// sub-session as active again.
			after = func() {
				defer core.enterChild(childCore)()
				defer childCore.observeEnd(child)
				hooks.runAfter(childCore.t, child)
			}
		}
		childCore.observeStart(child)
		installGlobals(t, any(child), childCore.globals)
		childCore.subSessionHooks.runBefore(child)
		fn(t, child)
	})
	// The function of a child session that is not parallel returns before
	// t.Run returns. If the function started and did not return, the child
	// session waits in t.Parallel.
	if started && !returned {
		// The deferred restore of the child runs only after t.Parallel returns,
		// but the parent session runs on now. So mark the parent session as
		// active again. The child and its sub-sessions keep the parent active.
		childCore.parallel.Store(true)
		if core.tree != nil && !core.parallel.Load() {
			engine.SetActive(&core.coreState, core)
		}
		core.waitingParallel.Store(true)
		rejectParallelChild(core, name, sharedForks)
	}
}

// forkStores forks each store of the new sub-session child that has a fork
// function. It puts the store values of the forks into child. It returns the
// stores whose fork gives isolation in place.
func forkStores(t *testing.T, child *Core) (inPlace []storeKey) {
	t.Helper()
	// Use storeOrder, not the map, so the forks and the rollbacks run in a
	// deterministic order.
	for _, key := range child.storeOrder {
		rs := child.stores[key]
		if rs.forkFn == nil {
			continue
		}
		childRef, marked, err := rs.forkFn(t, child.Context(), key.name, rs.ref)
		if err != nil {
			t.Fatalf("dokime: failed to fork store storeType=%s name=%s: %v", key.storeType, key.name, err)
		}

		// If a fork keeps the value of the parent session or marks itself with
		// IsolatesInPlace, it gives isolation in place. Parallel sub-sessions
		// cannot use such a fork. Another fork is an independent copy.
		if marked || childRef == nil || sharesParentRef(rs.ref, childRef) {
			inPlace = append(inPlace, key)
		}
		if childRef != nil {
			rs.ref = childRef
			child.stores[key] = rs
		}
	}
	return inPlace
}

// rejectParallelChild fails the parent test if a parallel sub-session shares
// state with its sibling sub-sessions.
func rejectParallelChild(core *Core, name string, sharedForks []storeKey) {
	core.t.Helper()
	// t.Parallel panics only in the test that called SetGlobalRandom, not in
	// its sub-sessions.
	if core.deterministicCrypto {
		core.t.Fatalf(
			"dokime: sub-session %q calls t.Parallel, but the environment uses "+
				"WithDeterministicCrypto: the seeded crypto source is process-global, so "+
				"parallel sub-sessions would draw from it in a non-reproducible order. Run "+
				"parallel branches as separate top-level tests, or drop the option.", name,
		)
		return
	}
	if len(sharedForks) > 0 {
		core.t.Fatalf(
			"dokime: sub-session %q calls t.Parallel, but %s isolated in place "+
				"(SQL savepoints, snapshot/restore forks): parallel sub-sessions would share "+
				"that state and corrupt each other's isolation. Run parallel branches as "+
				"separate top-level tests, each with its own env.Run call, or fork the "+
				"store into an independent copy.", name, formatStoreKeys(sharedForks),
		)
	}
}

// sharesParentRef reports whether the fork in the child session is the same
// value as the store of the parent session. A value without a pointer can
// share internal state, so sharesParentRef returns true for it.
func sharesParentRef(parent, child any) bool {
	pv, cv := reflect.ValueOf(parent), reflect.ValueOf(child)
	if pv.Kind() != cv.Kind() {
		return false
	}
	switch pv.Kind() { //nolint:exhaustive // The default is for all other kinds.
	case reflect.Pointer, reflect.Map, reflect.Chan, reflect.Slice, reflect.Func, reflect.UnsafePointer:
		return pv.Pointer() == cv.Pointer()
	default:
		return true
	}
}

// formatStoreKeys renders the store keys for a failure message.
func formatStoreKeys(keys []storeKey) string {
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = k.storeType.String()
		if k.name != "" {
			parts[i] += fmt.Sprintf(" (name %q)", k.name)
		}
	}
	if len(parts) == 1 {
		return "store " + parts[0] + " is"
	}
	return "stores " + strings.Join(parts, ", ") + " are"
}

// concurrent takes the Core, so [SessionBase.Concurrent] can give
// its workers the session type S without a value of that type.
func concurrent[S any, T any](core *Core, n int, fn func(t TestingT, s S, i int) T) []T {
	core.t.Helper()
	if n < 0 {
		panic(fmt.Sprintf("dokime: Concurrent: n must be >= 0, got %d", n))
	}
	results := make([]T, n)
	// Get the seeds before the goroutines start, so they do not depend on the
	// order of the goroutines.
	seeds := make([]uint64, n)
	for i := range seeds {
		seeds[i] = core.rng.Uint64()
	}
	var panicVal any
	var panicStack []byte
	var panicWorker int
	var panicOnce sync.Once
	var wg sync.WaitGroup
	group := engine.StartTaskGroup(&core.coreState, traceConcurrent, traceLogSpan, "Concurrent("+strconv.Itoa(n)+")")
	defer group.End()
	for i := range n {
		worker, scoped := workerSession[S](core, seeds[i])
		wg.Go(func() {
			defer func() {
				if r := recover(); r != nil {
					panicOnce.Do(func() { panicVal, panicStack, panicWorker = r, debug.Stack(), i })
				}
			}()
			var end func()
			scoped.ctx, end = engine.StartWorkerTask(
				scoped.ctx, &scoped.coreState, group, traceWorker, traceLogSpan, "Worker "+strconv.Itoa(i),
			)
			defer end()
			defer scoped.t.workerEnded.Store(true)
			results[i] = fn(scoped.reporter, worker, i)
		})
	}
	wg.Wait()
	if panicVal != nil {
		// The new panic has the stack of this goroutine, so log the stack of
		// the worker.
		core.t.Logf("dokime: Concurrent: worker %d panicked: %v\n\n%s", panicWorker, panicVal, panicStack)
		panic(panicVal)
	}
	return results
}

// workerSession returns a shallow copy of the parent session for a worker, as
// the session type S and as its Core.
func workerSession[S any](parent *Core, seed uint64) (S, *Core) {
	scoped := *parent
	scoped.t.worker = true
	scoped.t.workerEnded = new(atomic.Bool)
	scoped.t.core = &scoped
	scoped.sessionAPI = sessionAPI{c: &scoped}
	scoped.reporter = scoped.t
	scoped.rng = newRNGFromSeed(seed)
	engine.Rebind(&scoped.coreState, &scoped)
	scoped.fc = &FactoryContext{s: &scoped}

	return sessionAs[S]("Concurrent", parent.t.T, &scoped), &scoped
}

// sessionAs returns the session of type S for the Core of a
// sub-session or a worker. The kind is the API name for the panic message.
func sessionAs[S any](kind string, t *testing.T, core *Core) S {
	if core.makeChild == nil {
		panic(fmt.Sprintf(
			"dokime: %s: cannot build a %s session: the session was not "+
				"created by an environment, so it has no rebind", kind, reflect.TypeFor[S](),
		))
	}
	v := core.makeChild(t, core)
	s, ok := v.(S)
	if !ok {
		panic(fmt.Sprintf(
			"dokime: %s: the environment creates a %T session, but the function takes a %s; "+
				"use the session type of the environment",
			kind, v, reflect.TypeFor[S](),
		))
	}
	return s
}

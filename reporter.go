// This file contains the test handles of a session: [TestingT] and
// [Reporter].

package dokime

import (
	"fmt"
	"os"
	"runtime"
	"runtime/trace"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sollniss/dokime/internal/engine"
)

// TestingT is the set of [testing.T] methods that assertions and logs use. It
// is the parameter type for a test handle, for example of the workers of
// [SessionBase.Concurrent]. A [testing.T], a [Reporter], and a test handle of
// another package implement it. [assertion.TestingT] has the same methods.
type TestingT interface {
	Helper()
	Error(args ...any)
	Errorf(format string, args ...any)
	Fatal(args ...any)
	Fatalf(format string, args ...any)
	Log(args ...any)
	Logf(format string, args ...any)
	FailNow()
	Name() string
}

// Reporter is the test handle of a session, for example the result of
// [Core.Reporter]. It is a [TestingT] that also works in a
// [SessionBase.Concurrent] worker and after the end of its test, for example
// in a goroutine of the application. After the end, Error and Errorf fail the
// nearest ancestor session test that still runs, as Log and Logf write to it.
// Fatal, Fatalf, and FailNow also call FailNow of that test. If no session
// test of the session tree runs, Log and Logf write to [os.Stderr], and the
// failure methods panic, as the methods of a [testing.T] after its end do.
//
// After the end of its session, code that has its own test handle in scope
// must use that handle, for example a cleanup that the test registered before
// the session. No type of another package implements Reporter, so a function
// that needs a test handle of any package takes a TestingT.
type Reporter interface {
	TestingT

	sealedReporter()
}

// sessionT is a [Reporter] that knows whether it runs on a [SessionBase.Concurrent] worker.
type sessionT struct {
	*testing.T

	worker bool
	// workerEnded is true after the function of the worker returned. Then the
	// test handle of the worker works as the handle of its session. It is nil
	// for a handle that is not a worker.
	workerEnded *atomic.Bool
	// core is the session of t, or nil. During an execution trace, a failure
	// logs its message into the task of the session.
	core *Core
}

// Error fails the test with the message of args, as [testing.T.Error] does.
func (t sessionT) Error(args ...any) {
	t.T.Helper()
	for g := t.gate(); g != nil; g = g.parent {
		g.t.Helper()
	}
	t.report(true, fmt.Sprintln(args...))
}

// Errorf fails the test with the message of format and args, as
// [testing.T.Errorf] does.
func (t sessionT) Errorf(format string, args ...any) {
	t.T.Helper()
	for g := t.gate(); g != nil; g = g.parent {
		g.t.Helper()
	}
	t.report(true, fmt.Sprintf(format, args...))
}

// Log writes the message of args to the test output, as [testing.T.Log]
// does.
func (t sessionT) Log(args ...any) {
	t.T.Helper()
	for g := t.gate(); g != nil; g = g.parent {
		g.t.Helper()
	}
	t.report(false, fmt.Sprintln(args...))
}

// Logf writes the message of format and args to the test output, as
// [testing.T.Logf] does.
func (t sessionT) Logf(format string, args ...any) {
	t.T.Helper()
	for g := t.gate(); g != nil; g = g.parent {
		g.t.Helper()
	}
	t.report(false, fmt.Sprintf(format, args...))
}

func (t sessionT) FailNow() { t.T.Helper(); t.failNow() }

func (t sessionT) Fatal(args ...any) {
	t.T.Helper()
	for g := t.gate(); g != nil; g = g.parent {
		g.t.Helper()
	}
	t.Error(args...)
	t.failNow()
}

func (t sessionT) Fatalf(format string, args ...any) {
	t.T.Helper()
	for g := t.gate(); g != nil; g = g.parent {
		g.t.Helper()
	}
	t.Errorf(format, args...)
	t.failNow()
}

func (sessionT) sealedReporter() {}

// report writes msg to the test, and fails the test if fail is true. The
// caller formats msg first, because the arguments can take time to format and
// the test can end in that time. If the test of the session has ended, report
// writes to the nearest ancestor session test that runs. See [testGate].
//
// [testing.T.Helper] marks its caller as a helper of 1 test only. So each
// method on the way to report marks itself as a helper of each ancestor test
// too. Then a message to an ancestor test names the line of the caller of the
// [Reporter].
func (t sessionT) report(fail bool, msg string) {
	t.T.Helper()
	for g := t.gate(); g != nil; g = g.parent {
		g.t.Helper()
	}
	if fail && t.tracing() {
		t.traceFailure(strings.TrimSuffix(msg, "\n"))
	}
	target := t.T
	if gate := t.gate(); gate != nil {
		open := gate.enter()
		if open == nil {
			// No session test of the tree runs. Go would print a log to no
			// test, and a failure cannot fail a test.
			if fail {
				panic(t.lateFailure(strings.TrimSuffix(msg, "\n")))
			}
			writeLate(msg)
			return
		}
		defer open.mu.RUnlock()
		target = open.t
	}
	if fail {
		target.Errorf("%s", msg)
		return
	}
	target.Logf("%s", msg)
}

// gate returns the gate of the test of t, or nil for a session that no
// environment created.
func (t sessionT) gate() *testGate {
	if t.core == nil {
		return nil
	}
	return t.core.gate
}

// lateFailure returns the panic message for a failure after the end of the
// session tree of t.
func (t sessionT) lateFailure(msg string) string {
	return fmt.Sprintf("dokime: failure after the end of the session of %s "+
		"(use the test handle in scope after the session ends): %s", t.Name(), msg)
}

// writeLate writes a message after the end of its test to [os.Stderr].
func writeLate(msg string) {
	_, _ = fmt.Fprintf(os.Stderr, "%s\n(reported after the end of the test)\n", strings.TrimSuffix(msg, "\n"))
}

// failNow fails the test and stops the goroutine. On a [SessionBase.Concurrent]
// worker, failNow stops only the worker goroutine, because testing.T.FailNow
// must run on the test goroutine. After the end of the worker, failNow works
// as for its session. After the end of the test, failNow calls FailNow of the
// nearest ancestor session test that runs, as the Fatal method of a sub-test
// that calls FailNow of its parent test.
func (t sessionT) failNow() {
	target := t.T
	if gate := t.gate(); gate != nil {
		open := gate.enter()
		if open == nil {
			panic(t.lateFailure("FailNow"))
		}
		// The deferred call runs first when the goroutine stops.
		defer open.mu.RUnlock()
		target = open.t
	}
	if t.worker && !t.workerEnded.Load() {
		// The Fail method is safe on any goroutine.
		target.Fail()
		runtime.Goexit()
	}
	target.FailNow()
}

// testGate orders the messages of a [Reporter] with the end of the test of a
// session. After its test ends, Go marks the test as done without a lock, so
// a call of a [testing.T] method from another goroutine is a data race.
//
// The gate closes in a cleanup that runs after the other cleanups of the
// session. A message holds the read lock of the gate from its check of ended
// to the call of the [testing.T] method, so the test cannot end in between.
// After the gate closed, the message goes to the gate of the parent session.
// Go ends a parent test only after its sub-tests.
type testGate struct {
	t *testing.T
	// parent is the gate of the parent session, or nil for a top-level test.
	parent *testGate
	mu     sync.RWMutex
	ended  bool
}

// newTestGate creates the gate of the session of the test t. Call it before
// the session registers its cleanups. Then those cleanups run before it
// closes, and the cleanups that t registered earlier run after it closes.
func newTestGate(t *testing.T, parent *testGate) *testGate {
	g := &testGate{t: t, parent: parent}
	t.Cleanup(g.end)
	return g
}

// end waits for the messages that hold the gate and then closes it.
func (g *testGate) end() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.ended = true
}

// enter returns the nearest gate from g to the top-level test that is open,
// with its read lock held. If all gates are closed, enter returns nil.
func (g *testGate) enter() *testGate {
	for ; g != nil; g = g.parent {
		g.mu.RLock()
		if !g.ended {
			return g
		}
		g.mu.RUnlock()
	}
	return nil
}

func (t sessionT) tracing() bool { return t.core != nil && trace.IsEnabled() }

// traceFailure logs msg in the execution trace at the time of the failure, on
// the goroutine of the failure. A program that reads the trace finds the
// work before the failure.
func (t sessionT) traceFailure(msg string) {
	engine.Log(t.core.ctx, traceLogFailure, cutTraceValue(msg, maxTraceText))
}

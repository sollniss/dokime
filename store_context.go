package dokime

import (
	"context"
	"sync/atomic"
	"testing"
)

// StoreOpenContext is the context of the open function of [WithOpen] for 1
// top-level test. Only the open function can use it. The open function also
// receives the test as its first argument.
type StoreOpenContext[S any] struct {
	t      *testing.T
	name   string
	bubble bool
	fork   typedForkFunc[S]
	// done is true after the open function returns. Then Cleanup and SetFork
	// panic, because the store reads the fork function only once, right after
	// the open function returns.
	done atomic.Bool
}

// Name returns the name of the store from [WithName], or "".
func (c *StoreOpenContext[S]) Name() string { return c.name }

// InBubble reports whether the test runs in a bubble, as with
// RunInBubble. A store that keeps a value for later tests can check it,
// because code outside a bubble must not use a value from the bubble.
func (c *StoreOpenContext[S]) InBubble() bool { return c.bubble }

// Cleanup registers a function that runs when the test ends. Call Cleanup
// before the open function returns. Later, Cleanup panics. If the open
// function calls Cleanup and then returns an error, the function also runs.
func (c *StoreOpenContext[S]) Cleanup(fn func()) {
	c.checkOpen("Cleanup")
	c.t.Cleanup(fn)
}

// SetFork sets the fork function of the sub-sessions of this test. It replaces
// the fork function of [WithFork] for this test. For the contract of the fork
// function, see [WithFork].
//
// If the fork needs a value that only the open function has, use SetFork. Call
// SetFork before the open function returns. Later, SetFork panics. fn must not
// be nil.
func (c *StoreOpenContext[S]) SetFork(fn func(t *testing.T, c *StoreForkContext, store S) (childStore S, err error)) {
	c.checkOpen("SetFork")
	if fn == nil {
		panic("dokime: StoreOpenContext.SetFork: the fork function must not be nil")
	}
	c.fork = fn
}

func (c *StoreOpenContext[S]) checkOpen(method string) {
	if c.done.Load() {
		panic("dokime: StoreOpenContext." + method + ": the open function already returned; " +
			"call " + method + " before the open function returns")
	}
}

// StoreForkContext is the context of a fork function for 1 sub-session. Only the
// fork function can use it. The fork function also receives the sub-test as
// its first argument.
type StoreForkContext struct {
	t    *testing.T
	ctx  context.Context //nolint:containedctx // The context of the sub-session, for the fork function only.
	name string
	// label names the store in the failure of a rollback.
	label string
	// done is true after the fork function returns. Then a call of Rollback or
	// IsolatesInPlace panics.
	done atomic.Bool
	// inPlace is true after IsolatesInPlace.
	inPlace atomic.Bool
}

// IsolatesInPlace tells the sub-session that the fork isolates the
// sub-session inside the state of the parent session. Then, if the sub-session
// calls t.Parallel, the parent test fails, also when the fork returns a new
// store value. Call IsolatesInPlace before the fork function returns.
func (c *StoreForkContext) IsolatesInPlace() {
	if c.done.Load() {
		panic("dokime: StoreForkContext.IsolatesInPlace: the fork function already returned; " +
			"call IsolatesInPlace before the fork function returns")
	}
	c.inPlace.Store(true)
}

// Context returns the context of the sub-session. It holds the session of the
// sub-session. Of that session, use only [Core.T], because the session gets
// its store values only after the fork functions return.
func (c *StoreForkContext) Context() context.Context { return c.ctx }

// Name returns the name of the store from [WithName], or "".
func (c *StoreForkContext) Name() string { return c.name }

// Rollback registers a function that runs when the sub-session ends. If the
// function returns an error, the sub-test fails, because later sub-sessions
// can see the data of the sub-session. Call Rollback before the fork function
// returns. Later, Rollback panics. If the fork function calls Rollback and
// then returns an error, the function also runs.
func (c *StoreForkContext) Rollback(fn func() error) {
	if c.done.Load() {
		panic("dokime: StoreForkContext.Rollback: the fork function already returned; " +
			"call Rollback before the fork function returns")
	}
	c.t.Cleanup(func() {
		if err := fn(); err != nil {
			c.t.Errorf("dokime: rollback of store %s failed (sub-session isolation may be broken): %v", c.label, err)
		}
	})
}

// StoreRecorderContext is the context of the function of
// [WithStatementRecorder] that connects the recorder, for 1 top-level test.
// Only that function can use it. That function also receives the test as its
// first argument.
type StoreRecorderContext struct {
	t    *testing.T
	name string
	rec  *StatementRecorder
}

// Name returns the name of the store from [WithName], or "".
func (c *StoreRecorderContext) Name() string { return c.name }

// Recorder returns the recorder to connect with the store value of the test.
func (c *StoreRecorderContext) Recorder() *StatementRecorder { return c.rec }

// This file contains the hooks of [WithBeforeEach] and [WithAfterEach].

package dokime

import (
	"fmt"
	"reflect"
	"runtime/debug"
)

// WithBeforeEach registers a hook that runs before each test body. When the
// hook runs, the session is complete: the session has open stores and an App.
//
// The hook works like a setup of the session: it runs when the session starts,
// before its body. Without options, the hook runs for the session of each call
// of [EnvironmentOf.Run]. With [EverySession], it also runs for the session of
// each call of [SessionBase.Run]. The hooks run in the order of the options.
//
// S is the session type of the environment, or a type that the session
// implements, for example [Session]. For another type, the function that
// creates the environment returns an error.
func WithBeforeEach[S any](fn func(s S), opts ...HookOption) EnvironmentOption {
	return hookEnvironmentOption("WithBeforeEach", false, fn, opts)
}

// WithAfterEach registers a hook that runs when a session ends. The hook runs
// after the body and the sub-sessions of [SessionBase.Run], also the parallel
// ones, and before the other cleanups of the test. Without options, the hook
// runs for the session of each call of [EnvironmentOf.Run]. With
// [EverySession], it also runs for the session of each call of
// [SessionBase.Run]. The hooks run in the order of the options. If the body or
// an earlier hook fails, the hooks also run.
//
// If the session has a parallel sub-session, the hook runs in a cleanup. Go
// cancels t.Context() before the cleanups, so use s.Context() in the hook. It
// ends only after the AfterEach hooks of the session.
//
// For S, see [WithBeforeEach].
func WithAfterEach[S any](fn func(s S), opts ...HookOption) EnvironmentOption {
	return hookEnvironmentOption("WithAfterEach", true, fn, opts)
}

// EverySession runs the hook for each session: for each call of
// [EnvironmentOf.Run], and for each call of [SessionBase.Run] at each level.
// A plain t.Run creates no session, so no hook runs for it. The hooks do not
// run for [SessionBase.Concurrent] workers.
func EverySession() HookOption {
	return hookOption(func(c *hookConfig) { c.everySession = true })
}

// HookOption changes a hook of [WithBeforeEach] or [WithAfterEach]. Only the
// options of this package implement it.
type HookOption interface {
	applyHook(c *hookConfig)
}

// hookOption is the [HookOption] of a function.
type hookOption func(*hookConfig)

func (o hookOption) applyHook(c *hookConfig) { o(c) }

type hookConfig struct {
	everySession bool
}

// The options of type [HookOption].
func _() {
	_ = []HookOption{
		EverySession(),
	}
}

func applyHookOptions(opts []HookOption) hookConfig {
	var cfg hookConfig
	for _, opt := range opts {
		opt.applyHook(&cfg)
	}
	return cfg
}

// hookSpec is a hook of [WithBeforeEach] or [WithAfterEach] without the
// session type. [NewCustomEnvironment] checks the type and builds the
// envHooks.
type hookSpec struct {
	// option is the name of the option for error messages.
	option string
	after  bool
	every  bool
	// param is the type of the parameter of the hook.
	param reflect.Type
	fn    func(any)
}

func hookEnvironmentOption[S any](option string, after bool, fn func(S), opts []HookOption) EnvironmentOption {
	return EnvironmentOptionFunc(func(c *EnvironmentConfig) error {
		if fn == nil {
			return fmt.Errorf("dokime: %s: the hook must not be nil", option)
		}
		c.hooks = append(c.hooks, hookSpec{
			option: option,
			after:  after,
			every:  applyHookOptions(opts).everySession,
			param:  reflect.TypeFor[S](),
			fn:     eraseHook(fn),
		})
		return nil
	})
}

// buildHooks returns the hooks of the options for the session type S. It
// returns an error for a hook whose parameter cannot hold an S.
func buildHooks[S any](specs []hookSpec) (envHooks[S], error) {
	var h envHooks[S]
	session := reflect.TypeFor[S]()
	for _, spec := range specs {
		if !session.AssignableTo(spec.param) {
			return envHooks[S]{}, fmt.Errorf(
				"dokime: %s: the hook takes a %s, but the sessions of the environment have the type %s",
				spec.option, spec.param, session,
			)
		}
		fn := spec.fn
		typed := func(s S) { fn(s) }
		if spec.after {
			h.afterEach = append(h.afterEach, typed)
		} else {
			h.beforeEach = append(h.beforeEach, typed)
		}
		if !spec.every {
			continue
		}
		if spec.after {
			h.subSession.after = append(h.subSession.after, fn)
		} else {
			h.subSession.before = append(h.subSession.before, fn)
		}
	}
	return h, nil
}

type envHooks[S any] struct {
	beforeEach []func(S)
	afterEach  []func(S)
	// subSession holds the hooks with the option [EverySession] a second time,
	// without the session type, so that the sessions of SessionBase.Run can run
	// them.
	subSession subSessionHooks
	// helpers holds the BeforeEach and AfterEach methods of the helpers of the
	// session.
	helpers helperHooks
}

// runBefore runs the BeforeEach hooks of a top-level test. The hooks of the
// helpers run before the hooks of the environment.
func (h *envHooks[S]) runBefore(sess S) {
	h.helpers.runBefore(sess)
	for _, hook := range h.beforeEach {
		hook(sess)
	}
}

// runAfter runs the AfterEach hooks of a top-level test. The hooks of the
// helpers run after the hooks of the environment. See [runEach].
func (h *envHooks[S]) runAfter(t TestingT, sess S) {
	env := len(h.afterEach)
	helpers := h.helpers.afterEachers(sess)
	runEach(t, env+len(helpers), func(i int) {
		if i < env {
			h.afterEach[i](sess)
			return
		}
		helpers[i-env].AfterEach()
	})
}

// runEach calls fn for each index from 0 to n-1, in order. Each call runs in
// its own deferred call, so a hook that stops the goroutine does not skip the
// later hooks. If a call panics, the later calls also run. Then t fails with
// the panic and the stack of the hook, and the first panic continues, also if
// a later hook stopped the goroutine. In a cleanup, package testing drops a
// panic while the goroutine stops, for example after SkipNow of a later hook.
// The failure of t still fails the test.
func runEach(t TestingT, n int, fn func(i int)) {
	var first any
	var stack []byte
	defer func() {
		if first != nil {
			t.Errorf("dokime: AfterEach hook panicked: %v\n\n%s", first, stack)
			panic(first)
		}
	}()
	runEachFrom(0, n, fn, &first, &stack)
}

func runEachFrom(i, n int, fn func(int), first *any, stack *[]byte) {
	if i >= n {
		return
	}
	defer runEachFrom(i+1, n, fn, first, stack)
	defer func() {
		if r := recover(); r != nil && *first == nil {
			*first, *stack = r, debug.Stack()
		}
	}()
	fn(i)
}

// eraseHook returns hook as a function that takes the session as any.
func eraseHook[S any](hook func(S)) func(any) {
	return func(sess any) { hook(sess.(S)) } //nolint:errcheck,forcetypeassert // buildHooks checked the session type.
}

// subSessionHooks holds the hooks of the environment that also run for each
// sub-session. The [Core] has no session type, so the hooks take the session as
// any.
type subSessionHooks struct {
	before []func(any)
	after  []func(any)
}

func (h subSessionHooks) runBefore(sess any) {
	for _, hook := range h.before {
		hook(sess)
	}
}

func (h subSessionHooks) runAfter(t TestingT, sess any) {
	runEach(t, len(h.after), func(i int) { h.after[i](sess) })
}

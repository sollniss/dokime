package dokime

import (
	"sync"
	"testing"
)

// LazyEnv is an environment that dokime creates on its first use. Use it in
// place of an environment from TestMain. A test that does not use the LazyEnv
// does not start its database or its containers.
//
// There is no hook after the last test of a package without TestMain. So the
// resources that the build function opens stay open until the process exits.
// For a cleanup at the end, create the environment in TestMain.
type LazyEnv[S any] struct {
	get func() (*EnvironmentOf[S], error)
}

// NewLazyEnv returns a [LazyEnv] that calls build once, on its first use.
// Tests that use the LazyEnv at the same time wait for the 1 call. If build
// returns an error, each test that uses the LazyEnv fails with that error.
// dokime does not call build again.
//
// build gets no [testing.T], because the environment exists after the end of
// the test that uses it first.
func NewLazyEnv[S any](build func() (*EnvironmentOf[S], error)) *LazyEnv[S] {
	return &LazyEnv[S]{get: sync.OnceValues(build)}
}

// Environment returns the environment. On the first use, it calls the build
// function. If the build function returned an error, Environment fails the
// test and stops it.
func (l *LazyEnv[S]) Environment(t *testing.T) *EnvironmentOf[S] {
	t.Helper()
	env, err := l.get()
	if err != nil {
		t.Fatalf("dokime: create the environment: %v", err)
	}
	return env
}

// Run runs a test as [EnvironmentOf.Run] does.
func (l *LazyEnv[S]) Run(t *testing.T, fn func(s S)) {
	t.Helper()
	l.Environment(t).Run(t, fn)
}

// RunInBubble runs a test as [EnvironmentOf.RunInBubble] does. dokime creates
// the environment before it enters the bubble, so the goroutines of the
// environment do not belong to the bubble of this test.
func (l *LazyEnv[S]) RunInBubble(t *testing.T, fn func(s S)) {
	t.Helper()
	l.Environment(t).RunInBubble(t, fn)
}

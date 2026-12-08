package dokime

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// WithGlobal changes a process-global value for each session. The set
// function runs with the session before its BeforeEach hooks, also for each
// sub-session of [SessionBase.Run]. When the session ends, the function that
// set returns runs:
//
//	dokime.WithGlobal(func(s dokime.Session) (restore func()) {
//		return myapp.SetTransport(httpenv.EgressClientFor(s).Transport)
//	})
//
// [SessionBase.Concurrent] workers use the value of their session. The value is
// process-global, so no test and no sub-session can call t.Parallel. Such a
// call panics. For a logger, use [WithLogOutput], which allows parallel
// sub-sessions.
func WithGlobal(set func(s Session) (restore func())) EnvironmentOption {
	return EnvironmentOptionFunc(func(c *EnvironmentConfig) error {
		if set == nil {
			return errors.New("dokime: WithGlobal: the set function must not be nil")
		}
		c.base.globals = append(c.base.globals, set)
		return nil
	})
}

// installGlobals calls the set functions of [WithGlobal] for the session of t.
// The session of a test body implements [Session].
func installGlobals(t *testing.T, sess any, sets []func(Session) func()) {
	if len(sets) == 0 {
		return
	}
	t.Helper()
	denyParallel(t, []string{"WithGlobal"})
	s, _ := sess.(Session)
	for _, set := range sets {
		if restore := set(s); restore != nil {
			t.Cleanup(restore)
		}
	}
}

// denyParallel marks t with t.Setenv, so that t.Parallel panics in t and in
// its parent tests, as a process-global value needs. If t or a parent test
// already runs in parallel, denyParallel panics with the names of the options.
func denyParallel(t *testing.T, names []string) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			panic(fmt.Sprintf("dokime: %s: %v\n\t"+
				"%s changes a process-global value, so the test and all of its "+
				"ancestors must not call t.Parallel. Drop the t.Parallel call or the option.",
				strings.Join(names, ", "), r, strings.Join(names, " and ")))
		}
	}()
	t.Setenv("DOKIME_PROCESS_GLOBAL", "1")
}

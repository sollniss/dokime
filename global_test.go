package dokime_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
)

// currentTest takes the place of a process-global value of an application,
// for example the transport of an HTTP client that it creates itself.
var currentTest = "none" //nolint:gochecknoglobals // The test needs a process-global value.

func withCurrentTest() dokime.EnvironmentOption {
	return dokime.WithGlobal(func(s dokime.Session) func() {
		prev := currentTest
		currentTest = dokime.CoreOf(s).T().Name()
		return func() { currentTest = prev }
	})
}

func TestWithGlobal_SetsValueForEachSession(t *testing.T) {
	// The test registers this cleanup before httpenv.Run, so it runs after the
	// cleanup of dokime that restores the value.
	t.Cleanup(func() {
		if currentTest != "none" {
			t.Errorf("after the test: %q, want the value from before", currentTest)
		}
	})
	httpenv.Run(t, nil, func(s *httpenv.Session) {
		checkCurrentTest(t, "in the test")
		s.Run("child", func(t *testing.T, s *httpenv.Session) {
			checkCurrentTest(t, "in the sub-session")
			s.Run("grandchild", func(t *testing.T, _ *httpenv.Session) {
				checkCurrentTest(t, "in the nested sub-session")
			})
			checkCurrentTest(t, "after the nested sub-session")
		})
		checkCurrentTest(t, "after the sub-session")
		got := s.Concurrent(2, func(_ dokime.TestingT, _ *httpenv.Session, _ int) string { return currentTest })
		for i, g := range got {
			if g != t.Name() {
				t.Errorf("worker %d: %q, want the value of its session %q", i, g, t.Name())
			}
		}
	}, withCurrentTest())
}

func TestWithGlobal_GetsTypedSession(t *testing.T) {
	var got string
	httpenv.Run(t, nil, func(*httpenv.Session) {}, dokime.WithGlobal(func(s dokime.Session) func() {
		got = fmt.Sprintf("%T", s)
		return nil
	}))
	if got != "*httpenv.Session" {
		t.Errorf("set got a %s, want *httpenv.Session", got)
	}
}

func TestWithGlobal_ParallelSubSessionPanics(t *testing.T) {
	httpenv.Run(t, nil, func(s *httpenv.Session) {
		s.Run("parallel", func(t *testing.T, _ *httpenv.Session) {
			defer func() {
				if r := recover(); r == nil || !strings.Contains(fmt.Sprint(r), "Setenv") {
					t.Errorf("t.Parallel: got panic %v, want the panic of t.Setenv", r)
				}
			}()
			t.Parallel()
		})
	}, withCurrentTest())
}

func TestWithGlobal_RejectsNilSet(t *testing.T) {
	_, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return nil },
		dokime.WithGlobal(nil),
	)
	if err == nil || !strings.Contains(err.Error(), "must not be nil") {
		t.Errorf("expected a nil-set error from httpenv.New, got %v", err)
	}
}

func TestWithGlobal_ParallelTestPanics(t *testing.T) {
	t.Parallel()
	defer func() {
		msg, ok := recover().(string)
		if !ok || !strings.Contains(msg, "dokime: WithGlobal") {
			t.Errorf("expected a panic that names the option, got %q", msg)
		}
	}()
	httpenv.Run(t, nil, func(*httpenv.Session) {}, withCurrentTest())
}

// checkCurrentTest checks that the global value is the name of t. where names
// the place of the check in the failure message.
func checkCurrentTest(t *testing.T, where string) {
	t.Helper()
	if currentTest != t.Name() {
		t.Errorf("%s: %q, want %q", where, currentTest, t.Name())
	}
}

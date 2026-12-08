package dokime_test

import (
	"io"
	"log" //nolint:depguard // A process-global logger that is not slog.
	"net/http"
	"strings"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
)

// globalLogger takes the place of a process-global logger of an application,
// for example the standard logger of logrus.
var globalLogger = log.New(io.Discard, "", 0) //nolint:gochecknoglobals // The test needs a process-global logger.

func withGlobalLogger() dokime.EnvironmentOption {
	return dokime.WithLogOutput(func(out dokime.LogOutput) func() {
		prev := globalLogger.Writer()
		globalLogger.SetOutput(out)
		return func() { globalLogger.SetOutput(prev) }
	})
}

func TestWithLogOutput_RoutesLinesToRunningSubSession(t *testing.T) {
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		httpenv.Run(t, nil, func(s *httpenv.Session) {
			globalLogger.Print("parent-line")
			s.Run("child", func(t *testing.T, _ *httpenv.Session) {
				globalLogger.Print("child-line")
				t.Error("boom")
			})
		}, withGlobalLogger())
	})
	if !failed {
		t.Fatal("expected the probe to fail")
	}
	// Without -v, the test runner prints the output of each test after its
	// FAIL line, so the order shows the test of each line. With -v, the runner
	// prints the output in time order, so the order shows nothing.
	if !testing.Verbose() {
		child := strings.Index(out, "--- FAIL: dokimetest/child")
		parentLine, childLine := strings.Index(out, "parent-line"), strings.Index(out, "child-line")
		if parentLine < 0 || child < 0 || parentLine > child || childLine < child {
			t.Errorf("want parent-line in the parent test and child-line in the child test:\n%s", out)
		}
	}
	if globalLogger.Writer() != io.Discard {
		t.Errorf("globalLogger writes to %T after the test, want the writer from before", globalLogger.Writer())
	}
}

func TestWithLogOutput_RejectsNilSet(t *testing.T) {
	_, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return nil },
		dokime.WithLogOutput(nil),
	)
	if err == nil || !strings.Contains(err.Error(), "must not be nil") {
		t.Errorf("expected a nil-set error from httpenv.New, got %v", err)
	}
}

func TestWithLogOutput_PanicsOnParallelTest(t *testing.T) {
	t.Parallel()

	defer func() {
		msg, ok := recover().(string)
		if !ok || !strings.Contains(msg, "dokime: WithLogOutput") {
			t.Errorf("expected a panic that names the option, got %q", msg)
		}
	}()

	httpenv.Run(t, nil, func(*httpenv.Session) {}, withGlobalLogger())
}

func TestLogOutput_ForSelectsSessionOfContext(t *testing.T) {
	var out dokime.LogOutput
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NotFoundHandler() },
		dokime.WithLogOutput(func(o dokime.LogOutput) func() { out = o; return nil }),
	)
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		parent, parentCtx := s.T(), s.Context()
		//nolint:staticcheck // A nil context selects the session as a context without a session does.
		if got := dokime.OutputTest(out.For(nil)); got != parent {
			t.Errorf("For(nil) writes to %v, want the parent", got)
		}
		s.Run("sequential", func(t *testing.T, _ *httpenv.Session) {
			// No parallel sub-session runs, so a context without a session
			// selects this sub-session.
			if got := dokime.OutputTest(out.For(t.Context())); got != t {
				t.Errorf("For(t.Context()) writes to %v, want this sub-session", got.Name())
			}
			if got := dokime.OutputTest(out.For(parentCtx)); got != parent {
				t.Errorf("For(parent context) writes to %v, want the parent", got.Name())
			}
		})
		for _, name := range []string{"a", "b"} {
			s.Run(name, func(t *testing.T, s *httpenv.Session) {
				t.Parallel()
				if got := dokime.OutputTest(out.For(s.Context())); got != t {
					t.Errorf("For(own context) writes to %v, want %s", got.Name(), t.Name())
				}
				// Parallel sub-sessions run, so a context without a session
				// selects their parent.
				if got := dokime.OutputTest(out.For(t.Context())); got != parent {
					t.Errorf("For(t.Context()) writes to %v, want the parent", got.Name())
				}
			})
		}
	})
}

func TestLogOutputOf_ForSelectsSessionOfRequest(t *testing.T) {
	seen := make(chan *testing.T, 1)
	env, err := httpenv.New(func(_ *testing.T, c *dokime.FactoryContext) http.Handler {
		out := dokime.LogOutputOf(c)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seen <- dokime.OutputTest(out.For(r.Context()))
			w.WriteHeader(http.StatusOK)
		})
	})
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		for _, name := range []string{"a", "b"} {
			s.Run(name, func(t *testing.T, s *httpenv.Session) {
				s.App.GET("/").Expect().Status(http.StatusOK)
				if got := <-seen; got != t {
					t.Errorf("the handler writes to %v, want %s", got.Name(), t.Name())
				}
			})
		}
	})
}

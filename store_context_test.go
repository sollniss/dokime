package dokime_test

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/statement"
)

func newStoreEnv(t *testing.T, opts ...dokime.StoreOption) *httpenv.Environment {
	t.Helper()
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
		dokime.WithStore(newMapStore(), opts...),
	)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestStoreOpenContext_SetForkReplacesWithFork(t *testing.T) {
	var forks []string
	env := newStoreEnv(t,
		dokime.WithName("primary"),
		dokime.WithFork(func(*testing.T, *dokime.StoreForkContext, *mapStore) (*mapStore, error) {
			forks = append(forks, "WithFork")
			return nil, nil //nolint:nilnil // A nil child keeps the store value of the parent.
		}),
		dokime.WithOpen(func(_ *testing.T, c *dokime.StoreOpenContext[*mapStore], s *mapStore) (*mapStore, error) {
			if c.Name() != "primary" {
				t.Errorf("open: Name() = %q, want %q", c.Name(), "primary")
			}
			c.SetFork(func(_ *testing.T, fc *dokime.StoreForkContext, s *mapStore) (*mapStore, error) {
				if fc.Name() != "primary" {
					t.Errorf("fork: Name() = %q, want %q", fc.Name(), "primary")
				}
				forks = append(forks, "SetFork")
				return s, nil
			})
			return s, nil
		}),
	)

	env.Run(t, func(s *httpenv.Session) {
		s.Run("child", func(*testing.T, *httpenv.Session) {})
	})
	if !slices.Equal(forks, []string{"SetFork"}) {
		t.Errorf("forks = %v, want only the fork of SetFork", forks)
	}
}

func TestStoreOpenContext_InBubble(t *testing.T) {
	var inBubble []bool
	env := newStoreEnv(t,
		dokime.WithOpen(func(_ *testing.T, c *dokime.StoreOpenContext[*mapStore], s *mapStore) (*mapStore, error) {
			inBubble = append(inBubble, c.InBubble())
			return s, nil
		}),
	)

	env.Run(t, func(*httpenv.Session) {})
	env.RunInBubble(t, func(*httpenv.Session) {})
	if !slices.Equal(inBubble, []bool{false, true}) {
		t.Errorf("InBubble() in Run and RunInBubble = %v, want [false true]", inBubble)
	}
}

func TestWithOpen_ErrorFailsTestAndRunsCleanup(t *testing.T) {
	cleaned := false
	env := newStoreEnv(t, dokime.WithOpen(
		func(_ *testing.T, c *dokime.StoreOpenContext[*mapStore], _ *mapStore) (*mapStore, error) {
			c.Cleanup(func() { cleaned = true })
			return nil, errors.New("connection refused")
		},
	))

	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		env.Run(t, func(*httpenv.Session) {})
	})
	if !failed || !strings.Contains(out, "failed to open store") || !strings.Contains(out, "connection refused") {
		t.Errorf("want a failure with the error of the open function, got failed=%v:\n%s", failed, out)
	}
	if !cleaned {
		t.Error("the cleanup that the open function registered did not run")
	}
}

func TestWithFork_ErrorFailsSubTestAndRunsRollback(t *testing.T) {
	rolledBack := false
	env := newStoreEnv(
		t,
		dokime.WithFork(func(_ *testing.T, c *dokime.StoreForkContext, _ *mapStore) (*mapStore, error) {
			c.Rollback(func() error {
				rolledBack = true
				return nil
			})
			return nil, errors.New("no savepoint")
		}),
	)

	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		env.Run(t, func(s *httpenv.Session) {
			s.Run("child", func(*testing.T, *httpenv.Session) {})
		})
	})
	if !failed || !strings.Contains(out, "failed to fork store") || !strings.Contains(out, "no savepoint") {
		t.Errorf("want a failure with the error of the fork function, got failed=%v:\n%s", failed, out)
	}
	if !rolledBack {
		t.Error("the rollback that the fork function registered did not run")
	}
}

func TestStatementRecorder_DialectHasDefaultFunctions(t *testing.T) {
	var got dokime.StoreDialect
	var name string
	env := newStoreEnv(t,
		dokime.WithName("cache"),
		dokime.WithStatementRecorder(
			dokime.StoreDialect{Classify: statement.GenericSQL.Classify},
			func(_ *testing.T, c *dokime.StoreRecorderContext, _ *mapStore) error {
				got, name = c.Recorder().Dialect(), c.Name()
				return nil
			},
		),
	)

	env.Run(t, func(*httpenv.Session) {})
	if name != "cache" {
		t.Errorf("Name() = %q, want %q", name, "cache")
	}
	if got.FaultError == nil || got.AbortStatement == nil {
		t.Fatal("the dialect of the recorder has a nil field")
	}
	if err := got.FaultError(dokime.FaultContext{Fault: dokime.FaultDeadlock}); err != nil {
		t.Errorf("default FaultError = %v, want nil", err)
	}
	if s := got.AbortStatement(); s != "" {
		t.Errorf("default AbortStatement = %q, want \"\"", s)
	}
}

func TestStoreOpenContext_SetForkRejectsNil(t *testing.T) {
	var msg string
	env := newStoreEnv(
		t,
		dokime.WithOpen(func(_ *testing.T, c *dokime.StoreOpenContext[*mapStore], s *mapStore) (*mapStore, error) {
			msg = panicMessage(func() { c.SetFork(nil) })
			return s, nil
		}),
	)

	env.Run(t, func(*httpenv.Session) {})
	if !strings.Contains(msg, "must not be nil") {
		t.Errorf("SetFork(nil): panic %q, want a panic about nil", msg)
	}
}

func TestStoreConfig_DialectHasDefaultFunctions(t *testing.T) {
	var got dokime.StoreDialect
	var ok bool
	probe := dokime.StoreOptionFunc(func(sc *dokime.StoreConfig) error {
		got, ok = sc.Dialect()
		return nil
	})
	env := newStoreEnv(t,
		dokime.WithStatementRecorder(
			dokime.StoreDialect{Classify: statement.GenericSQL.Classify},
			func(*testing.T, *dokime.StoreRecorderContext, *mapStore) error { return nil },
		),
		dokime.WithDialect(dokime.StoreDialect{Classify: statement.GenericSQL.Classify}),
		probe,
	)

	env.Run(t, func(*httpenv.Session) {})
	if !ok {
		t.Fatal("Dialect() = ok false, want the dialect of WithDialect")
	}
	if got.FaultError == nil || got.AbortStatement == nil {
		t.Fatal("the dialect of the configuration has a nil field")
	}
	if err := got.FaultError(dokime.FaultContext{Fault: dokime.FaultDeadlock}); err != nil {
		t.Errorf("default FaultError = %v, want nil", err)
	}
	if s := got.AbortStatement(); s != "" {
		t.Errorf("default AbortStatement = %q, want \"\"", s)
	}
}

func TestStoreForkContext_RollbackErrorFailsSubTest(t *testing.T) {
	env := newStoreEnv(t,
		dokime.WithName("primary"),
		dokime.WithFork(func(_ *testing.T, c *dokime.StoreForkContext, s *mapStore) (*mapStore, error) {
			c.Rollback(func() error { return errors.New("restore refused") })
			return s, nil
		}),
	)

	var subFailed bool
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		env.Run(t, func(s *httpenv.Session) {
			var sub *testing.T
			s.Run("child", func(t *testing.T, _ *httpenv.Session) { sub = t })
			subFailed = sub.Failed()
		})
	})
	if !failed || !subFailed {
		t.Errorf("a rollback error must fail the sub-test, got failed=%v subFailed=%v:\n%s", failed, subFailed, out)
	}
	for _, want := range []string{"rollback of store primary failed", "sub-session isolation may be broken", "restore refused"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestWithSnapshotFork_ErrorsFailSubTest(t *testing.T) {
	var snapshotErr, restoreErr error
	env := newStoreEnv(t, dokime.WithSnapshotFork(
		func(_ *testing.T, _ *dokime.StoreForkContext, s *mapStore) (*mapStore, error) { return s, snapshotErr },
		func(*testing.T, *dokime.StoreForkContext, *mapStore, *mapStore) error { return restoreErr },
	))
	run := func() (bool, string) {
		return dokimetest.FailedOutput(func(t *testing.T) {
			env.Run(t, func(s *httpenv.Session) {
				s.Run("child", func(*testing.T, *httpenv.Session) {})
			})
		})
	}

	snapshotErr, restoreErr = errors.New("no snapshot"), nil
	if failed, out := run(); !failed || !strings.Contains(out, "failed to fork store") ||
		!strings.Contains(out, "no snapshot") {
		t.Errorf("a snapshot error must fail the fork, got failed=%v:\n%s", failed, out)
	}

	snapshotErr, restoreErr = nil, errors.New("no restore")
	if failed, out := run(); !failed || !strings.Contains(out, "isolation may be broken") ||
		!strings.Contains(out, "no restore") {
		t.Errorf("a restore error must fail the sub-test, got failed=%v:\n%s", failed, out)
	}
}

func TestWithSnapshotFork_FunctionsGetSubTestAndContext(t *testing.T) {
	var got []string
	env := newStoreEnv(t,
		dokime.WithName("main"),
		dokime.WithSnapshotFork(
			func(t *testing.T, c *dokime.StoreForkContext, s *mapStore) (*mapStore, error) {
				got = append(got, "snapshot "+c.Name()+" "+t.Name())
				return s, nil
			},
			func(t *testing.T, c *dokime.StoreForkContext, _, _ *mapStore) error {
				got = append(got, "restore "+c.Name()+" "+t.Name())
				return nil
			},
		),
	)
	env.Run(t, func(s *httpenv.Session) {
		s.Run("child", func(*testing.T, *httpenv.Session) {})
	})
	want := []string{
		"snapshot main " + t.Name() + "/child",
		"restore main " + t.Name() + "/child",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// panicMessage returns the panic message of fn, or "" if fn does not panic.
func panicMessage(fn func()) (msg string) {
	defer func() {
		if r := recover(); r != nil {
			msg = fmt.Sprint(r)
		}
	}()
	fn()
	return ""
}

func TestStoreContexts_PanicAfterTheFunctionReturns(t *testing.T) {
	var (
		oc *dokime.StoreOpenContext[*mapStore]
		fc *dokime.StoreForkContext
	)
	env := newStoreEnv(t,
		dokime.WithOpen(func(_ *testing.T, c *dokime.StoreOpenContext[*mapStore], s *mapStore) (*mapStore, error) {
			oc = c
			return s, nil
		}),
		dokime.WithFork(func(_ *testing.T, c *dokime.StoreForkContext, s *mapStore) (*mapStore, error) {
			fc = c
			return s, nil
		}),
	)

	env.Run(t, func(s *httpenv.Session) {
		s.Run("child", func(*testing.T, *httpenv.Session) {})
		for name, call := range map[string]func(){
			"StoreOpenContext.Cleanup": func() { oc.Cleanup(func() {}) },
			"StoreOpenContext.SetFork": func() {
				oc.SetFork(func(_ *testing.T, _ *dokime.StoreForkContext, s *mapStore) (*mapStore, error) { return s, nil })
			},
			"StoreForkContext.Rollback": func() { fc.Rollback(func() error { return nil }) },
		} {
			if msg := panicMessage(call); !strings.Contains(msg, "already returned") {
				t.Errorf("%s after the return: panic %q, want a panic about the return", name, msg)
			}
		}
	})
}

package dokime_test

import (
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/ext"
	"github.com/sollniss/dokime/httpenv"
)

func TestSub_RunsInDeclarationOrder(t *testing.T) {
	var order []string
	httpenv.Run(t, nil, func(s *httpenv.Session) {
		order = append(order, "parent-start")
		s.Run("first", func(_ *testing.T, child *httpenv.Session) {
			order = append(order, "first")
			child.Run("nested", func(*testing.T, *httpenv.Session) {
				order = append(order, "nested")
			})
		})
		s.Run("second", func(*testing.T, *httpenv.Session) {
			order = append(order, "second")
		})
		order = append(order, "parent-end")
	})

	want := []string{"parent-start", "first", "nested", "second", "parent-end"}
	if !slices.Equal(order, want) {
		t.Fatalf("order = %v, want %v", order, want)
	}
}

func TestSub_ParallelSubTestFailsWithInPlaceIsolation(t *testing.T) {
	// With isolation in place, parallel sub-tests change the state of the
	// other sub-tests, so dokime must fail the parent test.
	counterFork := func(_ *testing.T, c *dokime.StoreForkContext, s *counterStore) (*counterStore, error) {
		saved := s.count
		c.Rollback(func() error {
			s.count = saved
			return nil
		})
		return s, nil
	}
	// A fork that returns a nil child keeps the parent instance, so it also
	// gives isolation in place.
	nilFork := func(_ *testing.T, c *dokime.StoreForkContext, s *mapStore) (*mapStore, error) {
		snapshot := maps.Clone(s.data)
		c.Rollback(func() error {
			s.data = snapshot
			return nil
		})
		return nil, nil //nolint:nilnil // A nil child keeps the store value of the parent.
	}

	for _, tc := range []struct {
		name string
		opts []dokime.EnvironmentOption
		want []string
	}{
		{
			name: "single store",
			opts: []dokime.EnvironmentOption{dokime.WithStore(newMapStore(), dokime.WithFork(forkMapStore))},
			want: []string{"calls t.Parallel", "is isolated in place"},
		},
		{
			name: "multiple stores",
			opts: []dokime.EnvironmentOption{
				dokime.WithStore(newMapStore(), dokime.WithFork(forkMapStore)),
				dokime.WithStore(&counterStore{}, dokime.WithFork(counterFork)),
			},
			want: []string{"are isolated in place"},
		},
		{
			name: "nil child",
			opts: []dokime.EnvironmentOption{dokime.WithStore(newMapStore(), dokime.WithFork(nilFork))},
			want: []string{"is isolated in place"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failed, out := dokimetest.FailedOutput(func(t *testing.T) {
				env, err := httpenv.New(
					func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
					tc.opts...,
				)
				if err != nil {
					t.Fatal(err)
				}
				env.Run(t, func(s *httpenv.Session) {
					s.Run("p1", func(t *testing.T, _ *httpenv.Session) { t.Parallel() })
					s.Run("p2", func(t *testing.T, _ *httpenv.Session) { t.Parallel() })
				})
			})
			if !failed {
				t.Fatalf("expected the parallel sub-tests to fail the test:\n%s", out)
			}
			for _, want := range tc.want {
				if !strings.Contains(out, want) {
					t.Errorf("output does not contain %q:\n%s", want, out)
				}
			}
		})
	}
}

func TestSub_ParallelSubTestPassesWithoutInPlaceIsolation(t *testing.T) {
	inPlace := []dokime.EnvironmentOption{dokime.WithStore(newMapStore(), dokime.WithFork(forkMapStore))}
	for _, tc := range []struct {
		name string
		opts []dokime.EnvironmentOption
		sub  func(t *testing.T, s *httpenv.Session)
	}{
		// If no store gives isolation in place, parallel sub-tests cannot
		// break the state that the sub-tests share.
		{"no store", nil, func(t *testing.T, _ *httpenv.Session) { t.Parallel() }},
		// A sub-test that skips, or that is not parallel and completes, does
		// not use t.Parallel in a wrong way.
		{"skip", inPlace, func(t *testing.T, _ *httpenv.Session) { t.Skip("not parallel") }},
		{"sequential", inPlace, func(_ *testing.T, s *httpenv.Session) { s.Store[*mapStore]().Ref.Set("seq", "1") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			newServeMuxEnv(t, tc.opts...).Run(t, func(s *httpenv.Session) {
				s.Run("sub", tc.sub)
			})
		})
	}
}

// newServeMuxEnv creates an environment with an empty application.
func newServeMuxEnv(t *testing.T, opts ...dokime.EnvironmentOption) *httpenv.Environment {
	t.Helper()
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
		opts...,
	)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestSub_ParallelSubTestsGetOwnCopyOfForkedStore(t *testing.T) {
	base := newMapStore()
	base.Set("base", "yes")
	env := newServeMuxEnv(t, dokime.WithStore(base, dokime.WithFork(copyForkMapStore)))

	var mu sync.Mutex
	var copies []*mapStore
	t.Run("group", func(t *testing.T) {
		env.Run(t, func(s *httpenv.Session) {
			for _, name := range []string{"p1", "p2", "p3", "p4"} {
				s.Run(name, func(t *testing.T, child *httpenv.Session) {
					t.Parallel()
					ms := child.Store[*mapStore]().Ref
					if v, ok := ms.Get("base"); !ok || v != "yes" {
						t.Errorf("child copy missing parent data, got %q %v", v, ok)
					}
					ms.Set("own", name)
					mu.Lock()
					copies = append(copies, ms)
					mu.Unlock()
				})
			}
		})
	})
	// t.Run returns only after the parallel sub-tests end.

	if len(copies) != 4 {
		t.Fatalf("got %d copies, want 4", len(copies))
	}
	seen := map[*mapStore]bool{base: true}
	for _, c := range copies {
		if seen[c] {
			t.Error("2 parallel sub-tests share a store value")
		}
		seen[c] = true
	}
	if _, ok := base.Get("own"); ok {
		t.Error("a write of a sub-test reached the parent store")
	}
}

func TestSessionFromContext_ReturnsSessionOfContext(t *testing.T) {
	httpenv.Run(t, nil, func(s *httpenv.Session) {
		got, ok := dokime.SessionFromContext(s.Context())
		if !ok || got != dokime.CoreOf(s) {
			t.Errorf("expected the session from its own context, got %v (ok=%v)", got, ok)
		}
		if _, found := dokime.SessionFromContext(t.Context()); found {
			t.Error("the context of the test must not carry a session")
		}

		roundTripped, ok := dokime.SessionFromContext(ext.Attach(t.Context(), s, s.ID(), ""))
		if !ok || roundTripped != dokime.CoreOf(s) {
			t.Error("ext.Attach/SessionFromContext round-trip failed")
		}
	})
}

func TestSessionByID_ResolvesEverySessionOfTree(t *testing.T) {
	httpenv.Run(t, nil, func(s *httpenv.Session) {
		if s.ID() == "" {
			t.Fatal("expected a non-empty session id")
		}
		if got, ok := ext.SessionByID(s, s.ID()); !ok || dokime.CoreOf(got) != dokime.CoreOf(s) {
			t.Errorf("session did not resolve its own id, got %v (ok=%v)", got, ok)
		}
		s.Run("child", func(t *testing.T, child *httpenv.Session) {
			if child.ID() == s.ID() {
				t.Error("child must have its own id")
			}
			// Any session of the tree resolves any other session.
			if got, ok := ext.SessionByID(s, child.ID()); !ok || dokime.CoreOf(got) != dokime.CoreOf(child) {
				t.Error("parent did not resolve the child's id")
			}
		})
		if _, ok := ext.SessionByID(s, "no-such-id"); ok {
			t.Error("unknown id must not resolve")
		}
	})
}

func TestSub_FailedSubTestThatCallsParallelIsParallel(t *testing.T) {
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		env, err := httpenv.New(
			func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
			dokime.WithStore(newMapStore(), dokime.WithFork(forkMapStore)),
		)
		if err != nil {
			t.Fatal(err)
		}
		env.Run(t, func(s *httpenv.Session) {
			s.Run("p1", func(t *testing.T, _ *httpenv.Session) {
				t.Error("failure before t.Parallel")
				t.Parallel()
			})
		})
	})
	if !failed {
		t.Fatalf("expected the test to fail:\n%s", out)
	}
	if want := "calls t.Parallel"; !strings.Contains(out, want) {
		t.Errorf("output does not contain %q:\n%s", want, out)
	}
}

// TestSubSkipProbe runs in the process of TestSub_SubTestThatGoDoesNotRun.
func TestSubSkipProbe(t *testing.T) {
	mode := os.Getenv("DOKIME_SUB_SKIP_PROBE")
	if mode == "" {
		t.Skip("only runs in the process of TestSub_SubTestThatGoDoesNotRun")
	}
	httpenv.Run(t, nil, func(s *httpenv.Session) {
		s.Run("a", func(t *testing.T, _ *httpenv.Session) {
			fmt.Println("probe-ran a")
			if mode == "fail" {
				t.Error("intentional failure")
			}
		})
		s.Run("b", func(*testing.T, *httpenv.Session) { fmt.Println("probe-ran b") })
		fmt.Println("probe-ran parent-end")
	})
}

func TestSub_SubTestThatGoDoesNotRun(t *testing.T) {
	probe := func(t *testing.T, mode string, flags ...string) (string, error) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), os.Args[0], append(flags, "-test.v")...)
		cmd.Env = append(os.Environ(), "DOKIME_SUB_SKIP_PROBE="+mode)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	check := func(t *testing.T, out string, ran ...string) {
		t.Helper()
		if strings.Contains(out, "panic:") {
			t.Fatalf("the process panicked:\n%s", out)
		}
		for _, name := range []string{"a", "b", "parent-end"} {
			if got, want := strings.Contains(out, "probe-ran "+name+"\n"), slices.Contains(ran, name); got != want {
				t.Errorf("%s ran = %v, want %v:\n%s", name, got, want, out)
			}
		}
	}

	t.Run("run flag", func(t *testing.T) {
		out, err := probe(t, "pass", "-test.run=^TestSubSkipProbe$/^a$")
		if err != nil {
			t.Fatalf("probe: %v\n%s", err, out)
		}
		check(t, out, "a", "parent-end")
	})
	t.Run("failfast flag", func(t *testing.T) {
		out, err := probe(t, "fail", "-test.run=^TestSubSkipProbe$", "-test.failfast")
		if err == nil {
			t.Fatalf("the probe passed, want a failure:\n%s", out)
		}
		check(t, out, "a", "parent-end")
	})
}

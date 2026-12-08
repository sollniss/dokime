package ext_test

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/ext"
	"github.com/sollniss/dokime/httpenv"
)

// The tests in this file use only the public API, as an outside protocol
// package does. They define the types of 2 such packages.

type (
	partKeyA struct{}
	partKeyB struct{}
	treeA    struct{ starts int }
	sessA    struct{ name string }
)

// lifecycle records the calls of the part functions.
type lifecycle struct {
	mu     sync.Mutex
	events []string
}

func (l *lifecycle) add(e string) {
	l.mu.Lock()
	l.events = append(l.events, e)
	l.mu.Unlock()
}

func (l *lifecycle) get() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.events)
}

// withPart is an option of a protocol package that adds its part.
func withPart(key any, l *lifecycle) dokime.EnvironmentOption {
	return dokime.EnvironmentOptionFunc(func(c *dokime.EnvironmentConfig) error {
		return ext.AddPart(c, ext.Part{
			Key: key,
			Start: func(s *dokime.Core) error {
				l.add("start " + s.T().Name())
				return nil
			},
			Child: func(parent, child *dokime.Core) {
				l.add("child " + parent.T().Name() + " > " + child.T().Name())
			},
			EndChild: func(child *dokime.Core) {
				l.add("end " + child.T().Name())
			},
		})
	})
}

func TestPart_RunsStartChildAndEndChildInOrder(t *testing.T) {
	var l lifecycle
	t.Run("top", func(t *testing.T) {
		httpenv.Run(t, nil, func(s *httpenv.Session) {
			s.Run("sub", func(_ *testing.T, _ *httpenv.Session) {})
		}, withPart(partKeyA{}, &l))
	})
	top := t.Name() + "/top"
	want := []string{
		"start " + top,
		"child " + top + " > " + top + "/sub",
		"end " + top + "/sub",
	}
	if got := l.get(); !slices.Equal(got, want) {
		t.Fatalf("events:\n got %q\nwant %q", got, want)
	}
}

func TestAddPart_AddsOnePartPerKey(t *testing.T) {
	for _, tc := range []struct {
		name         string
		keyB         any
		wantA, wantB int
	}{
		// The environment keeps the first part of a key.
		{"same key", partKeyA{}, 1, 0},
		{"2 keys", partKeyB{}, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var a, b lifecycle
			httpenv.Run(t, nil, func(*httpenv.Session) {},
				withPart(partKeyA{}, &a), withPart(tc.keyB, &b))
			if len(a.get()) != tc.wantA || len(b.get()) != tc.wantB {
				t.Fatalf("events %q and %q, want %d and %d", a.get(), b.get(), tc.wantA, tc.wantB)
			}
		})
	}
}

func TestAddPart_RejectsInvalidKey(t *testing.T) {
	for _, tc := range []struct {
		name string
		key  any
		want string
	}{
		{"nil", nil, "must not be nil"},
		{"not comparable", []int{1}, "not comparable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := httpenv.New(nil, dokime.EnvironmentOptionFunc(func(c *dokime.EnvironmentConfig) error {
				return ext.AddPart(c, ext.Part{Key: tc.key})
			}))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got error %v, want one with %q", err, tc.want)
			}
		})
	}
}

func TestPart_ValidateErrorFailsNewEnvironment(t *testing.T) {
	var got reflect.Type
	opt := dokime.EnvironmentOptionFunc(func(c *dokime.EnvironmentConfig) error {
		return ext.AddPart(c, ext.Part{
			Key: partKeyA{},
			Validate: func(_ *dokime.EnvironmentConfig, session reflect.Type) error {
				got = session
				return errors.New("protoA: no entry point")
			},
		})
	})

	type custom struct {
		dokime.SessionBase[*custom]
	}
	_, err := dokime.NewCustomEnvironment(func(*testing.T, *dokime.FactoryContext) *custom {
		return &custom{}
	}, opt)
	if err == nil || err.Error() != "protoA: no entry point" {
		t.Fatalf("NewCustomEnvironment: got %v", err)
	}
	if got != reflect.TypeFor[*custom]() {
		t.Errorf("session type: got %v", got)
	}

	if _, err = httpenv.New(nil, opt); err == nil {
		t.Fatal("httpenv.New must run Validate too")
	}
	if got != reflect.TypeFor[*httpenv.Session]() {
		t.Errorf("session type: got %v", got)
	}
}

func TestPart_StartErrorStopsTestBeforeBody(t *testing.T) {
	opt := dokime.EnvironmentOptionFunc(func(c *dokime.EnvironmentConfig) error {
		return ext.AddPart(c, ext.Part{
			Key:   partKeyA{},
			Start: func(*dokime.Core) error { return errors.New("protoA: broker down") },
		})
	})
	ran := false
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		httpenv.Run(t, nil, func(*httpenv.Session) { ran = true }, opt)
	})
	if !failed || ran {
		t.Fatalf("a Start error must stop the test: failed %v, body ran %v", failed, ran)
	}
	if !strings.Contains(out, "protoA: broker down") {
		t.Errorf("output must show the error:\n%s", out)
	}
}

func TestTreeValue_IsSharedBySubTestsAndWorkers(t *testing.T) {
	httpenv.Run(t, nil, func(s *httpenv.Session) {
		root := ext.TreeValue(s, func(*dokime.Core) *treeA { return &treeA{starts: 1} })
		s.Run("sub", func(t *testing.T, sub *httpenv.Session) {
			if v := ext.TreeValue(sub, func(*dokime.Core) *treeA { return &treeA{} }); v != root {
				t.Error("a sub-test must share the value of the tree")
			}
		})
		s.Concurrent(2, func(t dokime.TestingT, w *httpenv.Session, _ int) struct{} {
			if v := ext.TreeValue(w, func(*dokime.Core) *treeA { return &treeA{} }); v != root {
				t.Error("a worker must share the value of the tree")
			}
			return struct{}{}
		})
	})
}

func TestTreeValue_IsNotSharedAcrossTopLevelTests(t *testing.T) {
	var first *treeA
	for _, name := range []string{"a", "b"} {
		t.Run(name, func(t *testing.T) {
			httpenv.Run(t, nil, func(s *httpenv.Session) {
				v := ext.TreeValue(s, func(*dokime.Core) *treeA { return &treeA{} })
				if v == first {
					t.Error("2 top-level tests must not share a value")
				}
				first = v
			})
		})
	}
}

func TestSessionValue_IsSharedByWorkersNotSubTests(t *testing.T) {
	httpenv.Run(t, nil, func(s *httpenv.Session) {
		root := ext.SessionValue(s, func(*dokime.Core) *sessA { return &sessA{name: "root"} })
		s.Run("sub", func(t *testing.T, sub *httpenv.Session) {
			newSub := func(*dokime.Core) *sessA { return &sessA{name: "sub"} }
			if v := ext.SessionValue(sub, newSub); v == root {
				t.Error("a sub-test must have its own value")
			}
		})
		s.Concurrent(2, func(t dokime.TestingT, w *httpenv.Session, _ int) struct{} {
			if v := ext.SessionValue(w, func(*dokime.Core) *sessA { return &sessA{} }); v != root {
				t.Error("a worker must share the value of its session")
			}
			return struct{}{}
		})
	})
}

// flags is the value of a request of a protocol.
type flags uint8

func TestRequestContext_CarriesSessionSpanAndValue(t *testing.T) {
	httpenv.Run(t, nil, func(s *httpenv.Session) {
		sp := dokime.CoreOf(s).StartSpan("Consume", "", "orders.created")
		ctx := ext.RequestContext(t.Context(), s, sp, flags(3))

		if got, ok := dokime.SessionFromContext(ctx); !ok || got != dokime.CoreOf(s) {
			t.Error("the context must hold the session")
		}
		if _, id := ext.IDs(ctx); id != sp.ID() {
			t.Errorf("span ID: got %q, want %q", id, sp.ID())
		}
		if v, ok := ext.RequestValue[flags](ctx); !ok || v != 3 {
			t.Errorf("RequestValue: got %v %v", v, ok)
		}
		if _, ok := ext.RequestValue[string](ctx); ok {
			t.Error("RequestValue must check the type")
		}
	})
}

func TestAttach_RestoresSessionAndSpanFromIDs(t *testing.T) {
	httpenv.Run(t, nil, func(s *httpenv.Session) {
		sp := dokime.CoreOf(s).StartSpan("Consume", "", "orders.created")
		ctx := ext.RequestContext(t.Context(), s, sp, flags(3))

		session, span := ext.IDs(ctx)
		server := ext.Attach(t.Context(), s, session, span)
		if got, ok := dokime.SessionFromContext(server); !ok || got != dokime.CoreOf(s) {
			t.Error("Attach must give the session of the ID")
		}
		if _, id := ext.IDs(server); id != sp.ID() {
			t.Errorf("Attach span ID: got %q, want %q", id, sp.ID())
		}
		if ext.Attach(ctx, s, "", "") != ctx {
			t.Error("Attach without IDs must return the context")
		}
	})
}

func TestAllocs_HotPathsStayWithinLimits(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector adds allocations")
	}
	httpenv.Run(t, nil, func(s *httpenv.Session) {
		core := dokime.CoreOf(s)
		ext.TreeValue(core, func(*dokime.Core) *treeA { return &treeA{} })
		ext.SessionValue(core, func(*dokime.Core) *sessA { return &sessA{} })
		sp := core.StartSpan("Consume", "", "orders.created")
		ctx := ext.RequestContext(t.Context(), core, sp, flags(1))

		for _, tc := range []struct {
			name  string
			limit float64
			fn    func()
		}{
			{"TreeValue", 0, func() { ext.TreeValue(core, func(*dokime.Core) *treeA { return &treeA{} }) }},
			{"SessionValue", 0, func() { ext.SessionValue(core, func(*dokime.Core) *sessA { return &sessA{} }) }},
			{"RequestContext", 1, func() { ext.RequestContext(t.Context(), core, sp, flags(1)) }},
			{"RequestValue", 0, func() { ext.RequestValue[flags](ctx) }},
			{"IDs", 0, func() { ext.IDs(ctx) }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				got := testing.AllocsPerRun(100, tc.fn)
				t.Logf("allocations: %v (limit %v)", got, tc.limit)
				if got > tc.limit {
					t.Errorf("allocations: got %v, want at most %v", got, tc.limit)
				}
			})
		}
	})
}

// message is the payload of a call of a protocol. It renders its body in failure
// messages through dokime.CallDetail.
type message struct{ body string }

func (m *message) DescribeDetail(bool) string { return "\n--- message ---\n" + m.body }

// countFailure records the call on the upstream "bus" and fails a count
// assertion on it. It returns whether the test failed and its output.
func countFailure(call dokime.Call) (failed bool, out string) {
	return dokimetest.FailedOutput(func(t *testing.T) {
		httpenv.Run(t, nil, func(s *httpenv.Session) {
			bus := s.Upstream[*dokime.Recorder]("bus")
			bus.Ref.Record(call)
			bus.CallsMatching(dokime.MatcherFunc("orders.created", func(c *dokime.Call) bool {
				return c.Route == "orders.created"
			})).Count(2)
		}, dokime.WithUpstream("bus", func(_ *testing.T, c *dokime.UpstreamContext) (*dokime.Recorder, error) {
			return c.Recorder(), nil
		}))
	})
}

func TestCallDetail_AppearsInFailureOutput(t *testing.T) {
	failed, out := countFailure(dokime.Call{Op: "pub", Route: "orders.created", Exchange: &message{body: `{"id":7}`}})
	if !failed {
		t.Fatal("expected the wrong count to fail the test")
	}
	if !strings.Contains(out, "--- message ---") || !strings.Contains(out, `{"id":7}`) {
		t.Errorf("output must show the detail of the last call:\n%s", out)
	}
}

func TestCall_SeparatesTargetAndRouteWithoutSlash(t *testing.T) {
	failed, out := countFailure(dokime.Call{Op: "pub", Route: "orders.created"})
	if !failed {
		t.Fatal("expected the wrong count to fail the test")
	}
	if !strings.Contains(out, "pub bus orders.created") {
		t.Errorf("output must separate the target and a route without a slash:\n%s", out)
	}
}

// hooks is an environment value that the options of a protocol add to.
type hooks struct{ names []string }

func withHook(name string) dokime.EnvironmentOption {
	return dokime.EnvironmentOptionFunc(func(c *dokime.EnvironmentConfig) error {
		h := ext.Config[hooks](c)
		h.names = append(h.names, name)
		return nil
	})
}

func TestConfig_EachEnvironmentHasItsOwnValue(t *testing.T) {
	envA, err := httpenv.New(nil, withHook("a1"), withHook("a2"))
	if err != nil {
		t.Fatal(err)
	}
	envB, err := httpenv.New(nil, withHook("b1"))
	if err != nil {
		t.Fatal(err)
	}
	read := func(env *httpenv.Environment) (got []string) {
		t.Run("read", func(t *testing.T) {
			env.Run(t, func(s *httpenv.Session) {
				if h, ok := dokime.EnvValue[*hooks](s); ok {
					got = h.names
				}
			})
		})
		return got
	}
	if got := read(envA); !slices.Equal(got, []string{"a1", "a2"}) {
		t.Errorf("environment A: got %q", got)
	}
	if got := read(envB); !slices.Equal(got, []string{"b1"}) {
		t.Errorf("environment B: got %q", got)
	}
}

// rules is a tree value of a protocol that removes the rules of a sub-test when
// the sub-test ends.
type rules struct {
	mu     sync.Mutex
	owners []string
	log    *lifecycle
}

func (r *rules) CleanupSubSession(child dokime.Session) {
	r.mu.Lock()
	r.owners = slices.DeleteFunc(r.owners, func(id string) bool { return id == dokime.CoreOf(child).ID() })
	r.mu.Unlock()
	r.log.add("cleanup " + dokime.CoreOf(child).T().Name())
}

func (r *rules) add(s dokime.Session) {
	core := dokime.CoreOf(s)
	r.mu.Lock()
	r.owners = append(r.owners, core.ID())
	r.mu.Unlock()
}

var _ ext.SubSessionCleaner = (*rules)(nil)

func TestSubSessionCleaner_RunsAfterSubTestCleanups(t *testing.T) {
	var l lifecycle
	newRules := func(*dokime.Core) *rules { return &rules{log: &l} }
	t.Run("top", func(t *testing.T) {
		httpenv.Run(t, nil, func(s *httpenv.Session) {
			r := ext.TreeValue(s, newRules)
			r.add(s)
			s.Run("sub", func(t *testing.T, sub *httpenv.Session) {
				t.Cleanup(func() { l.add("body cleanup") })
				// The value exists before the sub-test. The sub-test adds
				// a rule.
				ext.TreeValue(sub, newRules).add(sub)
			})
			r.mu.Lock()
			defer r.mu.Unlock()
			if !slices.Equal(r.owners, []string{s.ID()}) {
				t.Errorf("after the sub-test, the rules are %q, want only the rule of the parent", r.owners)
			}
		})
	})
	want := []string{"body cleanup", "cleanup " + t.Name() + "/top/sub"}
	if got := l.get(); !slices.Equal(got, want) {
		t.Fatalf("events:\n got %q\nwant %q", got, want)
	}
}

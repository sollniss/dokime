package dokime_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/ext"
	"github.com/sollniss/dokime/httpenv"
)

// hookLog records the hook events of all sessions and all goroutines.
type hookLog struct {
	mu     sync.Mutex
	events []string
}

func (l *hookLog) add(e string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, e)
}

func (l *hookLog) get() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.events)
}

// hookSession has helpers with hook methods, in each struct form that dokime
// can use.
type hookSession struct {
	dokime.SessionBase[*hookSession]

	Log    *hookLog
	Seeder seeder
	Group  hookGroup
}

// seeder keeps the state from BeforeEach, because its receiver is a pointer.
type seeder struct {
	dokime.Self[*hookSession]

	Seeded string
}

func (h *seeder) BeforeEach() {
	h.Seeded = h.Owner.T().Name()
	h.Owner.Log.add("seeder.before")
}

func (h *seeder) AfterEach() { h.Owner.Log.add("seeder.after") }

// hookGroup holds no Self of its own. It embeds 1 helper, whose hooks Go
// promotes, so they run as the hooks of the group. It holds another helper in
// a named field, whose hooks run on their own.
type hookGroup struct {
	promotedHelper

	Named namedHelper
}

type promotedHelper struct{ dokime.Self[*hookSession] }

func (p promotedHelper) BeforeEach() { p.Owner.Log.add("promoted.before") }

type namedHelper struct{ dokime.Self[*hookSession] }

func (n namedHelper) BeforeEach() { n.Owner.Log.add("named.before") }

func (n namedHelper) AfterEach() { n.Owner.Log.add("named.after") }

func newHookEnv(t *testing.T, log *hookLog, opts ...dokime.EnvironmentOption) *dokime.EnvironmentOf[*hookSession] {
	t.Helper()
	env, err := dokime.NewCustomEnvironment(func(*testing.T, *dokime.FactoryContext) *hookSession {
		return &hookSession{Log: log}
	}, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestHelperHooks_RunAroundEachTopLevelTest(t *testing.T) {
	log := &hookLog{}
	env := newHookEnv(t, log,
		dokime.WithBeforeEach(func(*hookSession) { log.add("env.before") }),
		dokime.WithAfterEach(func(*hookSession) { log.add("env.after") }),
	)

	env.Run(t, func(s *hookSession) {
		if s.Seeder.Seeded != t.Name() {
			t.Errorf("state set in BeforeEach must reach the body, got %q", s.Seeder.Seeded)
		}
		log.add("body")
		s.Run("child", func(t *testing.T, s *hookSession) {
			if s.Seeder.Seeded == "" {
				t.Error("a sub-test must inherit what BeforeEach set up")
			}
			log.add("child")
		})
		s.Concurrent(2, func(dokime.TestingT, *hookSession, int) struct{} { return struct{}{} })
	})

	want := []string{
		"seeder.before", "promoted.before", "named.before", "env.before",
		"body", "child",
		"env.after", "named.after", "seeder.after",
	}
	if got := log.get(); !slices.Equal(got, want) {
		t.Fatalf("events:\n got %v\nwant %v", got, want)
	}
}

func TestWithBeforeEach_RejectsHookOfOtherSessionType(t *testing.T) {
	_, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return nil },
		dokime.WithBeforeEach(func(*hookSession) {}),
	)
	if err == nil || !strings.Contains(err.Error(), "WithBeforeEach") || !strings.Contains(err.Error(), "hookSession") {
		t.Errorf("expected an error that names the option and the hook type, got %v", err)
	}
}

func TestWithBeforeEach_AcceptsInterfaceOfSession(t *testing.T) {
	var got dokime.Session
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return nil },
		dokime.WithBeforeEach(func(s dokime.Session) { got = s }),
	)
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *httpenv.Session) {
		if got != dokime.Session(s) {
			t.Errorf("the hook got %v, want the session of the test", got)
		}
	})
}

func TestWithAfterEach_RejectsNilHook(t *testing.T) {
	_, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return nil },
		dokime.WithAfterEach[*httpenv.Session](nil),
	)
	if err == nil || !strings.Contains(err.Error(), "WithAfterEach") {
		t.Errorf("expected an error that names the option, got %v", err)
	}
}

func TestAfterEach_RunsWhenTestFails(t *testing.T) {
	t.Run("env hook", func(t *testing.T) {
		var ran atomic.Bool
		env, err := httpenv.New(
			func(*testing.T, *dokime.FactoryContext) http.Handler { return nil },
			dokime.WithAfterEach(func(*httpenv.Session) { ran.Store(true) }),
		)
		if err != nil {
			t.Fatal(err)
		}
		if !dokimetest.Failed(func(t *testing.T) {
			env.Run(t, func(*httpenv.Session) { t.FailNow() })
		}) {
			t.Fatal("expected the FailNow body to fail the nested test")
		}
		if !ran.Load() {
			t.Fatal("AfterEach must run even when the test body calls FailNow")
		}
	})
	t.Run("helper hooks", func(t *testing.T) {
		log := &hookLog{}
		env := newHookEnv(t, log)
		if !dokimetest.Failed(func(t *testing.T) {
			env.Run(t, func(*hookSession) { t.FailNow() })
		}) {
			t.Fatal("expected the FailNow body to fail the nested test")
		}
		if got := log.get(); !slices.Contains(got, "seeder.after") || !slices.Contains(got, "named.after") {
			t.Fatalf("every AfterEach must run after a failed body, got %v", got)
		}
	})
}

func TestAfterEach_FailingHookDoesNotStopLaterHooks(t *testing.T) {
	var ran atomic.Int32
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return nil },
		dokime.WithAfterEach(func(s *httpenv.Session) { s.T().FailNow() }, dokime.EverySession()),
		dokime.WithAfterEach(func(*httpenv.Session) { ran.Add(1) }, dokime.EverySession()),
	)
	if err != nil {
		t.Fatal(err)
	}
	dokimetest.Failed(func(t *testing.T) {
		env.Run(t, func(s *httpenv.Session) {
			s.Run("sub", func(*testing.T, *httpenv.Session) {})
		})
	})
	if got := ran.Load(); got != 2 {
		t.Fatalf("the second AfterEach ran %d times, want 2: for the test and the sub-test", got)
	}
}

func TestAfterEach_RunsAfterParallelSubSessions(t *testing.T) {
	log := &hookLog{}
	env := newHookEnv(t, log, dokime.WithAfterEach(func(*hookSession) { log.add("env.after") }))

	t.Run("inner", func(t *testing.T) {
		env.Run(t, func(s *hookSession) {
			s.Run("parallel", func(t *testing.T, _ *hookSession) {
				t.Parallel()
				log.add("parallel")
			})
			log.add("body")
		})
	})

	want := []string{
		"seeder.before", "promoted.before", "named.before",
		"body", "parallel",
		"env.after", "named.after", "seeder.after",
	}
	if got := log.get(); !slices.Equal(got, want) {
		t.Fatalf("events:\n got %v\nwant %v", got, want)
	}
}

func TestRun_EndsTheSessionBeforeRunReturns(t *testing.T) {
	log := &hookLog{}
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return nil },
		dokime.WithAfterEach(func(*httpenv.Session) { log.add("after") }),
	)
	if err != nil {
		t.Fatal(err)
	}

	// The test calls Run 2 times. Each session ends when its Run returns.
	var firstDone <-chan struct{}
	env.Run(t, func(s *httpenv.Session) {
		firstDone = s.Context().Done()
		log.add("body 1")
	})
	select {
	case <-firstDone:
	default:
		t.Error("the context of the first session must end when its Run returns")
	}
	env.Run(t, func(*httpenv.Session) { log.add("body 2") })

	want := []string{"body 1", "after", "body 2", "after"}
	if got := log.get(); !slices.Equal(got, want) {
		t.Fatalf("events:\n got %v\nwant %v", got, want)
	}
}

func TestRun_EndsASessionWithParallelSubSessionsAfterThem(t *testing.T) {
	log := &hookLog{}
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return nil },
		dokime.WithAfterEach(func(*httpenv.Session) { log.add("after") }),
	)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("inner", func(t *testing.T) {
		var done <-chan struct{}
		env.Run(t, func(s *httpenv.Session) {
			done = s.Context().Done()
			s.Run("parallel", func(t *testing.T, _ *httpenv.Session) {
				t.Parallel()
				log.add("parallel")
			})
		})
		select {
		case <-done:
			t.Error("the session must stay open while its parallel sub-test waits")
		default:
		}
	})

	want := []string{"parallel", "after"}
	if got := log.get(); !slices.Equal(got, want) {
		t.Fatalf("events:\n got %v\nwant %v", got, want)
	}
}

func TestRun_FailsWhileAnEarlierSessionOfTheTestIsOpen(t *testing.T) {
	log := &hookLog{}
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return nil },
		dokime.WithAfterEach(func(*httpenv.Session) { log.add("after 1") }),
	)
	if err != nil {
		t.Fatal(err)
	}

	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		env.Run(t, func(s *httpenv.Session) {
			s.Run("parallel", func(t *testing.T, _ *httpenv.Session) {
				t.Parallel()
				log.add("parallel")
			})
		})
		env.Run(t, func(*httpenv.Session) { log.add("body 2") })
	})
	if !failed {
		t.Fatal("the second Run must fail the test while the first session is open")
	}
	if !strings.Contains(out, "its earlier session is still open") {
		t.Errorf("the failure must explain the open session, got:\n%s", out)
	}
	// The second session never starts. The first session still ends after its
	// parallel sub-session.
	want := []string{"parallel", "after 1"}
	if got := log.get(); !slices.Equal(got, want) {
		t.Fatalf("events:\n got %v\nwant %v", got, want)
	}

	// The test of the open session ended, so a new test can call Run again.
	env.Run(t, func(*httpenv.Session) { log.add("body 3") })
	if got := log.get(); !slices.Contains(got, "body 3") {
		t.Error("a new test must not see the open session of an ended test")
	}
}

func TestEverySession_RunsHooksAroundEachSession(t *testing.T) {
	log := &hookLog{}
	root := t.Name() + "/inner"
	name := func(s *httpenv.Session) string {
		// The name relative to the session of env.Run, or "root".
		if rel, ok := strings.CutPrefix(s.T().Name(), root+"/"); ok {
			return rel
		}
		return "root"
	}
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return nil },
		dokime.WithBeforeEach(func(*httpenv.Session) { log.add("once.before") }),
		dokime.WithAfterEach(func(*httpenv.Session) { log.add("once.after") }),
		dokime.WithBeforeEach(func(s *httpenv.Session) { log.add("every.before " + name(s)) }, dokime.EverySession()),
		dokime.WithAfterEach(func(s *httpenv.Session) { log.add("every.after " + name(s)) }, dokime.EverySession()),
	)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("inner", func(t *testing.T) {
		env.Run(t, func(s *httpenv.Session) {
			s.Run("a", func(_ *testing.T, s *httpenv.Session) {
				log.add("body a")
				s.Run("b", func(_ *testing.T, _ *httpenv.Session) { log.add("body b") })
			})
			s.Concurrent(2, func(dokime.TestingT, *httpenv.Session, int) struct{} { return struct{}{} })
			s.Run("p", func(t *testing.T, _ *httpenv.Session) {
				t.Parallel()
				log.add("body p")
			})
		})
	})

	want := []string{
		"once.before", "every.before root",
		"every.before a", "body a",
		"every.before a/b", "body b", "every.after a/b",
		"every.after a",
		"every.before p", "body p", "every.after p",
		"once.after", "every.after root",
	}
	if got := log.get(); !slices.Equal(got, want) {
		t.Fatalf("events:\n got %v\nwant %v", got, want)
	}
}

func TestEverySession_AfterEachRunsWhenSubSessionFails(t *testing.T) {
	var ran atomic.Int32
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return nil },
		dokime.WithAfterEach(func(*httpenv.Session) { ran.Add(1) }, dokime.EverySession()),
	)
	if err != nil {
		t.Fatal(err)
	}
	if !dokimetest.Failed(func(t *testing.T) {
		env.Run(t, func(s *httpenv.Session) {
			s.Run("fails", func(t *testing.T, _ *httpenv.Session) { t.FailNow() })
		})
	}) {
		t.Fatal("expected the FailNow sub-test to fail the nested test")
	}
	if got := ran.Load(); got != 2 {
		t.Fatalf("AfterEach must run for the test and the failed sub-test, ran %d times", got)
	}
}

func TestAfterEach_CanUseUpstreamThatTheBodyOpened(t *testing.T) {
	stub := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	env, err := httpenv.New(func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
		client := httpenv.EgressClientFor(s)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			req, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, "https://up.example/ping", nil)
			resp, err := client.Do(req)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
			_ = resp.Body.Close()
			w.WriteHeader(resp.StatusCode)
		})
	}, httpenv.WithUpstream("up.example", stub), dokime.WithAfterEach(func(s *httpenv.Session) {
		s.App.GET("/").Expect().Status(http.StatusOK).
			Calls("GET /ping").Count(1)
	}, dokime.EverySession()))
	if err != nil {
		t.Fatal(err)
	}
	// The context, the app, and the upstream of the body still work in the
	// hooks of the sub-test and of the top-level test.

	env.Run(t, func(s *httpenv.Session) {
		s.Run("sub", func(_ *testing.T, s *httpenv.Session) {
			s.App.GET("/").Expect().Status(http.StatusOK)
		})
	})
}

func TestContext_EndsBeforeTheCleanupsOfTheBody(t *testing.T) {
	var hookSawLiveContext atomic.Bool
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return nil },
		dokime.WithAfterEach(func(s *httpenv.Session) { hookSawLiveContext.Store(s.Context().Err() == nil) }),
	)
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		// A cleanup of the body waits for a goroutine that ends with the
		// context of the session. The context must end before this cleanup.
		var wg sync.WaitGroup
		wg.Go(func() { <-s.Context().Done() })
		t.Cleanup(func() {
			wg.Wait()
			if !hookSawLiveContext.Load() {
				t.Error("the AfterEach hook must see a live context")
			}
		})
	})
}

// failingAfterSession runs an AfterEach that fails before an AfterEach that
// logs.
type failingAfterSession struct {
	dokime.SessionBase[*failingAfterSession]

	Log     *hookLog
	Logging afterLogger
	Failing afterFailer
}

type afterLogger struct {
	dokime.Self[*failingAfterSession]
}

func (a afterLogger) AfterEach() { a.Owner.Log.add("logging.after") }

type afterFailer struct {
	dokime.Self[*failingAfterSession]
}

func (a afterFailer) AfterEach() { a.Owner.T().FailNow() }

func TestHelperHooks_FailingAfterEachDoesNotStopOthers(t *testing.T) {
	log := &hookLog{}
	env, err := dokime.NewCustomEnvironment(func(*testing.T, *dokime.FactoryContext) *failingAfterSession {
		return &failingAfterSession{Log: log}
	})
	if err != nil {
		t.Fatal(err)
	}
	if !dokimetest.Failed(func(t *testing.T) {
		env.Run(t, func(*failingAfterSession) {})
	}) {
		t.Fatal("expected the failing AfterEach to fail the nested test")
	}
	if got := log.get(); !slices.Equal(got, []string{"logging.after"}) {
		t.Fatalf("the AfterEach declared before the failing one must still run, got %v", got)
	}
}

// ctxSession is a custom session. Its handler resolves the session that sent
// the request.
type ctxSession struct {
	dokime.SessionBase[*ctxSession]

	App httpenv.App
}

func TestSessionFromContextAs_ResolvesSendingHTTPEnvSession(t *testing.T) {
	var seen atomic.Pointer[httpenv.Session]
	env, err := httpenv.New(func(*testing.T, *dokime.FactoryContext) http.Handler {
		return http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			if s, ok := dokime.SessionFromContextAs[*httpenv.Session](r.Context()); ok {
				seen.Store(s)
			}
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *httpenv.Session) {
		s.App.GET("/").Expect().Status(http.StatusOK)
		if seen.Load() != s {
			t.Fatal("handler must resolve the test's own *Session")
		}
	})
}

func TestSessionFromContextAs_ResolvesSendingCustomSession(t *testing.T) {
	var seen atomic.Pointer[ctxSession]
	env, err := dokime.NewCustomEnvironment(func(_ *testing.T, s *dokime.FactoryContext) *ctxSession {
		mux := http.NewServeMux()
		mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
			if _, ok := dokime.SessionFromContextAs[*httpenv.Session](r.Context()); ok {
				http.Error(w, "resolved as the wrong session type", http.StatusInternalServerError)
				return
			}
			sess, ok := dokime.SessionFromContextAs[*ctxSession](r.Context())
			if !ok {
				http.Error(w, "no session", http.StatusInternalServerError)
				return
			}
			seen.Store(sess)
		})
		return &ctxSession{App: httpenv.NewApp(s, mux)}
	})
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *ctxSession) {
		s.App.GET("/").Expect().Status(http.StatusOK)
		if seen.Load() != s {
			t.Fatal("handler must resolve the root session")
		}
		s.Run("child", func(t *testing.T, child *ctxSession) {
			child.App.GET("/").Expect().Status(http.StatusOK)
			if seen.Load() != child {
				t.Fatal("handler must resolve the sub-test's session")
			}
		})
	})
}

// plainSession is a minimal custom session.
type plainSession struct {
	dokime.SessionBase[*plainSession]
}

func newPlainEnv(t *testing.T, opts ...dokime.EnvironmentOption) *dokime.EnvironmentOf[*plainSession] {
	t.Helper()
	env, err := dokime.NewCustomEnvironment(
		func(*testing.T, *dokime.FactoryContext) *plainSession { return &plainSession{} },
		opts...,
	)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

// TestParallelSubSessionWorkGoesToTheParentDuringANestedSubSession checks that
// work without a session in its context, during parallel sub-sessions, goes
// to their parent session. A sequential sub-session inside 1 of the parallel
// sub-sessions does not take the work of its parallel siblings.
func TestParallelSubSessionWorkGoesToTheParentDuringANestedSubSession(t *testing.T) {
	env := newPlainEnv(t)
	var gotName, rootName string
	gRunning := make(chan struct{})
	p2Checked := make(chan struct{})
	t.Run("test", func(t *testing.T) {
		env.Run(t, func(s *plainSession) {
			rootName = s.T().Name()
			s.Run("p1", func(t *testing.T, s *plainSession) {
				t.Parallel()
				s.Run("g", func(*testing.T, *plainSession) {
					close(gRunning)
					select {
					case <-p2Checked:
					case <-time.After(5 * time.Second):
						t.Error("p2 did not run while g ran")
					}
				})
			})
			s.Run("p2", func(t *testing.T, s *plainSession) {
				t.Parallel()
				select {
				case <-gRunning:
				case <-time.After(5 * time.Second):
					t.Error("g did not start")
				}
				gotName = dokime.CoreOf(ext.RequestSession(t.Context(), s)).T().Name()
				close(p2Checked)
			})
		})
	})
	if gotName != rootName {
		t.Errorf("work of p2 without a session goes to %q, want the parent session %q", gotName, rootName)
	}
}

// TestSubSessionHooksSeeTheSubSessionAsActive checks the AfterEach hooks of a
// sub-session. They run while the sub-session is the session at the lowest
// level that runs now, as its BeforeEach hooks do. Work without a session in
// its context, for example a log record or an outbound call, then belongs to
// the sub-session.
func TestSubSessionHooksSeeTheSubSessionAsActive(t *testing.T) {
	ctx := t.Context()
	var beforeOK, afterOK, hookRan bool
	env := newPlainEnv(t,
		dokime.WithBeforeEach(func(s *plainSession) {
			if s.T().Name() == t.Name()+"/child" {
				beforeOK = ext.RequestSession(ctx, s) == dokime.CoreOf(s)
			}
		}, dokime.EverySession()),
		dokime.WithAfterEach(func(s *plainSession) {
			if s.T().Name() == t.Name()+"/child" {
				hookRan = true
				got := dokime.CoreOf(ext.RequestSession(ctx, s))
				afterOK = got == dokime.CoreOf(s)
				if !afterOK {
					t.Logf("AfterEach of %s: the active session is the session of %s", s.T().Name(), got.T().Name())
				}
			}
		}, dokime.EverySession()),
	)

	env.Run(t, func(s *plainSession) {
		s.Run("child", func(*testing.T, *plainSession) {})
	})

	if !hookRan {
		t.Fatal("the AfterEach hook did not run for the sub-session")
	}
	if !beforeOK {
		t.Error("BeforeEach of the sub-session: the active session is not the sub-session")
	}
	if !afterOK {
		t.Error("AfterEach of the sub-session: the active session is not the sub-session")
	}
}

func TestSessionFromContextAs_FactoryGoroutineDoesNotRace(t *testing.T) {
	env, err := httpenv.New(func(t *testing.T, c *dokime.FactoryContext) http.Handler {
		ctx := c.Context()
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = dokime.SessionFromContextAs[*httpenv.Session](ctx)
		}()
		t.Cleanup(func() { <-done })
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(*httpenv.Session) {})
}

func TestSessionFromContextAs_ReturnsSessionOfEachKind(t *testing.T) {
	httpenv.Run(t, nil, func(s *httpenv.Session) {
		type check struct {
			name string
			ctx  context.Context //nolint:containedctx // Each case checks 1 context.
			want *httpenv.Session
		}
		workers := s.Concurrent(3, func(_ dokime.TestingT, w *httpenv.Session, _ int) check {
			// A worker resolves to its parent session.
			return check{"worker", w.Context(), s}
		})
		checks := workers
		checks = append(checks, check{"root after workers", s.Context(), s})
		s.Run("sub", func(_ *testing.T, c *httpenv.Session) {
			checks = append(checks, check{"sub-session", c.Context(), c})
		})
		checks = append(checks, check{"root after sub-session", s.Context(), s})
		for _, c := range checks {
			if got, _ := dokime.SessionFromContextAs[*httpenv.Session](c.ctx); got != c.want {
				t.Errorf("%s: SessionFromContextAs returned another session", c.name)
			}
		}
	})
}

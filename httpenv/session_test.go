package httpenv_test

import (
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
)

func TestApp_HandlerReturnsAppHandler(t *testing.T) {
	mux := http.NewServeMux()
	httpenv.Run(t, mux, func(s *httpenv.Session) {
		if s.App.Handler() != mux {
			t.Errorf("expected %v, got %v", mux, s.App.Handler())
		}
	})
}

func TestApp_SubTestSendsToSameHandler(t *testing.T) {
	var calls atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("GET /test", func(http.ResponseWriter, *http.Request) {
		calls.Add(1)
	})

	httpenv.Run(t, mux, func(s *httpenv.Session) {
		s.App.GET("/test").Expect().Status(http.StatusOK)
		s.Run("sub", func(_ *testing.T, child *httpenv.Session) {
			child.App.GET("/test").Expect().Status(http.StatusOK)
		})
	})
	if got := calls.Load(); got != 2 {
		t.Errorf("the handler got %d requests, want 2", got)
	}
}

func TestWithBeforeRequest_ReceivesSubTestSession(t *testing.T) {
	var hookSaw atomic.Pointer[httpenv.Session]
	mux := http.NewServeMux()
	mux.HandleFunc("GET /test", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Hook") != "applied" {
			w.WriteHeader(http.StatusBadRequest)
		}
	})

	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return mux },
		httpenv.WithBeforeRequest(func(s *httpenv.Session, r *http.Request) {
			hookSaw.Store(s)
			r.Header.Set("X-Hook", "applied")
		}),
	)
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		s.Run("sub", func(t *testing.T, child *httpenv.Session) {
			if child.Context() == s.Context() {
				t.Fatal("parent and child contexts are the same")
			}
			child.App.GET("/test").Expect().Status(http.StatusOK)
			// A hook of type *Session gets a new Session value for each
			// request, so compare the session core and the context.
			if got := hookSaw.Load(); dokime.CoreOf(got) != dokime.CoreOf(child) || got.Context() != child.Context() {
				t.Error("the hook of a sub-test request must receive the child session")
			}
		})
	})
}

// tokenSession holds state that a request hook for this session type reads.
type tokenSession struct {
	dokime.SessionBase[*tokenSession]

	App   httpenv.App
	Token struct{ Value string }
}

func TestWithBeforeRequest_ReceivesCustomSession(t *testing.T) {
	var afterSaw atomic.Pointer[tokenSession]
	env, err := dokime.NewCustomEnvironment(
		func(_ *testing.T, s *dokime.FactoryContext) *tokenSession {
			echo := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(r.Header.Get("Authorization")))
			})
			return &tokenSession{App: httpenv.NewApp(s, echo)}
		},
		httpenv.WithBeforeRequest(func(s *tokenSession, r *http.Request) {
			r.Header.Set("Authorization", "Bearer "+s.Token.Value)
		}),
		httpenv.WithAfterRequest(func(s *tokenSession, _ *http.Request, _ *httpenv.Response) {
			afterSaw.Store(s)
		}),
	)
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *tokenSession) {
		s.Token.Value = "root"
		if got := s.App.GET("/").Expect().String(); got != "Bearer root" {
			t.Errorf("root: got %q", got)
		}
		if afterSaw.Load() != s {
			t.Error("WithAfterRequest must receive the root session")
		}

		s.Run("child", func(t *testing.T, s *tokenSession) {
			s.Token.Value = "child"
			if got := s.App.GET("/").Expect().String(); got != "Bearer child" {
				t.Errorf("child: got %q", got)
			}
		})

		got := s.Concurrent(3, func(_ dokime.TestingT, w *tokenSession, i int) string {
			w.Token.Value = strconv.Itoa(i)
			return w.App.GET("/").Expect().String()
		})
		if want := []string{"Bearer 0", "Bearer 1", "Bearer 2"}; !slices.Equal(got, want) {
			t.Errorf("workers: got %v, want %v", got, want)
		}
	})
}

type plainSession struct {
	dokime.SessionBase[*plainSession]
}

func TestWithBeforeRequest_RejectsWrongSessionType(t *testing.T) {
	hook := httpenv.WithBeforeRequest(func(*tokenSession, *http.Request) {})
	handler := func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NotFoundHandler() }
	// The error for a request hook with a session type that the environment
	// does not create must say what to do.
	wantRejected := func(t *testing.T, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "request hook takes a") {
			t.Fatalf("expected the hook to be rejected, got %v", err)
		}
	}

	t.Run("by httpenv.New", func(t *testing.T) {
		_, err := httpenv.New(handler, hook)
		wantRejected(t, err)
	})
	t.Run("by NewCustomEnvironment", func(t *testing.T) {
		_, err := dokime.NewCustomEnvironment(
			func(*testing.T, *dokime.FactoryContext) *plainSession { return &plainSession{} },
			hook,
		)
		wantRejected(t, err)
	})
	t.Run("by NewApp", func(t *testing.T) {
		env, err := dokime.NewCustomEnvironment(func(_ *testing.T, s *dokime.FactoryContext) *plainSession {
			httpenv.NewApp(s, http.NotFoundHandler(), hook)
			return &plainSession{}
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			panicked, _ := recover().(error)
			wantRejected(t, panicked)
		}()
		env.Run(t, func(*plainSession) {})
	})
}

func TestWithBeforeRequest_RunsOncePerWorkerRequest(t *testing.T) {
	var beforeCount, afterCount atomic.Int64

	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NotFoundHandler() },
		httpenv.WithBeforeRequest(func(*httpenv.Session, *http.Request) {
			beforeCount.Add(1)
		}),
		httpenv.WithAfterRequest(func(*httpenv.Session, *http.Request, *httpenv.Response) {
			afterCount.Add(1)
		}),
	)
	if err != nil {
		t.Fatal(err)
	}

	const n = 20
	env.Run(t, func(s *httpenv.Session) {
		s.Concurrent(n, func(_ dokime.TestingT, s *httpenv.Session, _ int) bool {
			s.App.GET("/ping").Expect().Status(http.StatusNotFound)
			return true
		})
	})

	if got := beforeCount.Load(); got != n {
		t.Errorf("WithBeforeRequest ran %d times, want %d", got, n)
	}
	if got := afterCount.Load(); got != n {
		t.Errorf("WithAfterRequest ran %d times, want %d", got, n)
	}
}

func TestNew_AppliesWithRebindToEachSubTest(t *testing.T) {
	// httpenv.New creates its sessions with NewCustomEnvironment, so the
	// option works as for a session type of your own.
	var rebound []*testing.T
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
		dokime.WithRebind(func(t *testing.T, _ *dokime.FactoryContext, _, s *httpenv.Session) *httpenv.Session {
			rebound = append(rebound, t)
			return s
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	var subs []*testing.T
	env.Run(t, func(s *httpenv.Session) {
		for _, name := range []string{"a", "b"} {
			s.Run(name, func(t *testing.T, _ *httpenv.Session) { subs = append(subs, t) })
		}
	})
	if !slices.Equal(rebound, subs) {
		t.Fatalf("the rebind function ran for %d tests, want once for each of %d sub-tests", len(rebound), len(subs))
	}
}

func TestNewApp_ServesInsideBubble(t *testing.T) {
	inner := http.NewServeMux()
	inner.HandleFunc("GET /inner", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	})
	httpenv.RunInBubble(t, http.NotFoundHandler(), func(s *httpenv.Session) {
		app := httpenv.NewApp(s, inner)
		app.GET("/inner").Expect().Status(http.StatusAccepted)
	})
}

func TestWithoutSessionHeader_AttributesParallelRecordsByConnection(t *testing.T) {
	// Without the session header, the context of the handler gets the
	// session of each request from the connection. The records of parallel
	// sub-tests must still go to the sub-test that sent the request.
	var mu sync.Mutex
	var bufs []*strings.Builder
	// The router also creates a handler with io.Discard for Enabled, which
	// receives no records.
	factory := func(w io.Writer) slog.Handler {
		if w == io.Discard {
			return slog.NewTextHandler(w, nil)
		}
		buf := &strings.Builder{}
		mu.Lock()
		bufs = append(bufs, buf)
		mu.Unlock()
		return slog.NewTextHandler(buf, nil)
	}

	env, err := httpenv.New(func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
		logger := slog.New(dokime.NewSlogHandler(s, dokime.WithSlogHandler(factory)))
		mux := http.NewServeMux()
		mux.HandleFunc("GET /{name}", func(w http.ResponseWriter, r *http.Request) {
			logger.InfoContext(r.Context(), "handled", "name", r.PathValue("name"))
			w.WriteHeader(http.StatusOK)
		})
		return mux
	}, httpenv.WithoutSessionHeader())
	if err != nil {
		t.Fatal(err)
	}

	t.Run("group", func(t *testing.T) {
		env.Run(t, func(s *httpenv.Session) {
			for _, name := range []string{"alpha", "beta"} {
				s.Run(name, func(t *testing.T, s *httpenv.Session) {
					t.Parallel()
					s.App.GET("/" + name).Expect().Status(http.StatusOK)
				})
			}
		})
	})

	if len(bufs) != 2 {
		t.Fatalf("expected exactly 2 destinations (one per sub-test), got %d", len(bufs))
	}
	var names []string
	for _, buf := range bufs {
		got := buf.String()
		alpha, beta := strings.Contains(got, "name=alpha"), strings.Contains(got, "name=beta")
		switch {
		case alpha && !beta:
			names = append(names, "alpha")
		case beta && !alpha:
			names = append(names, "beta")
		default:
			t.Errorf("each destination must hold the record of exactly 1 sub-test, got %q", got)
		}
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"alpha", "beta"}) {
		t.Errorf("the destinations hold the records of %v, want alpha and beta", names)
	}
}

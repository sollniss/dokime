package dokime_test

import (
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
)

// cacheApp keeps the names of PUT /name in memory, as an application with a
// cache does. GET /name answers 200 for a known name.
func cacheApp() http.Handler {
	var mu sync.Mutex
	names := map[string]bool{}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		name := strings.TrimPrefix(r.URL.Path, "/")
		switch r.Method {
		case http.MethodPut:
			names[name] = true
		case http.MethodGet:
			if !names[name] {
				w.WriteHeader(http.StatusNotFound)
			}
		}
	})
}

func TestWithFactoryPerSubSession_SiblingDoesNotSeeCache(t *testing.T) {
	var builds atomic.Int32
	env, err := httpenv.New(func(*testing.T, *dokime.FactoryContext) http.Handler {
		builds.Add(1)
		return cacheApp()
	}, dokime.WithFactoryPerSubSession())
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *httpenv.Session) {
		s.Run("writes", func(_ *testing.T, s *httpenv.Session) {
			s.App.PUT("/alice").Expect().Status(http.StatusOK)
			s.App.GET("/alice").Expect().Status(http.StatusOK)
		})
		s.Run("sibling", func(_ *testing.T, s *httpenv.Session) {
			s.App.GET("/alice").Expect().Status(http.StatusNotFound)
		})
		// The session of the test keeps its own application.
		s.App.GET("/alice").Expect().Status(http.StatusNotFound)
	})
	if got := builds.Load(); got != 3 {
		t.Errorf("the factory ran %d times, want 3: the test and 2 sub-sessions", got)
	}
}

func TestWithFactoryPerSubSession_CleanupOfFactoryRunsAtEndOfSubSession(t *testing.T) {
	var events []string
	env, err := httpenv.New(func(t *testing.T, _ *dokime.FactoryContext) http.Handler {
		name := t.Name()[strings.LastIndex(t.Name(), "/")+1:]
		t.Cleanup(func() { events = append(events, "stop "+name) })
		return cacheApp()
	}, dokime.WithFactoryPerSubSession())
	if err != nil {
		t.Fatal(err)
	}
	t.Run("test", func(t *testing.T) {
		env.Run(t, func(s *httpenv.Session) {
			s.Run("sub", func(*testing.T, *httpenv.Session) {})
			events = append(events, "after sub")
		})
	})
	if want := "stop sub,after sub,stop test"; strings.Join(events, ",") != want {
		t.Errorf("events = %v, want %s", events, want)
	}
}

func TestWithFactoryPerSubSession_WithoutOptionSiblingSeesCache(t *testing.T) {
	env, err := httpenv.New(func(*testing.T, *dokime.FactoryContext) http.Handler { return cacheApp() })
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *httpenv.Session) {
		s.Run("writes", func(_ *testing.T, s *httpenv.Session) {
			s.App.PUT("/alice").Expect().Status(http.StatusOK)
		})
		s.Run("sibling", func(_ *testing.T, s *httpenv.Session) {
			s.App.GET("/alice").Expect().Status(http.StatusOK)
		})
	})
}

func TestWithFactoryPerSubSessionWorkersShareTheApplication(t *testing.T) {
	var builds atomic.Int32
	env, err := httpenv.New(func(*testing.T, *dokime.FactoryContext) http.Handler {
		builds.Add(1)
		return cacheApp()
	}, dokime.WithFactoryPerSubSession())
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *httpenv.Session) {
		s.App.PUT("/alice").Expect().Status(http.StatusOK)
		codes := s.Concurrent(2, func(_ dokime.TestingT, s *httpenv.Session, _ int) int {
			return s.App.GET("/alice").Expect().Raw().StatusCode
		})
		for i, code := range codes {
			if code != http.StatusOK {
				t.Errorf("worker %d: GET /alice = %d, want 200 from the application of the session", i, code)
			}
		}
	})
	if got := builds.Load(); got != 1 {
		t.Errorf("the factory ran %d times, want 1: workers share the application of the test", got)
	}
}

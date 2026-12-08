package httpexpect_test

import (
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	dokimehttpexpect "github.com/sollniss/dokime/x/httpexpect"
)

func newHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /users/{id}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"id":"` + r.PathValue("id") + `","name":"alice"}`))
	})
	mux.HandleFunc("POST /users", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{"id":"42","name":"bob"}`))
	})
	return mux
}

func newEnv(t *testing.T) *dokimehttpexpect.Environment {
	t.Helper()
	env, err := dokimehttpexpect.New(func(_ *testing.T, _ *dokime.FactoryContext) http.Handler {
		return newHandler()
	})
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestApp_HTTPExpectSendsToApp(t *testing.T) {
	newEnv(t).Run(t, func(s *dokimehttpexpect.Session) {
		s.App.HTTPExpect().GET("/users/1").Expect().
			Status(http.StatusOK).
			JSON().Object().HasValue("name", "alice")
		s.App.HTTPExpect().POST("/users").Expect().
			Status(http.StatusCreated).
			JSON().Object().HasValue("id", "42")

		// App embeds httpenv.App, so Send works next to HTTPExpect.
		s.App.GET("/users/1").Expect().Status(http.StatusOK)
	})
}

func TestApp_HTTPExpectReportsToSubTest(t *testing.T) {
	env := newEnv(t)
	var childFailed bool
	dokimetest.Failed(func(t *testing.T) {
		env.Run(t, func(s *dokimehttpexpect.Session) {
			// App.Bind must create a new Expect for the sub-test. With the
			// Expect of the parent, the parent test gets the failure.
			s.Run("child", func(t *testing.T, s *dokimehttpexpect.Session) {
				s.App.HTTPExpect().GET("/users/99").Expect().
					JSON().Object().HasValue("id", "98")
				childFailed = t.Failed()
			})
		})
	})
	if !childFailed {
		t.Error("the failure of the sub-test did not fail the sub-test")
	}
}

func TestApp_HTTPExpectUsesAppClientInBubble(t *testing.T) {
	// The bubble uses an in-process transport. Only the client of the app
	// reaches the server. If Expect uses another client, this test fails.
	newEnv(t).RunInBubble(t, func(s *dokimehttpexpect.Session) {
		s.App.HTTPExpect().GET("/users/7").Expect().
			Status(http.StatusOK).
			JSON().Object().HasValue("id", "7")
	})
}

func TestApp_HTTPExpectReleasesUnreadBody(t *testing.T) {
	env := newEnv(t)
	start := time.Now()
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		env.Run(t, func(s *dokimehttpexpect.Session) {
			// The test does not read the response bodies. The test must still
			// end without an open connection.
			s.App.HTTPExpect().POST("/users").Expect()
			s.App.HTTPExpect().POST("/users").Expect()
		})
	})
	if failed {
		t.Errorf("unread bodies failed the test after %s:\n%s", time.Since(start), out)
	}
}

// newSessionRecordingEnv returns an environment whose handler records the ID of the
// session in the context of each request.
func newSessionRecordingEnv(t *testing.T) (*dokimehttpexpect.Environment, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	env, err := dokimehttpexpect.New(func(_ *testing.T, _ *dokime.FactoryContext) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id := "<none>"
			if core, ok := dokime.SessionFromContext(r.Context()); ok {
				id = dokime.CoreOf(core).ID()
			}
			mu.Lock()
			seen = append(seen, id)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	return env, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), seen...)
	}
}

// TestApp_SendInSubSessionCarriesSessionOfSubSession sends a request of the
// embedded dokime App in a sub-session. The request reaches the handler
// with the session of the sub-session, as in an httpenv session.
func TestApp_SendInSubSessionCarriesSessionOfSubSession(t *testing.T) {
	env, seen := newSessionRecordingEnv(t)
	env.Run(t, func(s *dokimehttpexpect.Session) {
		s.Run("child", func(t *testing.T, s *dokimehttpexpect.Session) {
			want := dokime.CoreOf(s).ID()
			s.App.GET("/").Expect().Status(http.StatusOK)
			if got := seen(); len(got) != 1 || got[0] != want {
				t.Errorf("dokime App request: sessions %q, want [%q]", got, want)
			}
		})
	})
}

// TestApp_SendFailureInSubSessionFailsSubSession checks that a failed
// assertion of the dokime App in a sub-session fails the sub-session,
// not its parent.
func TestApp_SendFailureInSubSessionFailsSubSession(t *testing.T) {
	env, _ := newSessionRecordingEnv(t)
	var childFailed bool
	dokimetest.Failed(func(t *testing.T) {
		env.Run(t, func(s *dokimehttpexpect.Session) {
			s.Run("child", func(t *testing.T, s *dokimehttpexpect.Session) {
				s.App.GET("/").Expect().Status(http.StatusTeapot)
				childFailed = t.Failed()
			})
		})
	})
	if !childFailed {
		t.Error("the failed Status assertion in the sub-session did not fail the sub-session")
	}
}

// TestApp_HTTPExpectRequestCarriesSessionOfSubSession checks a request of
// HTTPExpect in a sub-session. The request reaches the handler with the
// session of the sub-session, also after the parent used the connection.
func TestApp_HTTPExpectRequestCarriesSessionOfSubSession(t *testing.T) {
	env, seen := newSessionRecordingEnv(t)
	env.Run(t, func(s *dokimehttpexpect.Session) {
		s.App.GET("/").Expect().Status(http.StatusOK)
		s.Run("child", func(t *testing.T, s *dokimehttpexpect.Session) {
			want := dokime.CoreOf(s).ID()
			before := len(seen())
			s.App.HTTPExpect().GET("/").Expect().Status(http.StatusOK)
			if got := seen()[before:]; len(got) != 1 || got[0] != want {
				t.Errorf("HTTPExpect request: sessions %q, want [%q]", got, want)
			}
		})
	})
}

// TestApp_HTTPExpectRequestCarriesSessionOfTest checks that a request of
// HTTPExpect reaches the handler with the session of the test,
// also as the first request of the test.
func TestApp_HTTPExpectRequestCarriesSessionOfTest(t *testing.T) {
	env, seen := newSessionRecordingEnv(t)
	env.Run(t, func(s *dokimehttpexpect.Session) {
		want := dokime.CoreOf(s).ID()
		s.App.HTTPExpect().GET("/").Expect().Status(http.StatusOK)
		if got := seen(); len(got) != 1 || got[0] != want {
			t.Errorf("HTTPExpect request: sessions %q, want [%q]", got, want)
		}
	})
}

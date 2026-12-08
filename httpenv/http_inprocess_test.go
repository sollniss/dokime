package httpenv_test

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
)

// sessionIDHandler answers each request with the ID of the session that the
// request context holds. An empty body means that the context holds no session.
func sessionIDHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s, ok := dokime.SessionFromContext(r.Context()); ok {
			_, _ = io.WriteString(w, dokime.CoreOf(s).ID())
		}
	})
}

type twoApps struct {
	dokime.SessionBase[*twoApps]

	A, B httpenv.App
}

func TestWithInProcessTransport_ServesWithoutSocket(t *testing.T) {
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return sessionIDHandler() },
		httpenv.WithInProcessTransport(),
	)
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *httpenv.Session) {
		if got := s.App.BaseURL(); got != "http://example.com" {
			t.Errorf("BaseURL = %q, want the in-process address", got)
		}
		if got := s.App.GET("/").Expect().Status(http.StatusOK).String(); got != s.ID() {
			t.Errorf("handler saw session %q, want %q", got, s.ID())
		}

		s.Run("child", func(t *testing.T, s *httpenv.Session) {
			if got := s.App.GET("/").Expect().String(); got != s.ID() {
				t.Errorf("handler saw session %q, want the child session %q", got, s.ID())
			}
		})
	})
}

func TestWithInProcessTransport_AppliesToOneApp(t *testing.T) {
	// App A has the default network, app B is in-process.
	env, err := dokime.NewCustomEnvironment(func(_ *testing.T, s *dokime.FactoryContext) *twoApps {
		return &twoApps{
			A: httpenv.NewApp(s, sessionIDHandler()),
			B: httpenv.NewApp(s, sessionIDHandler(), httpenv.WithInProcessTransport()),
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *twoApps) {
		if !strings.HasPrefix(s.A.BaseURL(), "http://127.0.0.1:") {
			t.Errorf("default BaseURL = %q, want a loopback TCP address", s.A.BaseURL())
		}
		if s.B.BaseURL() != "http://example.com" {
			t.Errorf("in-process app BaseURL = %q, want the in-process address", s.B.BaseURL())
		}
		s.A.GET("/").Expect().Status(http.StatusOK)
		s.B.GET("/").Expect().Status(http.StatusOK)
	})
}

func TestWithInProcessTransport_ConnectionsHaveOwnClientAddress(t *testing.T) {
	remoteAddr := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, r.RemoteAddr)
	})
	env, err := dokime.NewCustomEnvironment(
		func(_ *testing.T, s *dokime.FactoryContext) *twoApps {
			return &twoApps{A: httpenv.NewApp(s, remoteAddr), B: httpenv.NewApp(s, remoteAddr)}
		},
		httpenv.WithInProcessTransport(),
	)
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *twoApps) {
		// The server closes the first connection after the response, so the
		// second request to app A opens a new connection.
		a1 := s.A.GET("/").Header("Connection", "close").Expect().String()
		a2 := s.A.GET("/").Expect().String()
		b := s.B.GET("/").Expect().String()
		if a1 == a2 || a1 == b || a2 == b {
			t.Errorf("connections share a client address: %q, %q, %q", a1, a2, b)
		}
	})
}

func TestWithInProcessTransport_ServerClosesAtTestEnd(t *testing.T) {
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return sessionIDHandler() },
		httpenv.WithInProcessTransport(),
	)
	if err != nil {
		t.Fatal(err)
	}
	var client *http.Client
	t.Run("inner", func(t *testing.T) {
		env.Run(t, func(s *httpenv.Session) {
			s.App.GET("/").Expect().Status(http.StatusOK)
			client = s.App.Client()
		})
	})
	resp, err := client.Get("http://example.com/")
	if err == nil {
		resp.Body.Close()
		t.Fatal("the server still answers after the end of the test")
	}
}

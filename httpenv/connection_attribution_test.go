package httpenv_test

import (
	"io"
	"net/http"
	"net/http/httptrace"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
)

func TestConnectionAttribution_NewConnectionHasNoSession(t *testing.T) {
	// The BaseContext of the server must never hold a session, because that
	// session replaces the correct attribution of requests that dokime did not
	// record.
	var val any
	sawReq := false
	h := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		sawReq = true
		if s, ok := dokime.SessionFromContext(r.Context()); ok {
			val = s
		}
	})
	httpenv.Run(t, h, func(s *httpenv.Session) {
		req, err := http.NewRequestWithContext(
			t.Context(),
			http.MethodGet,
			s.App.BaseURL()+"/",
			http.NoBody,
		)
		if err != nil {
			t.Fatal(err)
		}
		resp, doErr := s.App.Client().Do(req)
		if doErr != nil {
			t.Fatal(doErr)
		}
		resp.Body.Close()
	})
	if !sawReq {
		t.Fatal("request did not reach the handler")
	}
	if val != nil {
		t.Errorf("base context carries a session value: %v", val)
	}
}

func TestConnectionAttribution_HeldRequestKeepsSessionPerApp(t *testing.T) {
	// A transport wrapper holds the request of "a" while "b" sends. On the
	// in-process network of httptest, the first connections of 2 apps have
	// the same address, so each app has its own connection map.
	connected, release := make(chan struct{}), make(chan struct{})
	env, err := dokime.NewCustomEnvironment(
		func(_ *testing.T, s *dokime.FactoryContext) *twoApps {
			return &twoApps{
				A: httpenv.NewApp(s, sessionIDHandler(), holdAfterConn(connected, release)),
				B: httpenv.NewApp(s, sessionIDHandler()),
			}
		},
		httpenv.WithInProcessTransport(),
		httpenv.WithoutSessionHeader(),
	)
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *twoApps) {
		s.Run("a", func(t *testing.T, s *twoApps) {
			t.Parallel()
			if got := s.A.GET("/").Expect().String(); got != s.ID() {
				t.Errorf("handler saw session %q, want %q", got, s.ID())
			}
		})
		s.Run("b", func(t *testing.T, s *twoApps) {
			t.Parallel()
			<-connected
			defer close(release)
			if got := s.B.GET("/").Expect().String(); got != s.ID() {
				t.Errorf("handler saw session %q, want %q", got, s.ID())
			}
		})
	})
}

// holdAfterConn holds the first request of the app after it got its
// connection, until the test closes release. dokime records the connection
// before this hook runs, because [httptrace.WithClientTrace] calls the hooks
// of the newest trace first.
func holdAfterConn(connected, release chan struct{}) httpenv.Option {
	var once sync.Once
	return httpenv.WithTransportWrapper(func(base http.RoundTripper) http.RoundTripper {
		return httpenv.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
			trace := &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) {
				once.Do(func() {
					close(connected)
					<-release
				})
			}}
			return base.RoundTrip(r.WithContext(httptrace.WithClientTrace(r.Context(), trace)))
		})
	})
}

func TestConnectionAttribution_ConcurrentWorkersGetOwnSession(t *testing.T) {
	// A worker has the ID of its parent session.
	env, err := dokime.NewCustomEnvironment(
		func(_ *testing.T, s *dokime.FactoryContext) *twoApps {
			return &twoApps{
				A: httpenv.NewApp(s, sessionIDHandler()),
				B: httpenv.NewApp(s, sessionIDHandler()),
			}
		},
		httpenv.WithInProcessTransport(),
		httpenv.WithoutSessionHeader(),
	)
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *twoApps) {
		var wrong atomic.Int64
		s.Concurrent(8, func(_ dokime.TestingT, w *twoApps, _ int) struct{} {
			for range 50 {
				for _, app := range []httpenv.App{w.A, w.B} {
					if got := app.GET("/").Expect().String(); got != w.ID() {
						wrong.Add(1)
					}
				}
			}
			return struct{}{}
		})
		if n := wrong.Load(); n > 0 {
			t.Errorf("%d requests were attributed to the wrong session", n)
		}
	})
}

func TestConnectionAttribution_ClientRequestGetsNoSessionOfEndedSubTest(t *testing.T) {
	// The sub-test sent the last request on the connection, but the sub-test
	// ended. With that session, a log or a call of the handler goes to a test
	// that already completed.
	for name, opts := range map[string][]dokime.EnvironmentOption{
		"header":               nil,
		"no header":            {httpenv.WithoutSessionHeader()},
		"in-process":           {httpenv.WithInProcessTransport()},
		"in-process no header": {httpenv.WithInProcessTransport(), httpenv.WithoutSessionHeader()},
	} {
		t.Run(name, func(t *testing.T) {
			httpenv.Run(t, sessionIDHandler(), func(s *httpenv.Session) {
				var childID string
				s.Run("child", func(_ *testing.T, c *httpenv.Session) {
					childID = c.ID()
					c.App.GET("/").Expect().Status(http.StatusOK)
				})
				resp, err := s.App.Client().Get(s.App.BaseURL() + "/")
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				if body, _ := io.ReadAll(resp.Body); string(body) == childID {
					t.Errorf("handler saw the session %q of the ended sub-test", body)
				}
			}, opts...)
		})
	}
}

func TestConnectionAttribution_ClientRequestGetsConnectionSession(t *testing.T) {
	// The request through the client has no session in its context. It reuses
	// the connection of the request before it, so the handler gets the session
	// that sent that request.
	runModes(t, sessionIDHandler(), nil, func(t *testing.T, s *httpenv.Session) {
		s.App.GET("/").Expect().Status(http.StatusOK)
		resp, err := s.App.Client().Get(s.App.BaseURL() + "/")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		if string(body) != s.ID() {
			t.Errorf("handler saw session %q, want %q", body, s.ID())
		}
	})
}

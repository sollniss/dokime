package httpenv_test

import (
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
)

// serveAt starts a server of its own on a free address after the delay, as
// an application does. It returns the address.
func serveAt(t *testing.T, delay time.Duration, h http.Handler) string {
	t.Helper()
	addr := httpenv.FreeAddr()
	srv := &http.Server{Handler: h, ReadHeaderTimeout: time.Second}
	served := make(chan struct{})
	go func() {
		defer close(served)
		time.Sleep(delay)
		l, err := net.Listen("tcp", addr)
		if err != nil {
			t.Errorf("listen: %v", err)
			return
		}
		if serveErr := srv.Serve(l); !errors.Is(serveErr, http.ErrServerClosed) {
			t.Errorf("serve: %v", serveErr)
		}
	}()
	t.Cleanup(func() {
		_ = srv.Close()
		<-served
	})
	return addr
}

// headersHandler answers with the session header and the session in the
// context that the handler sees.
func headersHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, inCtx := dokime.SessionFromContext(r.Context())
		w.Header().Set("X-Path", r.URL.Path)
		w.Header().Set("X-Session-Header", r.Header.Get("Dokime-Session"))
		if inCtx {
			w.Header().Set("X-Session-In-Context", "yes")
		}
		w.WriteHeader(http.StatusAccepted)
	})
}

func TestServerAt_SendsRequestsToTheServerOfTheApplication(t *testing.T) {
	addr := serveAt(t, 0, headersHandler())
	httpenv.Run(t, httpenv.ServerAt("http://"+addr+"/"), func(s *httpenv.Session) {
		s.App.GET("/users/1").Expect().
			Status(http.StatusAccepted).
			Header("X-Path", "/users/1").
			Header("X-Session-Header", "").
			Header("X-Session-In-Context", "")
		if got := s.App.BaseURL(); got != "http://"+addr {
			t.Errorf("BaseURL: expected http://%s, got %s", addr, got)
		}
	})
}

func TestServerAt_WaitsUntilTheServerListens(t *testing.T) {
	addr := serveAt(t, 200*time.Millisecond, headersHandler())
	httpenv.Run(t, httpenv.ServerAt("http://"+addr), func(s *httpenv.Session) {
		s.App.GET("/").Expect().Status(http.StatusAccepted)
	})
}

func TestServerAt_HandlerForwardsToTheServer(t *testing.T) {
	addr := serveAt(t, 0, headersHandler())
	httpenv.Run(t, httpenv.ServerAt("http://"+addr), func(s *httpenv.Session) {
		rec := httptest.NewRecorder()
		s.App.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/via-proxy", nil))
		if rec.Code != http.StatusAccepted || rec.Header().Get("X-Path") != "/via-proxy" {
			t.Errorf("expected 202 from the server for /via-proxy, got %d %q", rec.Code, rec.Header().Get("X-Path"))
		}
	})
}

func TestServerAt_InvalidURLFailsTest(t *testing.T) {
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		httpenv.Run(t, httpenv.ServerAt("localhost:8080"), func(*httpenv.Session) {})
	})
	if !failed || !strings.Contains(out, "must start with http:// or https://") {
		t.Errorf("expected a failure for the URL without a scheme, got failed=%v output:\n%s", failed, out)
	}
}

func TestServerAt_WithTLSFailsTest(t *testing.T) {
	addr := serveAt(t, 0, headersHandler())
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		httpenv.Run(t, httpenv.ServerAt("http://"+addr), func(*httpenv.Session) {}, httpenv.WithTLS())
	})
	if !failed || !strings.Contains(out, "WithTLS, WithInProcessTransport, and WithDetachedServerContext") {
		t.Errorf("expected a failure for WithTLS, got failed=%v output:\n%s", failed, out)
	}
}

func TestServerAt_SpanFailsTest(t *testing.T) {
	addr := serveAt(t, 0, headersHandler())
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		httpenv.Run(t, httpenv.ServerAt("http://"+addr), func(s *httpenv.Session) {
			s.App.GET("/").Expect().Calls("*").None()
		})
	})
	if !failed || !strings.Contains(out, "the app of ServerAt sends to a server that is not a server of dokime") {
		t.Errorf("expected a failure for the span of a ServerAt response, got failed=%v output:\n%s", failed, out)
	}
}

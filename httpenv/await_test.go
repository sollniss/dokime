package httpenv_test

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
)

// hookApp answers at once and sends the webhook after the response, as an
// application with a background queue does.
func hookApp(c *dokime.FactoryContext) http.Handler {
	client := httpenv.EgressClientFor(c)
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		go func() {
			time.Sleep(100 * time.Millisecond)
			req, _ := http.NewRequestWithContext(c.Context(), http.MethodPost,
				"https://hooks.example/hook", strings.NewReader(`{"event":"created"}`))
			if resp, err := client.Do(req); err == nil {
				_ = resp.Body.Close()
			}
		}()
	})
}

func newHookEnv(t *testing.T) *httpenv.Environment {
	t.Helper()
	env, err := httpenv.New(func(_ *testing.T, c *dokime.FactoryContext) http.Handler {
		return hookApp(c)
	}, httpenv.WithUpstream("hooks.example", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}), dokime.WithName("hooks")))
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestAwait_ReturnsCallThatArrivesLater(t *testing.T) {
	newHookEnv(t).Run(t, func(s *httpenv.Session) {
		s.App.POST("/orders").Expect().Status(http.StatusAccepted)
		s.HTTPUpstream("hooks").Calls("POST /hook").None()

		hook := s.HTTPUpstream("hooks").Await("POST /hook").Status(http.StatusNoContent)
		if got := hook.Sent().String(); got != `{"event":"created"}` {
			t.Errorf("body of the hook = %s", got)
		}
		s.Egress().Await("POST https://hooks.example/hook").Status(http.StatusNoContent)
	})
}

func TestAwait_FailsWithRecordedCalls(t *testing.T) {
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		newHookEnv(t).Run(t, func(s *httpenv.Session) {
			s.App.POST("/orders").Expect().Status(http.StatusAccepted)
			s.HTTPUpstream("hooks").Await("POST /other", dokime.Timeout(time.Second))
			t.Error("Await did not stop the test")
		})
	})
	if !failed || !strings.Contains(out, "0 of 1 calls match POST /other") ||
		!strings.Contains(out, "POST hooks.example/hook -> 204 No Content") {
		t.Errorf("expected a timeout with the recorded call, got failed=%v output:\n%s", failed, out)
	}
	if strings.Contains(out, "did not stop the test") {
		t.Errorf("expected Await to stop the test, got output:\n%s", out)
	}
}

func TestAwaitAtLeast_WaitsForSecondCallAndKeepsTransportErrors(t *testing.T) {
	env, err := httpenv.New(func(_ *testing.T, c *dokime.FactoryContext) http.Handler {
		client := httpenv.EgressClientFor(c)
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusAccepted)
			go func() {
				// A first attempt that fails, and a retry after a wait.
				for range 2 {
					req, _ := http.NewRequestWithContext(c.Context(), http.MethodPost,
						"https://hooks.example/hook", nil)
					if resp, err := client.Do(req); err == nil {
						_ = resp.Body.Close()
					}
					time.Sleep(100 * time.Millisecond)
				}
			}()
		})
	}, httpenv.WithUpstream("hooks.example", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}), dokime.WithName("hooks")))
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *httpenv.Session) {
		s.Egress().On("POST https://hooks.example/hook").Times(1).ReturnError(errors.New("connection reset"))
		s.App.POST("/orders").Expect().Status(http.StatusAccepted)

		calls := s.HTTPUpstream("hooks").AwaitAtLeast("POST /hook", 2).Count(2)
		if callErr := calls.Calls().Err(0); callErr == nil {
			t.Error("expected the transport error of the first call")
		}
		calls.Last().Status(http.StatusNoContent)
	})
}

package httpenv_test

import (
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
)

// laterHookEnv creates an environment whose application answers at once and
// sends a webhook after the delay. If the delay is 0, it sends no webhook.
// The application waits for its webhooks when it stops, in a cleanup of the
// factory.
func laterHookEnv(t *testing.T, delay time.Duration) *httpenv.Environment {
	t.Helper()
	env, err := httpenv.New(func(t *testing.T, c *dokime.FactoryContext) http.Handler {
		client := httpenv.EgressClientFor(c)
		var running sync.WaitGroup
		t.Cleanup(running.Wait) // The application stops.
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusAccepted)
			if delay == 0 {
				return
			}
			running.Go(func() {
				time.Sleep(delay)
				req, _ := http.NewRequestWithContext(c.Context(), http.MethodPost, "https://hooks.example/hook", nil)
				if resp, err := client.Do(req); err == nil {
					_ = resp.Body.Close()
				}
			})
		})
	}, httpenv.WithUpstream("hooks.example", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}),
		dokime.WithName("hooks")))
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestNever_PassesWithoutCall(t *testing.T) {
	laterHookEnv(t, 0).Run(t, func(s *httpenv.Session) {
		s.App.POST("/orders").Expect().Status(http.StatusAccepted)
		s.HTTPUpstream("hooks").Never("POST /hook", 50*time.Millisecond)
	})
}

func TestNever_FailsAtFirstCall(t *testing.T) {
	start := time.Now()
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		laterHookEnv(t, 50*time.Millisecond).Run(t, func(s *httpenv.Session) {
			s.App.POST("/orders").Expect().Status(http.StatusAccepted)
			s.HTTPUpstream("hooks").Never("POST /hook", 10*time.Second)
		})
	})
	if !failed || !strings.Contains(out, "None(): assert: expected no matching outbound call, got 1") {
		t.Errorf("expected a failure for the call, got failed=%v output:\n%s", failed, out)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("Never waited %s, want a failure at the first call", took)
	}
}

func TestNever_UsesFakeClockInBubble(t *testing.T) {
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		laterHookEnv(t, 30*time.Minute).RunInBubble(t, func(s *httpenv.Session) {
			s.App.POST("/orders").Expect().Status(http.StatusAccepted)
			start := time.Now()
			s.HTTPUpstream("hooks").Never("POST /hook", time.Hour)
			if took := time.Since(start); took != time.Hour {
				t.Errorf("fake clock advanced %s, want 1h", took)
			}
		})
	})
	if !failed || !strings.Contains(out, "got 1") || strings.Contains(out, "fake clock advanced") {
		t.Errorf("expected only the failure for the call after 30 minutes, got failed=%v output:\n%s", failed, out)
	}
}

func TestNeverUntilEnd_SeesCallAfterTheBody(t *testing.T) {
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		laterHookEnv(t, 50*time.Millisecond).Run(t, func(s *httpenv.Session) {
			s.App.POST("/orders").Expect().Status(http.StatusAccepted)
			s.HTTPUpstream("hooks").NeverUntilEnd("POST /hook")
			// The body ends before the application sends the webhook.
		})
	})
	if !failed || !strings.Contains(out, "None(): assert: expected no matching outbound call, got 1") {
		t.Errorf("expected a failure for the call after the body, got failed=%v output:\n%s", failed, out)
	}
}

func TestNeverUntilEnd_PassesWithoutCall(t *testing.T) {
	laterHookEnv(t, 0).Run(t, func(s *httpenv.Session) {
		s.App.POST("/orders").Expect().Status(http.StatusAccepted)
		s.Egress().NeverUntilEnd("POST https://hooks.example/hook")
	})
}

func TestNeverUntilEnd_ChecksTheSubSession(t *testing.T) {
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		laterHookEnv(t, 0).Run(t, func(s *httpenv.Session) {
			s.Run("quiet", func(_ *testing.T, s *httpenv.Session) {
				s.HTTPUpstream("hooks").NeverUntilEnd("POST /hook")
			})
			s.Run("noisy", func(_ *testing.T, s *httpenv.Session) {
				s.HTTPUpstream("hooks").NeverUntilEnd("POST /hook")
				req, _ := http.NewRequestWithContext(s.Context(), http.MethodPost, "https://hooks.example/hook", nil)
				if resp, err := httpenv.EgressClientFor(s).Do(req); err == nil {
					_ = resp.Body.Close()
				}
			})
		})
	})
	noisy := strings.Contains(out, "--- FAIL: dokimetest/noisy")
	if !failed || !noisy || strings.Contains(out, "--- FAIL: dokimetest/quiet") {
		t.Errorf("expected only the sub-session with the call to fail, got failed=%v output:\n%s", failed, out)
	}
}

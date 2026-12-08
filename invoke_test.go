package dokime_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
)

// newInvokeEnvironment returns an environment with a payments upstream. The
// tests of Invoke have no handler: the function of the invocation is the
// application.
func newInvokeEnvironment(t *testing.T) *httpenv.Environment {
	t.Helper()
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
		httpenv.WithUpstream("pay.example", ok, dokime.WithName("payments")),
	)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

// charge sends 1 request to the payments upstream, as an application does.
func charge(ctx context.Context, client *http.Client) error {
	req, err := http.NewRequestWithContext(
		ctx, http.MethodPost, "https://pay.example/v1/charges", strings.NewReader(`{}`),
	)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

func TestInvoke_CallsHoldOnlyCallsOfInvocation(t *testing.T) {
	env := newInvokeEnvironment(t)
	env.Run(t, func(s *httpenv.Session) {
		// A call before the invocation does not belong to the invocation.
		if err := charge(s.Context(), s.EgressClient()); err != nil {
			t.Fatal(err)
		}

		inv := s.Invoke("orders.created", func(ctx context.Context) error {
			return charge(ctx, s.EgressClient())
		}, dokime.WithPayload([]byte(`{"id":"42"}`)))
		inv.OK()
		inv.Calls("POST /v1/charges").Count(1)
		inv.Calls("GET /*").None()

		if got := len(slices.Collect(inv.Recorded())); got != 1 {
			t.Errorf("Recorded() has %d calls, want 1", got)
		}
		if inv.Name() != "orders.created" || inv.Err() != nil {
			t.Errorf("Name() = %q, Err() = %v", inv.Name(), inv.Err())
		}
		// The session sees both calls.
		s.HTTPUpstream("payments").Calls("POST /v1/charges").Count(2)
	})
}

func TestInvoke_FailureShowsInvocationOnce(t *testing.T) {
	errDup := errors.New("duplicate order")
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		env := newInvokeEnvironment(t)
		env.Run(t, func(s *httpenv.Session) {
			inv := s.Invoke("orders.created", func(ctx context.Context) error {
				_ = charge(ctx, s.EgressClient())
				return fmt.Errorf("handle: %w", errDup)
			}, dokime.WithPayload(`{"id":"42"}`))
			inv.ErrorIs(errDup) // This assertion passes.
			inv.OK()            // This assertion fails.
			inv.ErrorIs(io.EOF) // The chain already failed, so this assertion does nothing.
		})
	})
	if !failed {
		t.Fatal("expected the test to fail")
	}
	for _, want := range []string{
		"Invoke(orders.created): OK: assert: expected no error, got handle: duplicate order",
		"--- invocation ---",
		"name:     orders.created",
		`payload:  {"id":"42"}`,
		"error:    handle: duplicate order",
		"calls:    POST pay.example/v1/charges -> 200 OK",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output does not contain %q:\n%s", want, out)
		}
	}
	if n := strings.Count(out, "--- invocation ---"); n != 1 {
		t.Errorf("the output shows the invocation %d times, want 1:\n%s", n, out)
	}
}

func TestInvoke_ContextHoldsSession(t *testing.T) {
	httpenv.Run(t, http.NewServeMux(), func(s *httpenv.Session) {
		var got string
		s.Invoke("job", func(ctx context.Context) error {
			if sess, ok := dokime.SessionFromContext(ctx); ok {
				got = dokime.CoreOf(sess).ID()
			}
			return nil
		}).OK()
		if got != s.ID() {
			t.Errorf("the context holds the session %q, want %q", got, s.ID())
		}
	})
}

func TestInvoke_SettlesBubbleBeforeReturning(t *testing.T) {
	t.Run("goroutine of the function", func(t *testing.T) {
		httpenv.RunInBubble(t, http.NewServeMux(), func(s *httpenv.Session) {
			var done atomic.Bool
			inv := s.Invoke("job", func(context.Context) error {
				// The goroutine ends before Invoke returns, because Invoke
				// waits until every other goroutine of the bubble blocks.
				go done.Store(true)
				time.Sleep(time.Hour)
				return nil
			})
			inv.OK()
			if !done.Load() {
				t.Error("the goroutine of the invocation did not run before Invoke returned")
			}
			if inv.Duration() != time.Hour {
				t.Errorf("Duration() = %s, want %s", inv.Duration(), time.Hour)
			}
		})
	})
	t.Run("end of the context", func(t *testing.T) {
		httpenv.RunInBubble(t, http.NewServeMux(), func(s *httpenv.Session) {
			var cleaned atomic.Bool
			s.Invoke("job", func(ctx context.Context) error {
				// When the function returns, the context ends. Invoke then
				// waits until the goroutine blocks again.
				go func() {
					<-ctx.Done()
					cleaned.Store(true)
				}()
				return nil
			}).OK()
			if !cleaned.Load() {
				t.Error("the context of the invocation did not end before Invoke returned")
			}
		})
	})
}

func TestInvoke_DeadlineEndsContext(t *testing.T) {
	httpenv.RunInBubble(t, http.NewServeMux(), func(s *httpenv.Session) {
		start := time.Now()
		s.Invoke("job", func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		}, dokime.WithDeadline(time.Second)).ErrorIs(context.DeadlineExceeded)
		if elapsed := time.Since(start); elapsed != time.Second {
			t.Errorf("the deadline took %s of fake time, want %s", elapsed, time.Second)
		}
	})
}

func TestInvoke_InvalidFunctionFailsTest(t *testing.T) {
	for _, tc := range []struct {
		name string
		fn   func(context.Context) error
		want string
	}{
		{"panic", func(context.Context) error { panic("boom") }, "Invoke(job): panic: boom"},
		{"nil", nil, "Invoke(job): fn must not be nil"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var returned bool
			failed, out := dokimetest.FailedOutput(func(t *testing.T) {
				httpenv.Run(t, http.NewServeMux(), func(s *httpenv.Session) {
					s.Invoke("job", tc.fn)
					returned = true
				})
			})
			if !failed {
				t.Fatal("expected the test to fail")
			}
			if !strings.Contains(out, tc.want) {
				t.Errorf("output does not contain %q:\n%s", tc.want, out)
			}
			if returned {
				t.Error("Invoke did not stop the test")
			}
		})
	}
}

func TestInvoke_WorkerInvocationSeesOnlyOwnCalls(t *testing.T) {
	env := newInvokeEnvironment(t)
	env.Run(t, func(s *httpenv.Session) {
		// The calls of the workers interleave in the call log. The span tag
		// separates them.
		results := s.Concurrent(3, func(_ dokime.TestingT, s *httpenv.Session, i int) int {
			s.Invoke("job", func(ctx context.Context) error {
				return charge(ctx, s.EgressClient())
			}).OK().Calls("POST /v1/charges").Count(1)
			return i
		})
		if len(results) != 3 {
			t.Errorf("got %d results, want 3", len(results))
		}
		s.HTTPUpstream("payments").Calls("POST /v1/charges").Count(3)
	})
}

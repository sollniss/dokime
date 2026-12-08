package httpenv_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
)

// newSpanHandler returns the application of the span tests. "POST
// /checkout-later" answers at once and sends the charge from another goroutine,
// with a context that the end of the request does not cancel.
func newSpanHandler(client *http.Client) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /checkout", func(w http.ResponseWriter, r *http.Request) {
		if err := charge(r.Context(), client); err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	})
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("POST /checkout-later", func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithoutCancel(r.Context())
		go func() { _ = charge(ctx, client) }()
		w.WriteHeader(http.StatusAccepted)
	})
	return mux
}

func newSpanEnvironment(t *testing.T, opts ...dokime.EnvironmentOption) *httpenv.Environment {
	t.Helper()
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	opts = append([]dokime.EnvironmentOption{
		httpenv.WithUpstream("pay.example", ok, dokime.WithName("payments")),
	}, opts...)
	env, err := httpenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			return newSpanHandler(httpenv.EgressClientFor(s))
		},
		opts...,
	)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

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

func TestSpan_ResponseSeesOnlyOwnCalls(t *testing.T) {
	env := newSpanEnvironment(t)
	env.Run(t, func(s *httpenv.Session) {
		first := s.App.POST("/checkout").Expect().Status(http.StatusAccepted)
		second := s.App.POST("/checkout").Expect().Status(http.StatusAccepted)
		health := s.App.GET("/health").Expect().Status(http.StatusOK)

		// Each request sees only its own call. The session sees both.
		first.Calls("POST /v1/charges").Count(1)
		second.Calls("POST /v1/charges").Count(1)
		health.Calls("POST /*").None()
		s.HTTPUpstream("payments").Calls("POST /v1/charges").Count(2)

		if got := len(slices.Collect(first.Span().Recorded())); got != 1 {
			t.Errorf("Span().Recorded() has %d calls, want 1", got)
		}
		if first.Span().ID() == second.Span().ID() {
			t.Error("2 requests have the same span ID")
		}
	})
}

func TestSpan_ConcurrentRequestsDoNotMix(t *testing.T) {
	env := newSpanEnvironment(t)
	env.Run(t, func(s *httpenv.Session) {
		s.Concurrent(5, func(_ dokime.TestingT, s *httpenv.Session, _ int) *httpenv.DefaultResponse {
			resp := s.App.POST("/checkout").Expect().Status(http.StatusAccepted)
			resp.Calls("POST /v1/charges").Count(1)
			return resp
		})
		s.HTTPUpstream("payments").Calls("POST /v1/charges").Count(5)
	})
}

func TestSpan_CallAfterResponseKeepsSpan(t *testing.T) {
	env := newSpanEnvironment(t)
	env.RunInBubble(t, func(s *httpenv.Session) {
		resp := s.App.POST("/checkout-later").Expect().Status(http.StatusAccepted)
		// The goroutine keeps the values of the request context, so the charge
		// belongs to the request.
		s.Advance(0)
		resp.Calls("POST /v1/charges").Count(1)
	})
}

func TestSpan_FailureOutputListsOnlySpan(t *testing.T) {
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		env := newSpanEnvironment(t)
		env.Run(t, func(s *httpenv.Session) {
			s.App.POST("/checkout").Expect().Status(http.StatusAccepted)
			resp := s.App.GET("/health").Expect().Status(http.StatusOK)
			resp.Calls("POST /v1/charges").Count(1)
		})
	})
	if !failed {
		t.Fatal("expected the test to fail")
	}
	for _, want := range []string{
		"Request(GET /health).Calls(POST /v1/charges): Count(1): assert: " +
			"expected 1 matching outbound call(s), got 0",
		"no outbound calls were recorded",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output does not contain %q:\n%s", want, out)
		}
	}
	// The call of the other request is not in the list of this request.
	if strings.Contains(out, "pay.example/v1/charges") {
		t.Errorf("output lists the call of another request:\n%s", out)
	}
}

func TestSpan_ResponseCallsFailsWithoutSessionHeader(t *testing.T) {
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		env := newSpanEnvironment(t, httpenv.WithoutSessionHeader())
		env.Run(t, func(s *httpenv.Session) {
			resp := s.App.POST("/checkout").Expect().Status(http.StatusAccepted)
			// The session still records the call.
			s.HTTPUpstream("payments").Calls("POST /v1/charges").Count(1)
			resp.Calls("POST /v1/charges")
			t.Error("Calls returned without a span")
		})
	})
	if !failed {
		t.Fatal("expected the test to fail")
	}
	if !strings.Contains(out, "this response has no span") {
		t.Errorf("output does not name the cause:\n%s", out)
	}
	if strings.Contains(out, "Calls returned") {
		t.Errorf("Calls did not stop the test:\n%s", out)
	}
}

func TestSpan_StreamCollectKeepsSpan(t *testing.T) {
	env := newSpanEnvironment(t)
	env.Run(t, func(s *httpenv.Session) {
		resp := s.App.POST("/checkout").Stream().Status(http.StatusAccepted).Collect()
		resp.Calls("POST /v1/charges").Count(1)
	})
}

func TestSpan_IDsCountPerTest(t *testing.T) {
	// The span IDs count from 1 in each top-level test, so a request has the
	// same span header on each run of a test.
	var firsts [2]string
	for i := range firsts {
		env := newSpanEnvironment(t)
		env.Run(t, func(s *httpenv.Session) {
			firsts[i] = s.App.GET("/health").Expect().Span().ID()
			second := s.App.GET("/health").Expect().Span().ID()
			var worker string
			s.Run("child", func(_ *testing.T, s *httpenv.Session) {
				worker = s.App.GET("/health").Expect().Span().ID()
			})
			if ids := []string{firsts[i], second, worker}; ids[0] == ids[1] || ids[1] == ids[2] || ids[0] == ids[2] {
				t.Errorf("spans of 1 test share an ID: %v", ids)
			}
		})
	}
	if firsts != [2]string{"1", "1"} {
		t.Errorf("the first spans of 2 tests have the IDs %v, want 1 in each test", firsts)
	}
}

// typedSpanSession is a session with the response type *tResp for the app and
// the recorded calls.
type typedSpanSession struct {
	dokime.SessionBase[*typedSpanSession]
	httpenv.CallsAs[*tResp]

	App httpenv.AppOf[*httpenv.DefaultRequest[*tResp], *tResp]
}

func TestSpan_CallsHaveResponseType(t *testing.T) {
	env, err := dokime.NewCustomEnvironment(
		func(_ *testing.T, s *dokime.FactoryContext) *typedSpanSession {
			handler := newCallerApp(httpenv.EgressClientFor(s)).handler()
			return &typedSpanSession{
				App: httpenv.NewAppOf[*httpenv.DefaultRequest[*tResp], *tResp](s, handler),
			}
		},
		httpenv.WithUpstream("api.payments.example", chargesStub(), dokime.WithName("payments")),
	)
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *typedSpanSession) {
		// BodyEq is a method of tResp, so each BodyEq line compiles only if
		// the calls have that type.
		resp := s.App.POST("/charge").Expect().Status(http.StatusOK)
		call := resp.Span().Calls("POST /v1/charges").Count(1).Last()
		call.BodyEq(string(call.Body()))

		inv := s.Invoke("charge", func(ctx context.Context) error {
			req, reqErr := http.NewRequestWithContext(ctx, http.MethodPost,
				"https://api.payments.example/v1/charges", strings.NewReader(`{"amount":1}`))
			if reqErr != nil {
				return reqErr
			}
			res, doErr := s.EgressClient().Do(req)
			if doErr != nil {
				return doErr
			}
			return res.Body.Close()
		}).OK()
		invCall := inv.Span().Calls("POST /v1/charges").Count(1).Last()
		invCall.BodyEq(string(invCall.Body()))

		// The span of any session is a SpanSource, so an adapter takes it.
		var src dokime.SpanSource = resp.Span()
		if src.ID() != resp.Span().ID() || len(slices.Collect(src.Recorded())) != 1 {
			t.Errorf(
				"the span of a typed response is not a usable SpanSource: id=%q calls=%d",
				src.ID(),
				len(slices.Collect(src.Recorded())),
			)
		}
		src = inv
		if src.ID() != inv.ID() || len(slices.Collect(src.Recorded())) != 1 {
			t.Errorf("the invocation is not a usable SpanSource: id=%q calls=%d",
				src.ID(), len(slices.Collect(src.Recorded())))
		}
	})
}

func TestSpanCalls_HintNamesCallsWithoutSpan(t *testing.T) {
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		env, err := httpenv.New(func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			client := httpenv.EgressClientFor(s)
			return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				// The application does not give the context of the request to
				// its client, so the call has no span.
				req, _ := http.NewRequestWithContext(
					context.Background(), //nolint:usetesting // The application does not pass the context of the request.
					http.MethodGet,
					"https://api.example/feed",
					nil,
				)
				if resp, err := client.Do(req); err == nil {
					_ = resp.Body.Close()
				}
				w.WriteHeader(http.StatusOK)
			})
		}, httpenv.WithUpstream("api.example", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})))
		if err != nil {
			t.Fatal(err)
		}
		env.Run(t, func(s *httpenv.Session) {
			s.App.GET("/").Expect().Status(http.StatusOK).
				Calls("GET /feed").Count(1)
		})
	})
	want := "hint: 1 matching outbound call(s) without a span ran during Request(GET /)."
	if !failed || !strings.Contains(out, want) {
		t.Errorf("failed = %v, want output with %q:\n%s", failed, want, out)
	}
}

package httpenv_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
)

// chargesPattern matches the call that callerApp sends for the inbound
// request "POST /charge".
const chargesPattern = "POST https://" + callerTargetHost + "/v1/charges"

// hookLog records the hook events of all sessions and all goroutines.
type hookLog struct {
	mu     sync.Mutex
	events []string
}

func (l *hookLog) add(e string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, e)
}

func (l *hookLog) get() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.events)
}

func TestEgressOn_NewestRuleAnswers(t *testing.T) {
	for _, tc := range []struct {
		name  string
		rules func(s *httpenv.Session)
		want  int
	}{
		{
			name: "rule before upstream",
			rules: func(s *httpenv.Session) {
				s.Egress().On("POST https://api.payments.example/v1/charges").
					Respond(http.StatusTooManyRequests, `{"error":"rate_limited"}`)
			},
			want: http.StatusTooManyRequests,
		},
		{
			name: "newer rule before older rule",
			rules: func(s *httpenv.Session) {
				s.Egress().On("POST /v1/charges").Respond(http.StatusTeapot, `{}`)
				s.Egress().On("POST /v1/charges").Respond(http.StatusConflict, `{}`)
			},
			want: http.StatusConflict,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newCallerEnv(t, httpenv.WithUpstream("api.payments.example", chargesStub()))
			env.Run(t, func(s *httpenv.Session) {
				tc.rules(s)

				s.App.POST("/charge").Expect().Status(tc.want)

				s.HTTPUpstream("api.payments.example").Calls("POST /v1/charges").
					Count(1).
					Last().Status(tc.want)
			})
		})
	}
}

func TestEgressOn_RuleEndsWithSubTest(t *testing.T) {
	t.Run("sequential sibling", func(t *testing.T) {
		env := newCallerEnv(t, httpenv.WithUpstream("api.payments.example", chargesStub()))
		env.Run(t, func(s *httpenv.Session) {
			s.Run("overrides", func(_ *testing.T, s *httpenv.Session) {
				s.Egress().On("POST /v1/charges").Respond(http.StatusTeapot, `{}`)
				s.App.POST("/charge").Expect().Status(http.StatusTeapot)
			})

			s.Run("sees the upstream again", func(_ *testing.T, s *httpenv.Session) {
				s.App.POST("/charge").Expect().Status(http.StatusOK)
			})
		})
	})

	t.Run("parallel sibling cleanup", func(t *testing.T) {
		env := newCallerEnv(t, httpenv.WithUpstream("api.payments.example", chargesStub()))
		env.Run(t, func(s *httpenv.Session) {
			ruleAdded := make(chan struct{})
			fastDone := make(chan struct{})
			s.Run("fast", func(t *testing.T, _ *httpenv.Session) {
				t.Parallel()
				t.Cleanup(func() { close(fastDone) })
				<-ruleAdded
			})
			s.Run("slow", func(t *testing.T, s *httpenv.Session) {
				t.Parallel()
				s.Egress().On("POST /v1/charges").Respond(http.StatusTeapot, `{}`)
				close(ruleAdded)
				// The cleanup of the other sub-test must not remove this rule.
				<-fastDone
				s.App.POST("/charge").Expect().Status(http.StatusTeapot)
			})
		})
	})
}

func TestEgressRule_NewResponseReplacesOldResponse(t *testing.T) {
	// The rule answered a call before the test changed its response. The next
	// call must get the new response.
	env := newCallerEnv(t)
	env.Run(t, func(s *httpenv.Session) {
		rule := s.Egress().On("POST https://api.payments.example/v1/charges").Respond(http.StatusTeapot, `{}`)
		s.App.POST("/charge").Expect().Status(http.StatusTeapot)

		rule.Respond(http.StatusConflict, `{}`)
		s.App.POST("/charge").Expect().Status(http.StatusConflict)

		rule.ReturnError(errors.New("connection refused"))
		s.App.POST("/charge").Expect().Status(http.StatusBadGateway)

		rule.RespondJSON(http.StatusCreated, map[string]string{"id": "ch_1"})
		s.App.POST("/charge").Expect().Status(http.StatusCreated)
	})
}

func TestEgressRule_RespondJSONEncodesValue(t *testing.T) {
	env := newCallerEnv(t,
		httpenv.WithUpstream("api.payments.example", chargesStub()),
	)

	env.Run(t, func(s *httpenv.Session) {
		s.Egress().On("* /v1/charges").
			RespondJSON(http.StatusCreated, map[string]string{"id": "ch_json"})

		s.App.POST("/charge").Expect().Status(http.StatusCreated)

		var got struct {
			ID string `json:"id"`
		}
		s.HTTPUpstream("api.payments.example").Calls("POST /v1/charges").Last().As(&got)
		if got.ID != "ch_json" {
			t.Errorf("id: got %q, want %q", got.ID, "ch_json")
		}
	})
}

func TestEgressRule_ReturnErrorIsTransportError(t *testing.T) {
	// A fake http.Handler cannot give this result.
	sentinel := errors.New("connection refused")

	var app *callerApp
	env, err := httpenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			app = newCallerApp(httpenv.EgressClientFor(s))
			return app.handler()
		},
		httpenv.WithUpstream("api.payments.example", chargesStub()),
	)
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		s.Egress().On("POST https://api.payments.example/v1/charges").ReturnError(sentinel)

		s.App.POST("/charge").Expect().Status(http.StatusBadGateway)

		set := s.HTTPUpstream("api.payments.example").Calls("POST /v1/charges").Count(1)
		if e := set.Err(0); e == nil || !errors.Is(e, sentinel) {
			t.Errorf("recorded error: got %v, want one wrapping %v", e, sentinel)
		}

		// The application also got the failure, not only the recorder.
		if got, _ := app.lastErr.Load().(string); got == "" {
			t.Error("expected the application to observe the transport error")
		}
	})
}

func TestEgressRule_WithoutResponseIsTransportError(t *testing.T) {
	var app *callerApp
	env, err := httpenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			app = newCallerApp(httpenv.EgressClientFor(s))
			return app.handler()
		},
		httpenv.WithUpstream("api.payments.example", chargesStub()),
	)
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		s.Egress().On("POST /v1/charges") // The rule has no response.

		s.App.POST("/charge").Expect().Status(http.StatusBadGateway)

		got, _ := app.lastErr.Load().(string)
		if !strings.Contains(got, "no response attached") {
			t.Errorf("expected an inert-rule error, got %q", got)
		}
	})
}

func TestEgress_MatchesHostAsDNSAndSchemeExactly(t *testing.T) {
	httpenv.Run(t, nil, func(s *httpenv.Session) {
		s.Egress().On("GET http://API.payments.example:80/v1/*").Respond(http.StatusCreated, "")
		for _, tc := range []struct {
			url  string
			want int
		}{
			{"https://api.payments.example/v1/a", http.StatusOK},
			{"https://API.Payments.Example:443/v1/b", http.StatusOK},
			{"http://api.payments.example/v1/c", http.StatusCreated},
			{"http://api.payments.example:80/v1/d", http.StatusCreated},
		} {
			resp, err := httpenv.EgressClientFor(s).Get(tc.url)
			if err != nil {
				t.Fatalf("GET %s: %v", tc.url, err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != tc.want {
				t.Errorf("GET %s: status %d, want %d", tc.url, resp.StatusCode, tc.want)
			}
		}
		s.Egress().Calls("GET https://api.payments.example:443/v1/*").Count(2)
		s.HTTPUpstream("api.payments.example").Calls("GET /v1/*").Count(4)
	}, httpenv.WithUpstream("Api.Payments.Example", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})))
}

func TestEgressRule_InvalidArgumentPanics(t *testing.T) {
	for _, tc := range []struct {
		name      string
		misuse    func(s *httpenv.Session)
		wantPanic string
	}{
		{name: "pattern without method", misuse: func(s *httpenv.Session) { s.Egress().On("/v1/charges") }},
		{name: "empty pattern", misuse: func(s *httpenv.Session) { s.Egress().On("  ") }},
		{name: "pattern with relative path", misuse: func(s *httpenv.Session) { s.Egress().On("GET relative/path") }},
		{
			name:      "pattern with WebSocket scheme",
			misuse:    func(s *httpenv.Session) { s.Egress().On("GET wss://api.payments.example/v1") },
			wantPanic: `the scheme must be "http" or "https"`,
		},
		{
			name:      "nil handler",
			misuse:    func(s *httpenv.Session) { s.Egress().On(chargesPattern).Handle(nil) },
			wantPanic: "Handle: h must not be nil",
		},
		{
			name:      "nil wrap",
			misuse:    func(s *httpenv.Session) { s.Egress().On(chargesPattern).Wrap(nil) },
			wantPanic: "Wrap: fn must not be nil",
		},
		{
			name:      "Times zero",
			misuse:    func(s *httpenv.Session) { s.Egress().On(chargesPattern).Times(0) },
			wantPanic: "must be positive",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			newCallerEnv(t).Run(t, func(s *httpenv.Session) {
				defer func() {
					r := recover()
					if r == nil || !strings.Contains(fmt.Sprint(r), tc.wantPanic) {
						t.Errorf("expected a panic that contains %q, got %v", tc.wantPanic, r)
					}
				}()
				tc.misuse(s)
			})
		})
	}
}

func TestEgressRule_TimesPassesThroughAfterN(t *testing.T) {
	env := newCallerEnv(t, httpenv.WithUpstream(callerTargetHost, chargesStub()))
	env.Run(t, func(s *httpenv.Session) {
		s.Egress().On(chargesPattern).Times(2).Respond(http.StatusServiceUnavailable, "")

		s.App.POST("/charge").Expect().Status(http.StatusServiceUnavailable)
		s.App.POST("/charge").Expect().Status(http.StatusServiceUnavailable)
		s.App.POST("/charge").Expect().Status(http.StatusOK)

		s.HTTPUpstream(callerTargetHost).Calls("POST /v1/charges").Count(3)
	})
}

func TestEgressRule_WrapSeesBodyAndChangesResponse(t *testing.T) {
	env := newCallerEnv(t, httpenv.WithUpstream(callerTargetHost, chargesStub()))
	env.Run(t, func(s *httpenv.Session) {
		s.Egress().On(chargesPattern).Wrap(func(r *http.Request, next httpenv.RoundTripFunc) (*http.Response, error) {
			// As with a RoundTripper, a function that reads the body gives
			// the layers below a new body.
			body, _ := io.ReadAll(r.Body)
			_ = r.Body.Close()
			if string(body) != `{"amount":100}` {
				return nil, fmt.Errorf("wrap saw body %q", body)
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			resp, err := next(r)
			if err != nil {
				return nil, err
			}
			resp.Header.Set("X-Wrapped", "1")
			return resp, nil
		})

		resp := s.App.POST("/charge").Expect().Status(http.StatusOK)
		if !strings.Contains(resp.String(), `"received":{"amount":100}`) {
			t.Errorf("the upstream must receive the body a Wrap read, got %s", resp.String())
		}
		s.HTTPUpstream(callerTargetHost).Calls("POST /v1/charges").
			Count(1).
			Last().Header("X-Wrapped", "1")
	})
}

func TestEgressRule_WrapsStackNewestOutermost(t *testing.T) {
	env := newCallerEnv(t, httpenv.WithUpstream(callerTargetHost, chargesStub()))
	env.Run(t, func(s *httpenv.Session) {
		log := &hookLog{}
		layer := func(name string) func(*http.Request, httpenv.RoundTripFunc) (*http.Response, error) {
			return func(r *http.Request, next httpenv.RoundTripFunc) (*http.Response, error) {
				log.add(name)
				return next(r)
			}
		}
		s.Egress().On(chargesPattern).Wrap(layer("older"))
		s.Egress().On(chargesPattern).Wrap(layer("newer"))

		s.App.POST("/charge").Expect().Status(http.StatusOK)
		if got, want := log.get(), []string{"newer", "older"}; !slices.Equal(got, want) {
			t.Fatalf("layers: got %v, want %v", got, want)
		}
	})
}

func TestEgressRule_WrapCanAnswerWithoutNext(t *testing.T) {
	env := newCallerEnv(t, httpenv.WithUpstream(callerTargetHost, chargesStub()))
	env.Run(t, func(s *httpenv.Session) {
		errTimeout := errors.New("timeout")
		s.Egress().On(chargesPattern).Wrap(func(r *http.Request, _ httpenv.RoundTripFunc) (*http.Response, error) {
			_ = r.Body.Close()
			return nil, errTimeout
		})
		s.App.POST("/charge").Expect().Status(http.StatusBadGateway)
		if err := s.Egress().Calls(chargesPattern).Err(0); !errors.Is(err, errTimeout) {
			t.Fatalf("recorded error: got %v, want %v", err, errTimeout)
		}
	})
}

package httpenv_test

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
)

const callerTargetHost = "api.payments.example"

// callerApp is an application that calls an upstream for each request that it
// receives.
type callerApp struct {
	http   *http.Client
	target string
	// lastErr keeps the error of the outbound request, so tests can check the
	// result in the application.
	lastErr atomic.Value
}

func newCallerApp(client *http.Client) *callerApp {
	return &callerApp{http: client, target: "https://" + callerTargetHost}
}

func (a *callerApp) handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("POST /charge", func(w http.ResponseWriter, r *http.Request) {
		req, err := http.NewRequestWithContext(
			r.Context(), http.MethodPost,
			a.target+"/v1/charges", strings.NewReader(`{"amount":100}`),
		)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		req.Header.Set("Idempotency-Key", "key-1")
		resp, err := a.http.Do(req)
		if err != nil {
			a.lastErr.Store(err.Error())
			http.Error(w, "upstream unreachable", http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		for _, v := range resp.Header.Values("Content-Type") {
			w.Header().Add("Content-Type", v)
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(body)
	})

	mux.HandleFunc("GET /noop", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	return mux
}

// chargesStub sends back the Idempotency-Key header and the body of the
// request, so tests can see the data that arrived at the upstream.
func chargesStub() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/charges", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		fmt.Fprintf(w, `{"id":"ch_1","key":%q,"received":%s}`,
			r.Header.Get("Idempotency-Key"), string(body))
	})
	return mux
}

// newCallerEnv creates an environment with a callerApp.
func newCallerEnv(t *testing.T, opts ...dokime.EnvironmentOption) *httpenv.Environment {
	t.Helper()
	env, err := httpenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			return newCallerApp(httpenv.EgressClientFor(s)).handler()
		},
		opts...,
	)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestWithUpstream_RecordsRequestAndResponse(t *testing.T) {
	env := newCallerEnv(t,
		httpenv.WithUpstream("api.payments.example", chargesStub()),
	)

	env.Run(t, func(s *httpenv.Session) {
		s.App.POST("/charge").Expect().Status(http.StatusOK)

		sent := s.HTTPUpstream("api.payments.example").Calls("POST /v1/charges").
			Count(1).
			Last().
			Status(http.StatusOK).
			Header("Content-Type", "application/json")

		if got := string(sent.Response.Request.BodyBytes()); got != `{"amount":100}` {
			t.Errorf("recorded outbound body: got %q, want %q", got, `{"amount":100}`)
		}
		if got := sent.Response.Request.Method(); got != http.MethodPost {
			t.Errorf("recorded outbound method: got %q, want POST", got)
		}

		var echoed struct {
			Key      string         `json:"key"`
			Received map[string]int `json:"received"`
		}
		sent.As(&echoed)
		if echoed.Key != "key-1" {
			t.Errorf("upstream saw Idempotency-Key %q, want %q", echoed.Key, "key-1")
		}
		if echoed.Received["amount"] != 100 {
			t.Errorf("upstream saw amount %d, want 100", echoed.Received["amount"])
		}
	})
}

func TestWithUpstream_ResolvesByHostNameAndAlias(t *testing.T) {
	env := newCallerEnv(t,
		httpenv.WithUpstream("api.payments.example",
			chargesStub(),
			dokime.WithName("payments"),
			dokime.WithAliases("gateway", "billing"),
		),
	)

	env.Run(t, func(s *httpenv.Session) {
		s.App.POST("/charge").Expect().Status(http.StatusOK)

		for _, name := range []string{"api.payments.example", "payments", "gateway", "billing"} {
			s.HTTPUpstream(name).Calls("POST /v1/charges").Count(1)
		}
	})
}

func TestWithUpstream_ServesRegisteredAuthority(t *testing.T) {
	// A registered host with a port serves the URLs that reach that port.
	// The default port of the scheme of a URL can be left out.
	upstream := func(name string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, name) })
	}
	fallback := httpenv.RoundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("fallback")),
		}, nil
	})
	httpenv.Run(t, nil, func(s *httpenv.Session) {
		for _, tc := range []struct {
			url  string
			want string
		}{
			{"https://api.test:80/", "port 80"},
			{"http://api.test/", "port 80"},
			{"http://api.test:80/", "port 80"},
			{"https://api.test/", "port 443"},
			{"http://api.test:443/", "port 443"},
			{"https://api.example/", "pay"},
			{"https://API.Example:443/", "pay"},
			{"http://api.example/", "fallback"},
		} {
			resp, err := httpenv.EgressClientFor(s).Get(tc.url)
			if err != nil {
				t.Fatalf("GET %s: %v", tc.url, err)
			}
			got, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if string(got) != tc.want {
				t.Errorf("GET %s: answered by %q, want %q", tc.url, got, tc.want)
			}
		}
		s.HTTPUpstream("api.test:80").Calls("GET /").Count(3)
		s.HTTPUpstream("API.Example:443").Calls("GET /").Count(2)
	},
		httpenv.WithUpstream("api.test:80", upstream("port 80")),
		httpenv.WithUpstream("api.test:443", upstream("port 443")),
		httpenv.WithUpstream("API.Example:443", upstream("pay"), dokime.WithName("pay")),
		httpenv.WithEgressFallback(fallback),
	)
}

func TestWithUpstream_KeepsMatcherOfCaller(t *testing.T) {
	byRoute := func(pattern string) (dokime.CallMatcher, error) {
		return dokime.MatcherFunc(pattern, func(c *dokime.Call) bool { return c.Route == pattern }), nil
	}
	env := newCallerEnv(t,
		httpenv.WithUpstream("api.payments.example", chargesStub(), dokime.WithMatcher(byRoute)),
	)

	env.Run(t, func(s *httpenv.Session) {
		s.App.POST("/charge").Expect().Status(http.StatusOK)

		// Here, the HTTP pattern "POST /v1/charges" matches nothing.
		s.Upstream[string]("api.payments.example").Calls("/v1/charges").Count(1)
	})
}

func TestWithUpstream_InvalidRegistrationIsError(t *testing.T) {
	for _, tc := range []struct {
		name    string
		opts    []dokime.EnvironmentOption
		wantErr []string
	}{
		{
			name: "duplicate host",
			opts: []dokime.EnvironmentOption{
				httpenv.WithUpstream("api.payments.example", http.NewServeMux()),
				httpenv.WithUpstream("api.payments.example", http.NewServeMux()),
			},
		},
		{
			name: "duplicate host with the default port",
			opts: []dokime.EnvironmentOption{
				httpenv.WithUpstream("api.payments.example", http.NewServeMux()),
				httpenv.WithUpstream("API.payments.example:443", http.NewServeMux()),
			},
			wantErr: []string{"api.payments.example:443", "overlaps"},
		},
		{
			name: "duplicate name",
			opts: []dokime.EnvironmentOption{
				httpenv.WithUpstream("a.example", http.NewServeMux(), dokime.WithName("dup")),
				httpenv.WithUpstream("b.example", http.NewServeMux(), dokime.WithName("dup")),
			},
		},
		{
			name: "name collides with a host",
			opts: []dokime.EnvironmentOption{
				httpenv.WithUpstream("a.example", http.NewServeMux()),
				httpenv.WithUpstream("b.example", http.NewServeMux(), dokime.WithName("a.example")),
			},
		},
		{
			name: "empty name",
			opts: []dokime.EnvironmentOption{
				httpenv.WithUpstream("api.payments.example", http.NewServeMux(), dokime.WithName("")),
			},
			wantErr: []string{"WithName", "must not be empty"},
		},
		{
			name: "empty alias",
			opts: []dokime.EnvironmentOption{
				httpenv.WithUpstream("api.payments.example", http.NewServeMux(), dokime.WithAliases("ok", "")),
			},
			wantErr: []string{"WithAliases", "must not be empty"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := httpenv.New(
				func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
				tc.opts...,
			)
			if err == nil {
				t.Fatal("expected an error")
			}
			for _, want := range tc.wantErr {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not contain %q", err, want)
				}
			}
		})
	}
}

func TestHTTPUpstream_UnknownNamePanics(t *testing.T) {
	env := newCallerEnv(t,
		httpenv.WithUpstream("api.payments.example", chargesStub()),
	)

	env.Run(t, func(s *httpenv.Session) {
		defer func() {
			if recover() == nil {
				t.Error("expected a panic for an unregistered upstream")
			}
		}()
		_ = s.HTTPUpstream("nope.example")
	})
}

func TestEgress_PatternWithoutMethodPanics(t *testing.T) {
	env := newCallerEnv(t,
		httpenv.WithUpstream("api.payments.example", chargesStub()),
	)

	for _, pattern := range []string{"/v1/charges", "https://api.payments.example/v1", " "} {
		env.Run(t, func(s *httpenv.Session) {
			defer func() {
				if recover() == nil {
					t.Errorf("Calls(%q): expected a panic for a pattern without a method", pattern)
				}
			}()
			_ = s.Egress().Calls(pattern)
		})
	}
}

func TestEgress_PatternWithFragmentPanics(t *testing.T) {
	env := newCallerEnv(t, httpenv.WithUpstream(callerTargetHost, http.HandlerFunc(
		func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })))
	for _, pattern := range []string{"GET /page#top", "GET /search?q=%zz"} {
		env.Run(t, func(s *httpenv.Session) {
			for name, use := range map[string]func(){
				"On":    func() { s.Egress().On(pattern) },
				"Calls": func() { _ = s.Egress().Calls(pattern) },
			} {
				func() {
					defer func() {
						if p := recover(); p == nil || !strings.Contains(fmt.Sprint(p), "invalid pattern") {
							t.Errorf("%s(%q): got panic %v, want a panic about the invalid pattern", name, pattern, p)
						}
					}()
					use()
				}()
			}
		})
	}
}

func TestEgress_PatternQueryMatchesParameters(t *testing.T) {
	env := newCallerEnv(t, httpenv.WithUpstream(callerTargetHost, http.HandlerFunc(
		func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })))
	get := func(s *httpenv.Session, target string) int {
		req, _ := http.NewRequestWithContext(s.Context(), http.MethodGet, "https://"+callerTargetHost+target, nil)
		resp, err := httpenv.EgressClientFor(s).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}

	env.Run(t, func(s *httpenv.Session) {
		s.Egress().On("GET /v1/search?q=shoes").Respond(http.StatusTeapot, "")

		if got := get(s, "/v1/search?tag=red&q=shoes&tag=sale"); got != http.StatusTeapot {
			t.Errorf("q=shoes: status %d, want %d from the rule", got, http.StatusTeapot)
		}
		if got := get(s, "/v1/search?q=hats&tag=red,sale&empty="); got != http.StatusOK {
			t.Errorf("q=hats: status %d, want %d from the upstream", got, http.StatusOK)
		}

		up := s.HTTPUpstream(callerTargetHost)
		up.Calls("GET /v1/search").Count(2)                  // Without a query, any query.
		up.Calls("GET /v1/search?q=shoes").Count(1)          // 1 parameter.
		up.Calls("GET /v1/search?tag=sale&q=shoes").Count(1) // The order does not matter.
		up.Calls("GET /v1/search?q=shoes&q=hats").Count(0)   // Each pair must match.
		up.Calls("GET /v1/search?tag").Count(2)              // Only the key.
		up.Calls("GET /v1/search?tag=sale").Count(1)         // 1 of the values of a repeated key.
		up.Calls("GET /v1/search?tag=red&tag=sale").Count(1) // All values of a repeated key.
		up.Calls("GET /v1/search?tag=red,sale").Count(1)     // A comma is part of the value.
		up.Calls("GET /v1/search?tag=red").Count(1)          // So "red,sale" is not "red".
		up.Calls("GET /v1/search?empty=").Count(1)           // An empty value.
		up.Calls("GET /v1/search?q=").Count(0)               // An empty value is not any value.
		up.Calls("GET /v1/*?q=hats").Count(1)                // With a prefix.
		s.Egress().Calls("GET https://" + callerTargetHost + "/v1/search?q=hats").Count(1)
	})
}

func TestEgress_UnmatchedRequestFailsTest(t *testing.T) {
	t.Run("top-level test", func(t *testing.T) {
		var outboundErr error
		failed, out := dokimetest.FailedOutput(func(t *testing.T) {
			env := newCallerEnv(t)
			env.Run(t, func(s *httpenv.Session) {
				req, err := http.NewRequestWithContext(
					s.Context(), http.MethodGet, "https://unregistered.example/x", nil,
				)
				if err != nil {
					t.Fatal(err)
				}
				_, outboundErr = s.EgressClient().Do(req)
			})
		})

		if !failed {
			t.Error("an unmatched outbound request must fail the test")
		}
		if outboundErr == nil {
			t.Error("an unmatched outbound request must return an error to the application")
		}
		for _, want := range []string{"unregistered.example", "registered upstreams", "httpenv.WithUpstream"} {
			if !strings.Contains(out, want) {
				t.Errorf("failure output missing %q; got:\n%s", want, out)
			}
		}
	})

	t.Run("sub-test", func(t *testing.T) {
		// The application got its client from the root session, but the
		// failure must go to the sub-test.
		var childFailed bool
		failed := dokimetest.Failed(func(t *testing.T) {
			env := newCallerEnv(t)
			env.Run(t, func(s *httpenv.Session) {
				s.Run("child", func(t *testing.T, s *httpenv.Session) {
					s.App.POST("/charge").Expect().Status(http.StatusBadGateway)
					childFailed = t.Failed()
				})
			})
		})
		if !failed {
			t.Error("an unmatched outbound request must fail the test")
		}
		if !childFailed {
			t.Error("the sub-test that caused the unmatched request must fail")
		}
	})

	t.Run("wrap next without upstream", func(t *testing.T) {
		env := newCallerEnv(t)
		failed := dokimetest.Failed(func(t *testing.T) {
			env.Run(t, func(s *httpenv.Session) {
				s.Egress().
					On(chargesPattern).
					Wrap(func(r *http.Request, next httpenv.RoundTripFunc) (*http.Response, error) {
						return next(r)
					})
				s.App.POST("/charge").Expect().Status(http.StatusBadGateway)
			})
		})
		if !failed {
			t.Fatal("next with nothing beneath must fail the test like an unmatched call")
		}
	})
}

func TestWithEgressFallback_AnswersUnmatched(t *testing.T) {
	var reached atomic.Bool
	fallback := httpenv.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
		reached.Store(true)
		_ = req.Body.Close()
		return stubResponse(http.StatusTeapot, `{"via":"fallback"}`, req), nil
	})

	env := newCallerEnv(t, httpenv.WithEgressFallback(fallback))

	env.Run(t, func(s *httpenv.Session) {
		s.App.POST("/charge").Expect().Status(http.StatusTeapot)

		if !reached.Load() {
			t.Error("fallback transport was not used")
		}
		// A call to the egress fallback belongs to no upstream.
		s.Egress().Calls("POST /v1/charges").Count(1).
			Last().Status(http.StatusTeapot)
	})
}

func stubResponse(status int, body string, req *http.Request) *http.Response {
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	return &http.Response{
		Status:        fmt.Sprintf("%d %s", status, http.StatusText(status)),
		StatusCode:    status,
		Header:        h,
		Body:          io.NopCloser(strings.NewReader(body)),
		ContentLength: int64(len(body)),
		Request:       req,
	}
}

func TestEgress_CallPatternsMatchMethodHostPath(t *testing.T) {
	env := newCallerEnv(t,
		httpenv.WithUpstream("api.payments.example", chargesStub()),
	)

	env.Run(t, func(s *httpenv.Session) {
		s.App.POST("/charge").Expect().Status(http.StatusOK)

		up := s.HTTPUpstream("api.payments.example")
		up.Calls("POST /v1/charges").Count(1) // The same path.
		up.Calls("* /v1/charges").Count(1)    // All methods.
		up.Calls("POST /v1/*").Count(1)       // A prefix.
		up.Calls("post /v1/charges").Count(1) // The method can be in small letters.
		up.Calls("GET /v1/charges").Count(0)  // A different method.
		up.Calls("POST /v2/charges").Count(0) // A different path.
		up.Calls("POST /v1/charge").Count(0)  // The same path only, not a prefix.
		up.Calls("*").Count(1)                // All methods and all targets.
		up.Calls("POST").Count(1)             // All targets.
		up.Calls("GET").Count(0)              // All targets, a different method.
		up.Calls("* /*").AtLeast(1).AtMost(1)

		s.Egress().Calls("POST https://api.payments.example/v1/charges").Count(1)
		s.Egress().Calls("POST https://other.example/v1/charges").Count(0)
	})
}

func TestEgress_URLWithoutPathMatchesRoot(t *testing.T) {
	env, err := httpenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			client := httpenv.EgressClientFor(s)
			mux := http.NewServeMux()
			// If a client sends a request to only the base URL, the path is
			// empty.
			mux.HandleFunc("GET /ping", func(w http.ResponseWriter, r *http.Request) {
				req, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, "https://api.example.com", nil)
				resp, err := client.Do(req)
				if err != nil {
					http.Error(w, err.Error(), http.StatusBadGateway)
					return
				}
				defer resp.Body.Close()
				w.WriteHeader(resp.StatusCode)
			})
			return mux
		},
		httpenv.WithUpstream("api.example.com", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		})),
	)
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		s.Egress().On("GET https://api.example.com").Respond(http.StatusTeapot, `{}`)
		s.App.GET("/ping").Expect().Status(http.StatusTeapot)

		s.Egress().Calls("GET /").Count(1)
		s.Egress().Calls("* /*").Count(1)
		s.HTTPUpstream("api.example.com").Calls("GET https://api.example.com").Count(1)
	})
}

func TestHTTPCallSet_EmptyWithoutOutboundCalls(t *testing.T) {
	env := newCallerEnv(t,
		httpenv.WithUpstream("api.payments.example", chargesStub()),
	)

	env.Run(t, func(s *httpenv.Session) {
		s.App.GET("/noop").Expect().Status(http.StatusOK)

		up := s.HTTPUpstream("api.payments.example")
		up.Calls("POST /v1/charges").None()
		if got := up.Calls("* /*").Len(); got != 0 {
			t.Errorf("Len: got %d, want 0", got)
		}
	})
}

func TestEgress_SubTestSeesOnlyOwnCalls(t *testing.T) {
	// Sub-tests share the egress state with a mark, not with a new copy of
	// the state. The application got its client in the factory, so a new
	// recorder for a sub-test does not see the calls of the application.
	env := newCallerEnv(t,
		httpenv.WithUpstream("api.payments.example", chargesStub()),
	)

	env.Run(t, func(s *httpenv.Session) {
		s.App.POST("/charge").Expect().Status(http.StatusOK)
		s.HTTPUpstream("api.payments.example").Calls("POST /v1/charges").Count(1)

		s.Run("child sees only its own calls", func(_ *testing.T, s *httpenv.Session) {
			s.HTTPUpstream("api.payments.example").Calls("POST /v1/charges").None()

			s.App.POST("/charge").Expect().Status(http.StatusOK)

			s.HTTPUpstream("api.payments.example").Calls("POST /v1/charges").Count(1)
		})

		s.Run("sibling is unaffected", func(_ *testing.T, s *httpenv.Session) {
			s.HTTPUpstream("api.payments.example").Calls("POST /v1/charges").None()
		})

		s.HTTPUpstream("api.payments.example").Calls("POST /v1/charges").Count(2)
	})
}

func TestEgress_CallsNotVisibleToParallelSibling(t *testing.T) {
	// Parallel sibling sub-tests do not see the calls of each other. The parent
	// sees the calls of all its sub-tests.
	env := newCallerEnv(t, httpenv.WithUpstream(callerTargetHost, chargesStub()))
	env.Run(t, func(s *httpenv.Session) {
		s.Run("group", func(_ *testing.T, s *httpenv.Session) {
			called := make(chan struct{})
			checked := make(chan struct{})
			s.Run("calls", func(t *testing.T, s *httpenv.Session) {
				t.Parallel()
				s.App.POST("/charge").Expect()
				s.HTTPUpstream(callerTargetHost).Calls("POST /v1/charges").Count(1)
				close(called)
				<-checked
			})
			s.Run("sibling", func(t *testing.T, s *httpenv.Session) {
				t.Parallel()
				defer close(checked)
				<-called
				s.HTTPUpstream(callerTargetHost).Calls("POST /v1/charges").None()
			})
		})
		// The parallel sub-tests end with the group. The parent sees their call.
		s.HTTPUpstream(callerTargetHost).Calls("POST /v1/charges").Count(1)
	})
}

func TestEgress_RuleNotVisibleToParallelSibling(t *testing.T) {
	// A rule that a parallel sub-test adds does not answer the requests of its
	// sibling.
	env := newCallerEnv(t, httpenv.WithUpstream(callerTargetHost, chargesStub()))
	env.Run(t, func(s *httpenv.Session) {
		ruleAdded := make(chan struct{})
		siblingDone := make(chan struct{})
		s.Run("adds rule", func(t *testing.T, s *httpenv.Session) {
			t.Parallel()
			s.Egress().On("POST /v1/charges").Respond(http.StatusTeapot, `{}`)
			close(ruleAdded)
			<-siblingDone
		})
		s.Run("sibling without rule", func(t *testing.T, s *httpenv.Session) {
			t.Parallel()
			defer close(siblingDone)
			<-ruleAdded
			if got := s.App.POST("/charge").Expect().Response.Raw.StatusCode; got != http.StatusOK {
				t.Errorf("sibling got status %d, want 200 from its upstream", got)
			}
		})
	})
}

func TestEgress_FakeClockAdvancesAfterCallInBubble(t *testing.T) {
	// A call to the real network stops the fake clock, so dokime serves
	// upstreams on an in-process network.
	env := newCallerEnv(t,
		httpenv.WithUpstream("api.payments.example", chargesStub()),
	)

	env.RunInBubble(t, func(s *httpenv.Session) {
		s.App.POST("/charge").Expect().Status(http.StatusOK)
		s.HTTPUpstream("api.payments.example").Calls("POST /v1/charges").Count(1)

		start := time.Now()
		s.Advance(time.Hour)
		if elapsed := time.Since(start); elapsed != time.Hour {
			t.Errorf("fake clock advanced %s, want 1h", elapsed)
		}

		s.App.POST("/charge").Expect().Status(http.StatusOK)
		s.HTTPUpstream("api.payments.example").Calls("POST /v1/charges").Count(2)
	})
}

func TestHTTPCallSet_FailureShowsExchangeOnce(t *testing.T) {
	for _, tc := range []struct {
		name    string
		assert  func(s *httpenv.Session)
		want    []string
		notWant []string
	}{
		{
			name: "upstream count",
			assert: func(s *httpenv.Session) {
				s.HTTPUpstream("api.payments.example").Calls("POST /v1/charges").Count(2)
			},
			want: []string{"api.payments.example.Calls(POST /v1/charges): Count(2): assert: ", "Idempotency-Key: key-1"},
		},
		{
			name:   "egress count",
			assert: func(s *httpenv.Session) { s.Egress().Calls("POST /v1/charges").Count(2) },
			want:   []string{"egress.Calls(POST /v1/charges): Count(2): assert: ", "Idempotency-Key: key-1"},
		},
		{
			name:   "at least",
			assert: func(s *httpenv.Session) { s.Egress().Calls("POST").AtLeast(2) },
			want:   []string{"egress.Calls(POST): AtLeast(2): assert: ", "Idempotency-Key: key-1"},
		},
		{
			name:   "at most",
			assert: func(s *httpenv.Session) { s.Egress().Calls("*").AtMost(0) },
			want:   []string{"egress.Calls(*): AtMost(0): assert: ", "Idempotency-Key: key-1"},
		},
		{
			name: "call assertion stops the set",
			assert: func(s *httpenv.Session) {
				calls := s.HTTPUpstream("api.payments.example").Calls("POST /v1/charges")
				calls.Last().Status(http.StatusTeapot).Header("X-Missing", "1")
				calls.Count(7)
			},
			want:    []string{"Calls(POST /v1/charges): At(0).Status(418): assert: expected 418, got 200"},
			notWant: []string{"X-Missing", "Count(7)"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newCallerEnv(t, httpenv.WithUpstream("api.payments.example", chargesStub()))
			failed, out := dokimetest.FailedOutput(func(t *testing.T) {
				env.Run(t, func(s *httpenv.Session) {
					s.App.POST("/charge").Expect().Status(http.StatusOK)
					tc.assert(s)
				})
			})
			if !failed {
				t.Fatal("expected the assertion to fail")
			}
			checkSetFailureOutput(t, out, tc.want, tc.notWant)
			if n := strings.Count(out, "--- failed exchange ---"); n != 1 {
				t.Errorf("output shows the exchange %d times, want 1:\n%s", n, out)
			}
		})
	}
}

// checkSetFailureOutput checks that out contains each string of want and no
// string of notWant.
func checkSetFailureOutput(t *testing.T, out string, want, notWant []string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(out, w) {
			t.Errorf("output does not contain %q:\n%s", w, out)
		}
	}
	for _, nw := range notWant {
		if strings.Contains(out, nw) {
			t.Errorf("an assertion ran after the set failed, output contains %q:\n%s", nw, out)
		}
	}
}

func TestWithFailureRenderer_AppliesToCallAssertions(t *testing.T) {
	const marker = "CUSTOM-EGRESS-RENDERER"

	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		env := newCallerEnv(t,
			httpenv.WithUpstream("api.payments.example", chargesStub()),
			httpenv.WithFailureRenderer(httpenv.FailureRendererFunc(
				func(_ httpenv.Request, _ *httpenv.Response) string { return "\n" + marker },
			)),
		)
		env.Run(t, func(s *httpenv.Session) {
			s.App.POST("/charge").Expect().Status(http.StatusOK)
			s.HTTPUpstream("api.payments.example").Calls("POST /v1/charges").Count(99)
		})
	})

	if !failed {
		t.Fatal("expected the call assertion to fail")
	}
	if !strings.Contains(out, marker) {
		t.Errorf("call assertion failure did not use the custom renderer; got:\n%s", out)
	}
}

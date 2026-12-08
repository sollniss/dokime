package httpenv_test

import (
	"io"
	"net/http"
	"strings"
	"testing"

	dokime "github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
)

// headerStampTransport adds a header to the request and records the status of
// the response.
type headerStampTransport struct {
	base   http.RoundTripper
	key    string
	value  string
	status *int
}

func (t headerStampTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r.Header.Set(t.key, t.value)
	res, err := t.base.RoundTrip(r)
	if err == nil && t.status != nil {
		*t.status = res.StatusCode
	}
	return res, err
}

func TestWithTransportWrapper_SeesRequestAndResponse(t *testing.T) {
	for _, mode := range []struct {
		name   string
		bubble bool
	}{
		{name: "Run"},
		{name: "RunInBubble", bubble: true},
	} {
		t.Run(mode.name, func(t *testing.T) {
			var gotHeader string
			mux := http.NewServeMux()
			mux.HandleFunc("GET /ping", func(w http.ResponseWriter, r *http.Request) {
				gotHeader = r.Header.Get("X-Wrapped")
				w.WriteHeader(http.StatusTeapot)
			})

			var status int
			env, err := httpenv.New(
				func(*testing.T, *dokime.FactoryContext) http.Handler { return mux },
				httpenv.WithTransportWrapper(func(base http.RoundTripper) http.RoundTripper {
					return headerStampTransport{base: base, key: "X-Wrapped", value: "yes", status: &status}
				}),
			)
			if err != nil {
				t.Fatal(err)
			}
			run := env.Run
			if mode.bubble {
				run = env.RunInBubble
			}
			run(t, func(s *httpenv.Session) {
				s.App.GET("/ping").Expect().Status(http.StatusTeapot)
			})

			if gotHeader != "yes" {
				t.Errorf("handler saw X-Wrapped=%q, want %q", gotHeader, "yes")
			}
			if status != http.StatusTeapot {
				t.Errorf("wrapper saw status %d, want %d", status, http.StatusTeapot)
			}
		})
	}
}

// orderTransport appends its string to a shared slice when the request goes
// through it.
type orderTransport struct {
	base  http.RoundTripper
	tag   string
	order *[]string
}

func (t orderTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	*t.order = append(*t.order, t.tag)
	return t.base.RoundTrip(r)
}

func TestWithTransportWrapper_FirstRegisteredIsOutermost(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ping", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	var order []string
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return mux },
		httpenv.WithTransportWrapper(func(base http.RoundTripper) http.RoundTripper {
			return orderTransport{base: base, tag: "first", order: &order}
		}),
		httpenv.WithTransportWrapper(func(base http.RoundTripper) http.RoundTripper {
			return orderTransport{base: base, tag: "second", order: &order}
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *httpenv.Session) {
		s.App.GET("/ping").Expect().Status(http.StatusOK)
	})

	if len(order) != 2 || order[0] != "first" || order[1] != "second" {
		t.Errorf("request passed wrappers in order %v, want [first second]", order)
	}
}

func TestWithTransportWrapper_NilIsRejected(t *testing.T) {
	_, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
		httpenv.WithTransportWrapper(nil),
	)
	if err == nil {
		t.Fatal("expected httpenv.New to reject a nil transport wrapper")
	}
}

func TestHooks_ApplyToRawClientRequests(t *testing.T) {
	// Hooks must also run for requests that external libraries such as
	// httpexpect send through the client.
	var gotAuth string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ping", func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.Write([]byte(`{"ok":true}`))
	})

	var afterBody string
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return mux },
		httpenv.WithBeforeRequest(func(_ *httpenv.Session, r *http.Request) {
			r.Header.Set("Authorization", "Bearer hook-token")
		}),
		httpenv.WithAfterRequest(func(_ *httpenv.Session, _ *http.Request, resp *httpenv.Response) {
			afterBody = resp.String()
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *httpenv.Session) {
		res, doErr := s.App.Client().Get(s.App.BaseURL() + "/ping")
		if doErr != nil {
			t.Fatal(doErr)
		}
		defer res.Body.Close()
		body, readErr := io.ReadAll(res.Body)
		if readErr != nil {
			t.Fatal(readErr)
		}
		// The WithAfterRequest hook read the body to buffer it. But the caller
		// still gets the full body.
		if string(body) != `{"ok":true}` {
			t.Errorf("raw client read body %q, want %q", body, `{"ok":true}`)
		}
	})

	if gotAuth != "Bearer hook-token" {
		t.Errorf("handler saw Authorization=%q, want the hook-set token", gotAuth)
	}
	if afterBody != `{"ok":true}` {
		t.Errorf("WithAfterRequest hook saw body %q, want %q", afterBody, `{"ok":true}`)
	}
}

func TestContextWithoutHooks_SkipsTransportHooks(t *testing.T) {
	// With ContextWithoutHooks, a WithAfterRequest hook does not buffer a stream
	// response.
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ping", func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte("pong"))
	})

	var beforeCalls, afterCalls int
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return mux },
		httpenv.WithBeforeRequest(func(*httpenv.Session, *http.Request) { beforeCalls++ }),
		httpenv.WithAfterRequest(func(*httpenv.Session, *http.Request, *httpenv.Response) { afterCalls++ }),
	)
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *httpenv.Session) {
		req, reqErr := http.NewRequestWithContext(
			httpenv.ContextWithoutHooks(s.Context()), http.MethodGet, s.App.BaseURL()+"/ping", nil)
		if reqErr != nil {
			t.Fatal(reqErr)
		}
		res, doErr := s.App.Client().Do(req)
		if doErr != nil {
			t.Fatal(doErr)
		}
		defer res.Body.Close()
		body, _ := io.ReadAll(res.Body)
		if string(body) != "pong" {
			t.Errorf("read body %q, want %q", body, "pong")
		}
	})

	if beforeCalls != 0 || afterCalls != 0 {
		t.Errorf("hooks ran %d/%d times for a ContextWithoutHooks request, want 0/0", beforeCalls, afterCalls)
	}
}

// headerSpyTransport records the session header that a transport wrapper
// sees.
type headerSpyTransport struct {
	base http.RoundTripper
	seen *string
}

func (t headerSpyTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	*t.seen = r.Header.Get("Dokime-Session")
	return t.base.RoundTrip(r)
}

func TestSessionHeader_StaysHidden(t *testing.T) {
	// dokime adds the session header below the hooks and the transport
	// wrappers, so neither can see it.
	for _, tc := range []struct {
		name string
		spy  func(saw *string) dokime.EnvironmentOption
	}{
		{
			name: "hook",
			spy: func(saw *string) dokime.EnvironmentOption {
				return httpenv.WithBeforeRequest(func(_ *httpenv.Session, r *http.Request) {
					*saw = r.Header.Get("Dokime-Session")
				})
			},
		},
		{
			name: "transport wrapper",
			spy: func(saw *string) dokime.EnvironmentOption {
				return httpenv.WithTransportWrapper(func(base http.RoundTripper) http.RoundTripper {
					return headerSpyTransport{base: base, seen: saw}
				})
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			saw := "unset"
			mux := http.NewServeMux()
			mux.HandleFunc("GET /ping", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
			})
			env, err := httpenv.New(func(*testing.T, *dokime.FactoryContext) http.Handler { return mux }, tc.spy(&saw))
			if err != nil {
				t.Fatal(err)
			}
			env.Run(t, func(s *httpenv.Session) {
				s.App.GET("/ping").Expect().Status(http.StatusOK)
			})
			if saw != "" {
				t.Errorf("%s saw the session header: %q", tc.name, saw)
			}
		})
	}

	t.Run("failure output", func(t *testing.T) {
		_, out := dokimetest.FailedOutput(func(t *testing.T) {
			httpenv.Run(t, http.NotFoundHandler(), func(s *httpenv.Session) {
				s.App.GET("/missing").Expect().Status(http.StatusOK)
			})
		})
		if !strings.Contains(out, "GET /missing") {
			t.Fatalf("expected the failure output to describe the request:\n%s", out)
		}
		if strings.Contains(out, "Dokime-Session") {
			t.Errorf("the failure output shows the session header:\n%s", out)
		}
	})
}

func TestAppClient_ResponseHasRequestOfCaller(t *testing.T) {
	handler := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	for _, opts := range [][]dokime.EnvironmentOption{nil, {httpenv.WithoutSessionHeader()}} {
		env, err := httpenv.New(func(*testing.T, *dokime.FactoryContext) http.Handler { return handler }, opts...)
		if err != nil {
			t.Fatal(err)
		}
		env.Run(t, func(s *httpenv.Session) {
			req, _ := http.NewRequestWithContext(s.Context(), http.MethodGet, s.App.BaseURL()+"/x", nil)
			res, doErr := s.App.Client().Do(req)
			if doErr != nil {
				t.Fatal(doErr)
			}
			_ = res.Body.Close()
			if res.Request != req {
				t.Errorf("res.Request is not the request of the caller, header: %v", res.Request.Header)
			}
		})
	}
}

package httpenv_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
)

func TestNewApp_HooksApplyOnlyToOwnApp(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(r.Header.Get("X-Source")))
	})

	type mySession struct {
		dokime.SessionBase[*mySession]

		API, Admin httpenv.App
	}
	hookCalls := 0
	var hookSaw string
	env, err := dokime.NewCustomEnvironment(
		func(_ *testing.T, s *dokime.FactoryContext) *mySession {
			api := httpenv.NewApp(
				s, h,
				httpenv.WithBeforeRequest(func(_ *httpenv.Session, r *http.Request) {
					hookCalls++
					hookSaw = r.Header.Get("X-Source")
					r.Header.Set("X-Source", "api-hook")
				}),
			)
			return &mySession{API: api, Admin: httpenv.NewApp(s, h)}
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *mySession) {
		if got := s.Admin.GET("/").Header("X-Source", "test").Expect().Status(http.StatusOK).String(); got != "test" {
			t.Errorf("the Admin app sent X-Source %q, want test", got)
		}
		if hookCalls != 0 {
			t.Errorf("the hook of the API app ran %d times for the Admin app", hookCalls)
		}

		if got := s.API.GET("/").Header("X-Source", "test").Expect().Status(http.StatusOK).String(); got != "api-hook" {
			t.Errorf("the API app sent X-Source %q, want the value of the hook", got)
		}
		if hookCalls != 1 || hookSaw != "test" {
			t.Errorf("the hook ran %d times and saw %q, want 1 time and test", hookCalls, hookSaw)
		}
	})
}

func TestNewApp_AppsInStructBindToSubTest(t *testing.T) {
	type compositeApp struct {
		API   httpenv.App
		Admin httpenv.App
	}
	apiMux := http.NewServeMux()
	apiMux.HandleFunc("GET /api", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("api"))
	})
	adminMux := http.NewServeMux()
	adminMux.HandleFunc("GET /admin", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("admin"))
	})

	type mySession struct {
		dokime.SessionBase[*mySession]

		// App is a struct of apps that the session holds by value. The
		// automatic bind finds both apps and binds them to each sub-test.
		App compositeApp
	}
	env, err := dokime.NewCustomEnvironment(
		func(_ *testing.T, s *dokime.FactoryContext) *mySession {
			return &mySession{App: compositeApp{
				API:   httpenv.NewApp(s, apiMux),
				Admin: httpenv.NewApp(s, adminMux),
			}}
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *mySession) {
		ran := false
		s.Run("child", func(t *testing.T, child *mySession) {
			ran = true
			// The bound apps still send their requests to their own handlers.
			if got := child.App.API.GET("/api").Expect().Status(http.StatusOK).String(); got != "api" {
				t.Errorf("API app in the sub-test got %q", got)
			}
			if got := child.App.Admin.GET("/admin").Expect().Status(http.StatusOK).String(); got != "admin" {
				t.Errorf("Admin app in the sub-test got %q", got)
			}
		})
		if !ran {
			t.Error("the sub-test did not run")
		}
	})
}

// recordingOption records the length of the option slice that each step saw,
// and the status code of the response.
type recordingOption struct {
	httpenv.BaseSendOption

	reqOpts  int
	respOpts int
	gotResp  int
}

func (o *recordingOption) InterceptSend(_ *testing.T, c *httpenv.SendContext) httpenv.SendSteps {
	o.reqOpts = len(c.Options())
	return httpenv.SendSteps{
		OnComplete: func(_ *testing.T, resp *httpenv.Response) {
			o.respOpts = len(c.Options())
			o.gotResp = resp.Raw.StatusCode
		},
	}
}

func TestSendOption_InterceptorsSeeMergedOptions(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ping", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	})

	deflt := &recordingOption{}
	perCall := &recordingOption{}

	// WithDefaultSendOptions reaches the app of a custom session through
	// AppOptionFunc.Apply, so dokime puts the default option before the
	// options of the call.
	type mySession struct {
		dokime.SessionBase[*mySession]

		App httpenv.App
	}
	env, err := dokime.NewCustomEnvironment(
		func(_ *testing.T, s *dokime.FactoryContext) *mySession {
			return &mySession{App: httpenv.NewApp(s, mux)}
		},
		httpenv.WithDefaultSendOptions(deflt),
	)
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *mySession) {
		s.App.GET("/ping").Expect(perCall)
	})

	// Both interceptors run. Each sees 1 slice with the default option and the
	// option of the call.
	if deflt.reqOpts != 2 || deflt.respOpts != 2 {
		t.Errorf("default option saw opts req=%d resp=%d, want 2/2", deflt.reqOpts, deflt.respOpts)
	}
	if perCall.reqOpts != 2 || perCall.respOpts != 2 {
		t.Errorf("per-call option saw opts req=%d resp=%d, want 2/2", perCall.reqOpts, perCall.respOpts)
	}
	if perCall.gotResp != http.StatusTeapot {
		t.Errorf("OnComplete step saw status %d, want %d", perCall.gotResp, http.StatusTeapot)
	}
}

func TestRun_NilHandlerGivesZeroApp(t *testing.T) {
	httpenv.Run(t, nil, func(s *httpenv.Session) {
		if s.App.Handler() != nil {
			t.Error("expected the zero App when handler is nil")
		}
		defer func() {
			if r := recover(); r == nil {
				t.Error("using the zero App must panic with an explanation")
			}
		}()
		s.App.GET("/")
	})
}

func TestHooks_RunInOrderAroundTest(t *testing.T) {
	var order []string
	add := func(step string) { order = append(order, step) }
	h := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})

	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return h },
		httpenv.WithBeforeRequest(func(*httpenv.Session, *http.Request) { add("beforeRequest1") }),
		httpenv.WithBeforeRequest(func(*httpenv.Session, *http.Request) { add("beforeRequest2") }),
		httpenv.WithAfterRequest(func(*httpenv.Session, *http.Request, *httpenv.Response) { add("afterRequest") }),
		dokime.WithBeforeEach(func(*httpenv.Session) { add("beforeEach1") }),
		dokime.WithBeforeEach(func(*httpenv.Session) { add("beforeEach2") }),
		dokime.WithAfterEach(func(*httpenv.Session) { add("afterEach") }),
	)
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		add("test-start")
		s.App.GET("/test").Expect().Status(http.StatusOK)
		add("test-end")
	})

	want := []string{
		"beforeEach1", "beforeEach2", "test-start",
		"beforeRequest1", "beforeRequest2", "afterRequest",
		"test-end", "afterEach",
	}
	if !slices.Equal(order, want) {
		t.Errorf("order = %v, want %v", order, want)
	}
}

func TestHooks_RequestFromHookSkipsHooks(t *testing.T) {
	cases := []struct {
		name string
		send func(t *testing.T, s *httpenv.Session)
	}{
		{"send", func(_ *testing.T, s *httpenv.Session) {
			s.App.GET("/test").Expect().Status(http.StatusOK)
		}},
		{"raw client", func(t *testing.T, s *httpenv.Session) {
			res, err := s.App.Client().Get(s.App.BaseURL() + "/test")
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var handlerCalls, beforeCalls, afterCalls int
			h := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { handlerCalls++ })
			// Each hook sends a request through the App of its session. This
			// request must not run the hooks again.
			env, err := httpenv.New(
				func(*testing.T, *dokime.FactoryContext) http.Handler { return h },
				httpenv.WithBeforeRequest(func(s *httpenv.Session, _ *http.Request) {
					beforeCalls++
					s.App.GET("/test").Expect().Status(http.StatusOK)
				}),
				httpenv.WithAfterRequest(func(s *httpenv.Session, _ *http.Request, _ *httpenv.Response) {
					afterCalls++
					s.App.GET("/test").Expect().Status(http.StatusOK)
				}),
			)
			if err != nil {
				t.Fatal(err)
			}

			env.Run(t, func(s *httpenv.Session) { c.send(t, s) })

			// 1 request from the test and 1 send from each hook.
			if handlerCalls != 3 || beforeCalls != 1 || afterCalls != 1 {
				t.Errorf("handler calls = %d, WithBeforeRequest calls = %d, WithAfterRequest calls = %d, want 3, 1, 1",
					handlerCalls, beforeCalls, afterCalls)
			}
		})
	}
}

func TestWithAfterRequest_ReceivesResponse(t *testing.T) {
	var gotStatus int
	mux := http.NewServeMux()
	mux.HandleFunc("GET /test", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
	})

	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return mux },
		httpenv.WithAfterRequest(func(_ *httpenv.Session, _ *http.Request, resp *httpenv.Response) {
			gotStatus = resp.Raw.StatusCode
		}),
	)
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		s.App.GET("/test").Expect()
	})

	if gotStatus != http.StatusCreated {
		t.Errorf("expected 201, got %d", gotStatus)
	}
}

func TestWithBeforeRequest_SeesValuesFromBeforeEach(t *testing.T) {
	var gotAuth string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /test", func(_ http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
	})

	token := dokime.NewKey[string](nil)
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return mux },
		httpenv.WithBeforeRequest(func(s *httpenv.Session, r *http.Request) {
			r.Header.Set("Authorization", "Bearer "+token.Get(s))
		}),
		dokime.WithBeforeEach(func(s *httpenv.Session) {
			token.Set(s, "from-before-each")
		}),
	)
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		s.App.GET("/test").Expect().Status(http.StatusOK)
	})

	if gotAuth != "Bearer from-before-each" {
		t.Errorf("expected 'Bearer from-before-each', got %q", gotAuth)
	}
}

func cookieHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /login", func(w http.ResponseWriter, _ *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "session", Value: "abc", Path: "/"})
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /me", func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie("session"); err == nil && c.Value == "abc" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	})
	return mux
}

func TestWithCookieJar_KeepsCookiesOfTest(t *testing.T) {
	jar := httpenv.WithCookieJar(nil)
	cases := []struct {
		name string
		run  func(t *testing.T, fn func(s *httpenv.Session))
		// When true, the test sends GET /me from a sub-test.
		inSub bool
		// The expected status of GET /me after the login.
		wantMe int
	}{
		{"no jar", func(t *testing.T, fn func(s *httpenv.Session)) {
			httpenv.Run(t, cookieHandler(), fn)
		}, false, http.StatusUnauthorized},
		{"same test", func(t *testing.T, fn func(s *httpenv.Session)) {
			httpenv.Run(t, cookieHandler(), fn, jar)
		}, false, http.StatusOK},
		{"sub-test", func(t *testing.T, fn func(s *httpenv.Session)) {
			httpenv.Run(t, cookieHandler(), fn, jar)
		}, true, http.StatusOK},
		{"bubble", func(t *testing.T, fn func(s *httpenv.Session)) {
			httpenv.RunInBubble(t, cookieHandler(), fn, jar)
		}, false, http.StatusOK},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			c.run(t, func(s *httpenv.Session) {
				s.App.POST("/login").Expect().Status(http.StatusNoContent)
				if !c.inSub {
					s.App.GET("/me").Expect().Status(c.wantMe)
					return
				}
				s.Run("child", func(_ *testing.T, s *httpenv.Session) {
					s.App.GET("/me").Expect().Status(c.wantMe)
				})
			})
		})
	}
}

func TestWithCookieJar_StartsEmptyInEachTest(t *testing.T) {
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return cookieHandler() },
		httpenv.WithCookieJar(nil),
	)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("first test logs in", func(t *testing.T) {
		env.Run(t, func(s *httpenv.Session) {
			s.App.POST("/login").Expect().Status(http.StatusNoContent)
			s.App.GET("/me").Expect().Status(http.StatusOK)
		})
	})

	t.Run("second test starts without cookies", func(t *testing.T) {
		env.Run(t, func(s *httpenv.Session) {
			s.App.GET("/me").Expect().Status(http.StatusUnauthorized)
		})
	})
}

func TestWithDetachedServerContext_HandlerContextOutlivesTest(t *testing.T) {
	cases := []struct {
		name string
		opts []dokime.EnvironmentOption
		// wait is how long the handler waits for the end of its context.
		wait time.Duration
		want string
	}{
		// The client never cancels the request, so only the end of the test
		// can stop the handler.
		{"default", nil, 2 * time.Second, "canceled"},
		// The shutdown of the server waits for the handler.
		{
			"detached",
			[]dokime.EnvironmentOption{httpenv.WithDetachedServerContext()},
			300 * time.Millisecond,
			"timeout",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			branch := make(chan string, 1)
			entered := make(chan struct{})
			h := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				close(entered)
				select {
				case <-r.Context().Done():
					branch <- "canceled"
				case <-time.After(c.wait):
					branch <- "timeout"
				}
			})
			_ = dokimetest.Failed(func(t *testing.T) {
				httpenv.Run(t, h, func(s *httpenv.Session) {
					go func() {
						req, _ := http.NewRequestWithContext(
							context.Background(), //nolint:usetesting // The request outlives the test.
							http.MethodGet, s.App.BaseURL()+"/", http.NoBody)
						resp, err := s.App.Client().Do(req)
						if err == nil {
							resp.Body.Close()
						}
					}()
					// Return while the handler still runs. Then the test ends.
					<-entered
				}, c.opts...)
			})

			select {
			case b := <-branch:
				if b != c.want {
					t.Errorf("handler observed %q, want %q", b, c.want)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("handler never finished")
			}
		})
	}
}

// headerOpt sets 1 request header, in place of an option that signs a request
// as 1 user.
type headerOpt struct {
	httpenv.BaseSendOption

	name, value string
}

func (o headerOpt) InterceptSend(_ *testing.T, c *httpenv.SendContext) httpenv.SendSteps {
	c.HTTPRequest().Header.Set(o.name, o.value)
	return httpenv.SendSteps{}
}

func TestApp_WithReturnsViewWithMoreDefaults(t *testing.T) {
	// The options of the view come after the defaults of the environment and
	// before the options of the call.
	mux := http.NewServeMux()
	mux.HandleFunc("GET /whoami", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(r.Header.Get("X-Actor")))
	})

	deflt := &recordingOption{}
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return mux },
		httpenv.WithDefaultSendOptions(deflt),
	)
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		whoami := func(app httpenv.App, opts ...httpenv.SendOption) string {
			t.Helper()
			return app.GET("/whoami").Expect(opts...).Status(http.StatusOK).String()
		}
		alice := s.App.With(headerOpt{name: "X-Actor", value: "alice"})
		bob := s.App.With(headerOpt{name: "X-Actor", value: "bob"})

		if got := whoami(alice); got != "alice" {
			t.Errorf("the alice view sent %q", got)
		}
		if got := whoami(bob); got != "bob" {
			t.Errorf("the bob view sent %q", got)
		}
		if got := whoami(s.App); got != "" {
			t.Errorf("the app itself sent %q, want no actor", got)
		}

		// The option of the call comes last, so it overrides the view.
		if got := whoami(alice, headerOpt{name: "X-Actor", value: "carol"}); got != "carol" {
			t.Errorf("the option of the call did not override the view: %q", got)
		}
		// The default of the environment, the option of the view, and the
		// option of the call reach the interceptor in 1 slice.
		if deflt.reqOpts != 3 {
			t.Errorf("default option saw %d opts, want 3", deflt.reqOpts)
		}

		s.Run("child", func(t *testing.T, s *httpenv.Session) {
			dave := s.App.With(headerOpt{name: "X-Actor", value: "dave"})
			if got := whoami(dave); got != "dave" {
				t.Errorf("the view in the sub-test sent %q", got)
			}
		})
	})
}

func TestNoRedirects_ReturnsRedirectResponse(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /old", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/new", http.StatusMovedPermanently)
	})
	mux.HandleFunc("GET /new", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("new")) })

	httpenv.Run(t, mux, func(s *httpenv.Session) {
		if got := s.App.GET("/old").Expect().Status(http.StatusOK).String(); got != "new" {
			t.Errorf("body = %q, want %q", got, "new")
		}
		s.App.GET("/old").Expect(httpenv.NoRedirects()).
			Status(http.StatusMovedPermanently).
			Header("Location", "/new")
		s.App.GET("/old").Stream(httpenv.NoRedirects()).
			Status(http.StatusMovedPermanently).
			Close()
	})

	// As a default option, NoRedirects applies to every send of the app.
	httpenv.Run(t, mux, func(s *httpenv.Session) {
		s.App.GET("/old").Expect().Status(http.StatusMovedPermanently)
	}, httpenv.WithDefaultSendOptions(httpenv.NoRedirects()))
}

type flagOpt struct {
	httpenv.BaseSendOption

	n int
}

func TestSendOptionOf_ReturnsLastOptionOfType(t *testing.T) {
	opts := []httpenv.SendOption{flagOpt{n: 1}, httpenv.NoRedirects(), flagOpt{n: 2}}
	if got, ok := httpenv.SendOptionOf[flagOpt](opts); !ok || got.n != 2 {
		t.Errorf("SendOptionOf = %+v, %v, want the last flagOpt", got, ok)
	}
	if _, ok := httpenv.SendOptionOf[*flagOpt](opts); ok {
		t.Error("SendOptionOf found an option of a type that the options do not have")
	}
	if _, ok := httpenv.SendOptionOf[flagOpt](nil); ok {
		t.Error("SendOptionOf found an option in nil options")
	}
}

// statefulOption keeps the path of each send in the closure of its OnComplete
// step. The step records whether it saw the path of its own send.
type statefulOption struct {
	httpenv.BaseSendOption

	mu    sync.Mutex
	paths []string // the paths of the OnComplete steps that saw their own send
	wrong []string // the paths of the OnComplete steps that saw another send
}

func (o *statefulOption) InterceptSend(_ *testing.T, c *httpenv.SendContext) httpenv.SendSteps {
	path := c.HTTPRequest().URL.Path
	return httpenv.SendSteps{
		OnComplete: func(_ *testing.T, resp *httpenv.Response) {
			o.mu.Lock()
			defer o.mu.Unlock()
			if resp.Raw.Request.URL.Path == path {
				o.paths = append(o.paths, path)
			} else {
				o.wrong = append(o.wrong, path)
			}
		},
	}
}

func TestSendSteps_KeepStateOfTheirSend(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	opt := &statefulOption{}
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return mux },
		httpenv.WithDefaultSendOptions(opt),
	)
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *httpenv.Session) {
		s.App.GET("/a").Expect().Status(http.StatusOK)
		s.App.GET("/b").Expect().Status(http.StatusOK)
		s.Concurrent(8, func(_ dokime.TestingT, s *httpenv.Session, i int) int {
			return s.App.GET(fmt.Sprintf("/w%d", i)).Expect().Response.Raw.StatusCode
		})
	})

	if len(opt.wrong) > 0 {
		t.Errorf("OnComplete steps of %q saw another send", opt.wrong)
	}
	slices.Sort(opt.paths)
	want := []string{"/a", "/b", "/w0", "/w1", "/w2", "/w3", "/w4", "/w5", "/w6", "/w7"}
	if !slices.Equal(opt.paths, want) {
		t.Errorf("OnComplete steps ran for %q, want %q", opt.paths, want)
	}
}

// phaseOption records the order of its InterceptSend call and its steps.
type phaseOption struct {
	httpenv.BaseSendOption

	tag   string
	order *[]string
}

func (o *phaseOption) InterceptSend(_ *testing.T, _ *httpenv.SendContext) httpenv.SendSteps {
	*o.order = append(*o.order, "req:"+o.tag)
	return httpenv.SendSteps{
		OnHeaders: func(*testing.T, *httpenv.Response) {
			*o.order = append(*o.order, "head:"+o.tag)
		},
		OnComplete: func(*testing.T, *httpenv.Response) {
			*o.order = append(*o.order, "resp:"+o.tag)
		},
	}
}

func TestSendSteps_RunInReverseOrder(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ping", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	var order []string
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return mux },
		httpenv.WithDefaultSendOptions(
			&phaseOption{tag: "outer", order: &order},
			&phaseOption{tag: "inner", order: &order},
		),
	)
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *httpenv.Session) {
		s.App.GET("/ping").Expect().Status(http.StatusOK)
	})

	want := []string{"req:outer", "req:inner", "head:inner", "head:outer", "resp:inner", "resp:outer"}
	if !slices.Equal(order, want) {
		t.Errorf("phases %v, want %v", order, want)
	}
}

func TestApp_HandlerPanicFailsTest(t *testing.T) {
	panicky := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") })
	forEachMode(t, panicky, nil, func(t *testing.T, run runFunc) {
		failed, out := dokimetest.FailedOutput(func(t *testing.T) {
			run(t, func(s *httpenv.Session) {
				s.App.GET("/").Expect()
			})
		})
		if !failed {
			t.Fatal("a panic in the handler must fail the test")
		}
		if !strings.Contains(out, "httptest: panic in server handler: boom") {
			t.Errorf("output does not report the panic:\n%s", out)
		}
	})
}

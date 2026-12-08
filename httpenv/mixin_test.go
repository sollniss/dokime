package httpenv_test

import (
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
)

// TokenExt is a request-builder mixin for these tests.
type TokenExt[Self httpenv.RequestMixin] struct {
	*httpenv.RequestMixinBase[Self]
}

func (e *TokenExt[Self]) WithToken(token string) Self {
	e.Request = e.Request.Header("X-Token", token)
	return e.Owner
}

// BodyExt is a response-assertion mixin for these tests.
type BodyExt[Self httpenv.ResponseMixin] struct {
	*httpenv.ResponseBase[Self]
}

func (e *BodyExt[Self]) BodyEq(want string) Self {
	e.Response.T.Helper()
	ch := e.Chain.Derive("BodyEq")
	if ch.Failed() {
		return e.Owner
	}
	if got := string(e.Response.Body); got != want {
		ch.Failf("assert", "expected body %q, got %q", want, got)
	}
	return e.Owner
}

// SessionExt is a request-builder mixin that reads the session.
type SessionExt[Self httpenv.RequestMixin] struct {
	*httpenv.RequestMixinBase[Self]
}

func (e *SessionExt[Self]) WithTestName() Self {
	e.Request = e.Request.Header("X-Token", dokime.CoreOf(e.Session()).T().Name())
	return e.Owner
}

type tReq struct {
	httpenv.RequestBase[*tReq, *tResp]
	TokenExt[*tReq]
	SessionExt[*tReq]
}

type tResp struct {
	httpenv.ResponseBase[*tResp]
	BodyExt[*tResp]
}

type tSession struct {
	dokime.SessionBase[*tSession]

	App httpenv.AppOf[*tReq, *tResp]
}

// typedHandler writes the X-Token header of a GET request, or the body of a
// POST request, into the response body.
func typedHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /echo", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(r.Header.Get("X-Token")))
	})
	mux.HandleFunc("POST /users", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.WriteHeader(http.StatusCreated)
		w.Write(body)
	})
	return mux
}

func newEnvironmentOf(t *testing.T) *dokime.EnvironmentOf[*tSession] {
	t.Helper()
	env, err := dokime.NewCustomEnvironment(
		func(_ *testing.T, s *dokime.FactoryContext) *tSession {
			return &tSession{App: httpenv.NewAppOf[*tReq, *tResp](s, typedHandler())}
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestAppOf_MethodsChainInAnyOrder(t *testing.T) {
	newEnvironmentOf(t).Run(t, func(s *tSession) {
		s.App.GET("/echo").
			WithToken("abc").       // The request mixin returns *tReq.
			Header("X-Extra", "1"). // The base builder returns *tReq.
			Expect().               // Expect returns *tResp.
			Status(http.StatusOK).  // The base assertion returns *tResp.
			BodyEq("abc")           // The response mixin returns *tResp.

		s.App.GET("/echo").
			Header("X-Extra", "1"). // First the base builder.
			WithToken("xyz").       // Then the request mixin.
			Expect().
			BodyEq("xyz").        // First the response mixin.
			Status(http.StatusOK) // Then the base assertion.

		s.App.GET("/echo").WithName("echo-call").WithToken("named").Expect().BodyEq("named")

		s.App.POST("/users").
			WithToken("ignored"). // The handler writes the body, not the token.
			RawBody([]byte("payload")).
			Expect().
			Status(http.StatusCreated).
			BodyEq("payload")
	})
}

func TestAppOf_EachCallStartsWithEmptyRequest(t *testing.T) {
	newEnvironmentOf(t).Run(t, func(s *tSession) {
		s.App.GET("/echo").WithToken("first").Expect().BodyEq("first")
		// This call has no token. The state of the earlier builder must not
		// go into the new builder.
		s.App.GET("/echo").Expect().Status(http.StatusOK).BodyEq("")
	})
}

func TestAppOf_MixinsReportToSubTest(t *testing.T) {
	var child *testing.T
	failed := dokimetest.Failed(func(t *testing.T) {
		newEnvironmentOf(t).Run(t, func(s *tSession) {
			s.Run("child", func(ct *testing.T, s *tSession) {
				child = ct
				s.App.GET("/echo").WithToken("child").Expect().BodyEq("child")
				// This assertion fails. It must fail the sub-test, not only
				// its parent.
				s.App.GET("/echo").WithToken("child").Expect().BodyEq("other")
			})
		})
	})
	if !failed || child == nil || !child.Failed() {
		t.Errorf("failed = %v, sub-test failed = %v, want both true", failed, child != nil && child.Failed())
	}
}

func TestRequestMixinBase_SessionIsSessionOfSender(t *testing.T) {
	newEnvironmentOf(t).Run(t, func(s *tSession) {
		s.App.GET("/echo").WithTestName().Expect().BodyEq(t.Name())

		s.Run("child", func(ct *testing.T, s *tSession) {
			s.App.GET("/echo").WithTestName().Expect().BodyEq(ct.Name())
		})

		names := s.Concurrent(2, func(_ dokime.TestingT, w *tSession, _ int) string {
			return w.App.GET("/echo").WithTestName().Expect().String()
		})
		for i, name := range names {
			if name != t.Name() {
				t.Errorf("worker %d: session of test %q, want %q", i, name, t.Name())
			}
		}
	})
}

func TestAppOf_SendReturnsMixinBuilder(t *testing.T) {
	newEnvironmentOf(t).Run(t, func(s *tSession) {
		req := s.App.Request().GET("/echo").Header("X-Extra", "1")

		s.App.Send(req).WithToken("tpl-token").Expect().
			Status(http.StatusOK).
			BodyEq("tpl-token")
	})
}

// withCore runs the given function inside an environment that is open, so the
// Core is valid for the app that the function creates.
func withCore(t *testing.T, fn func(s *dokime.Core)) {
	t.Helper()
	type fsSession struct{ dokime.SessionBase[*fsSession] }
	env, err := dokime.NewCustomEnvironment(func(*testing.T, *dokime.FactoryContext) *fsSession {
		return &fsSession{}
	})
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *fsSession) { fn(dokime.CoreOf(s)) })
}

type unexpResp struct {
	httpenv.ResponseBase[*unexpResp]

	count int    //nolint:unused // This unexported field is not an extension field.
	note  string //nolint:unused // This unexported field is not an extension field.
}

type unexpReq struct {
	httpenv.RequestBase[*unexpReq, *unexpResp]

	scratch int //nolint:unused // This unexported field is not an extension field.
}

func TestNewAppOf_AcceptsUnexportedPlainFields(t *testing.T) {
	withCore(t, func(s *dokime.Core) {
		app := httpenv.NewAppOf[*unexpReq, *unexpResp](s, http.NewServeMux())
		if app.Handler() == nil {
			t.Fatal("expected a built app")
		}
	})
}

// unexportedExt has an unexported name, so dokime cannot set an embedded
// field of this type.
type unexportedExt[Self httpenv.ResponseMixin] struct {
	*httpenv.ResponseBase[Self]
}

type valueExtResp struct {
	httpenv.ResponseBase[*valueExtResp]
	unexportedExt[*valueExtResp] // An embedded value with an unexported type name.
}

type ptrExtResp struct {
	httpenv.ResponseBase[*ptrExtResp]
	*unexportedExt[*ptrExtResp] // An embedded pointer with an unexported type name.
}

func TestNewAppOf_UnexportedExtensionPanicsWithHint(t *testing.T) {
	cases := []struct {
		name  string
		build func(s *dokime.Core)
	}{
		{"value embed", func(s *dokime.Core) {
			httpenv.NewAppOf[*httpenv.DefaultRequest[*valueExtResp], *valueExtResp](s, http.NewServeMux())
		}},
		{"pointer embed", func(s *dokime.Core) {
			httpenv.NewAppOf[*httpenv.DefaultRequest[*ptrExtResp], *ptrExtResp](s, http.NewServeMux())
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			withCore(t, func(s *dokime.Core) {
				assertActionablePanic(t, func() { c.build(s) })
			})
		})
	}
}

func TestNewOf_UnexportedExtensionReturnsError(t *testing.T) {
	factory := func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() }
	for name, newEnv := range map[string]func() error{
		"NewOf": func() error {
			_, err := httpenv.NewOf[*httpenv.DefaultRequest[*valueExtResp], *valueExtResp](factory)
			return err
		},
		"NewWithResponse": func() error {
			_, err := httpenv.NewWithResponse[*ptrExtResp](factory)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			if err := newEnv(); err == nil || !strings.Contains(err.Error(), "must be exported") {
				t.Fatalf("err = %v, want the error of the unexported mixin", err)
			}
		})
	}
}

func assertActionablePanic(t *testing.T, fn func()) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("expected a panic, got none")
		}
		msg, ok := r.(string)
		if !ok {
			t.Fatalf("expected a string panic message, got %T: %v", r, r)
		}
		if !strings.Contains(msg, "must be exported") {
			t.Fatalf("panic message is not the actionable one:\n%s", msg)
		}
		// The panic must not come from reflect.Value.
		if strings.Contains(msg, "reflect.Value.Interface") || strings.Contains(msg, "reflect.Value.Set") {
			t.Fatalf("got a raw reflect panic instead of an actionable message:\n%s", msg)
		}
	}()
	fn()
}

// tExtSession is the session of httpenv.NewOf for the test mixins.
type tExtSession = httpenv.SessionOf[*tReq, *tResp]

func TestNewOf_HooksAndMixinsWorkInSubTestAndWorker(t *testing.T) {
	var hookSessions atomic.Int32
	env, err := httpenv.NewOf[*tReq, *tResp](
		func(*testing.T, *dokime.FactoryContext) http.Handler { return typedHandler() },
		httpenv.WithBeforeRequest(func(s *tExtSession, r *http.Request) {
			if s.T() == nil {
				t.Error("the hook session has no test")
			}
			hookSessions.Add(1)
			r.Header.Set("X-Token", "from-hook")
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *tExtSession) {
		s.App.GET("/echo").Expect().Status(http.StatusOK).BodyEq("from-hook")
		s.Run("child", func(_ *testing.T, s *tExtSession) {
			s.App.POST("/users").RawBody([]byte("x")).Expect().Status(http.StatusCreated).BodyEq("x")
		})
		results := s.Concurrent(2, func(_ dokime.TestingT, s *tExtSession, _ int) string {
			return s.App.GET("/echo").Expect().String()
		})
		if !slices.Equal(results, []string{"from-hook", "from-hook"}) {
			t.Errorf("worker results = %v", results)
		}
	})
	if n := hookSessions.Load(); n != 4 {
		t.Errorf("the hook ran %d times, want 4", n)
	}
}

// TraceExt is a second request extension. It checks that all extensions of a
// builder share the same request value.
type TraceExt[Self httpenv.RequestMixin] struct {
	*httpenv.RequestMixinBase[Self]
}

func (e *TraceExt[Self]) WithTrace(id string) Self {
	e.Request = e.Request.Header("X-Trace", id)
	return e.Owner
}

type twoExtReq struct {
	httpenv.RequestBase[*twoExtReq, *httpenv.DefaultResponse]
	TokenExt[*twoExtReq]
	*TraceExt[*twoExtReq] // An extension can also be an embedded pointer.
}

func TestRequestMixinBase_ExtensionsShareRequest(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(r.Header.Get("X-Token") + "|" + r.Header.Get("X-Trace") + "|" + r.Header.Get("X-Base")))
	})
	env, err := httpenv.NewOf[*twoExtReq, *httpenv.DefaultResponse](
		func(*testing.T, *dokime.FactoryContext) http.Handler { return h },
	)
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *httpenv.SessionOf[*twoExtReq, *httpenv.DefaultResponse]) {
		q := s.App.GET("/").WithToken("tok").Header("X-Base", "base").WithTrace("trace")
		// The base and the extensions hold the same request value.
		if got := q.RequestBase.Request.Method(); got != http.MethodGet {
			t.Errorf("method = %q", got)
		}
		if got := q.Expect().String(); got != "tok|trace|base" {
			t.Errorf("body = %q, want %q", got, "tok|trace|base")
		}
	})
}

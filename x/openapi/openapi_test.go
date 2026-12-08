package openapi_test

import (
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/x/openapi"
)

// minSpec creates a small OpenAPI document with 1 POST operation and 1 GET
// operation.
func minSpec(t *testing.T) *openapi3.T {
	t.Helper()
	loader := openapi3.NewLoader()
	spec, err := loader.LoadFromData([]byte(`
openapi: "3.0.0"
info:
  title: test
  version: "1"
paths:
  /users:
    post:
      requestBody:
        required: true
        content:
          application/json:
            schema:
              type: object
              required: [name]
              properties:
                name:
                  type: string
      responses:
        "201":
          description: created
          content:
            application/json:
              schema:
                type: object
                required: [id]
                properties:
                  id:
                    type: integer
        "400":
          description: bad request
  /users/{id}:
    get:
      parameters:
        - name: id
          in: path
          required: true
          schema:
            type: integer
      responses:
        "200":
          description: ok
          content:
            application/json:
              schema:
                type: object
                required: [id, name]
                properties:
                  id:
                    type: integer
                  name:
                    type: string
        "404":
          description: not found
`))
	if err != nil {
		t.Fatalf("failed to load test spec: %v", err)
	}
	return spec
}

// usersHandler serves the operations of minSpec. The route for 1 user answers
// with a valid body only for the ID 42. The /health route is not in minSpec.
func usersHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /users", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{"id": 1}`))
	})
	mux.HandleFunc("GET /users/{id}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.PathValue("id") != "42" {
			// The body has no "name" field. The OpenAPI document says that
			// the field must be there.
			w.Write([]byte(`{"id": ` + r.PathValue("id") + `}`))
			return
		}
		w.Write([]byte(`{"id": 42, "name": "alice"}`))
	})
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// The body is not valid for the 201 response of POST /users.
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{}`))
	})
	return mux
}

func newEnv(t *testing.T, opts ...openapi.Option) *httpenv.Environment {
	t.Helper()
	env, err := httpenv.New(
		func(_ *testing.T, _ *dokime.FactoryContext) http.Handler { return usersHandler() },
		openapi.WithAppSpec(minSpec(t), opts...),
	)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestWithAppSpec_ValidatesConcurrentSends(t *testing.T) {
	// Each send must use the route of its own request. With
	// IncludeResponseStatus, a check against the route of another send
	// fails, because the status is not in that route.
	env := newEnv(t, openapi.WithFilterOptions(&openapi3filter.Options{IncludeResponseStatus: true}))
	env.Run(t, func(s *httpenv.Session) {
		results := s.Concurrent(8, func(_ dokime.TestingT, s *httpenv.Session, i int) int {
			if i%2 == 0 {
				return s.App.POST("/users").JSON(map[string]string{"name": "alice"}).Expect().
					Response.Raw.StatusCode
			}
			return s.App.GET("/users/42").Expect().Response.Raw.StatusCode
		})
		for i, code := range results {
			want := http.StatusCreated
			if i%2 == 1 {
				want = http.StatusOK
			}
			if code != want {
				t.Errorf("worker %d: got status %d, want %d", i, code, want)
			}
		}
	})
}

func TestWithAppSpec_FailsOnMismatch(t *testing.T) {
	cases := map[string]struct {
		send func(s *httpenv.Session)
		want string
	}{
		"request": {
			func(s *httpenv.Session) { s.App.POST("/users").JSON(map[string]string{"email": "x@x.com"}).Expect() },
			"request validation failed for POST /users",
		},
		"response": {
			func(s *httpenv.Session) { s.App.GET("/users/7").Expect() },
			"response validation failed for GET /users/7 200",
		},
		"body of a stream": {
			func(s *httpenv.Session) { s.App.GET("/users/7").Stream().Collect() },
			"response validation failed for GET /users/7 200",
		},
		"unknown route": {
			func(s *httpenv.Session) { s.App.GET("/health").Expect() },
			"GET /health not found in OpenAPI spec",
		},
	}
	env := newEnv(t)
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			failed, out := dokimetest.FailedOutput(func(t *testing.T) {
				env.Run(t, c.send)
			})
			if !failed || !strings.Contains(out, c.want) {
				t.Errorf("failed = %v, want %q in output:\n%s", failed, c.want, out)
			}
		})
	}
}

func TestWithUnknownRoutes_SkipsUnknownRoute(t *testing.T) {
	newEnv(t, openapi.WithUnknownRoutes()).Run(t, func(s *httpenv.Session) {
		s.App.POST("/users").JSON(map[string]string{"name": "alice"}).Expect().
			Status(http.StatusCreated)
		// The validation must not check this response against the route of
		// the send before.
		s.App.GET("/health").Expect().Status(http.StatusCreated)
	})
}

func TestSkipValidation_AffectsOneSend(t *testing.T) {
	env := newEnv(t)
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		env.Run(t, func(s *httpenv.Session) {
			s.App.POST("/users").JSON(map[string]string{"bad": "field"}).Expect(openapi.SkipValidation())
			s.App.GET("/users/7").Expect(openapi.SkipValidation())
			s.App.POST("/users").JSON(map[string]string{"bad": "field"}).Expect()
		})
	})
	if !failed {
		t.Fatal("the send without SkipValidation must fail the test")
	}
	if n := strings.Count(out, "validation failed"); n != 1 || !strings.Contains(out, "request validation failed") {
		t.Errorf("want 1 request validation failure, got %d:\n%s", n, out)
	}
}

func TestWithAppSpec_ValidatesBodyFromBeforeRequestHook(t *testing.T) {
	var received string
	mux := http.NewServeMux()
	mux.HandleFunc("POST /users", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		received = string(b)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{"id": 1}`))
	})

	// The hook replaces the invalid body of the builder with a valid body of
	// the same length. The validation and the send must both see the body of
	// the hook.
	const mutated = `{"name":"alice"}`
	env, err := httpenv.New(
		func(_ *testing.T, _ *dokime.FactoryContext) http.Handler { return mux },
		openapi.WithAppSpec(minSpec(t)),
		httpenv.WithBeforeRequest(func(_ *httpenv.Session, r *http.Request) {
			r.Body = io.NopCloser(strings.NewReader(mutated))
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *httpenv.Session) {
		s.App.POST("/users").RawBody([]byte(`{"nam_":"alice"}`)).
			Header("Content-Type", "application/json").
			Expect().Status(http.StatusCreated)
	})
	if received != mutated {
		t.Errorf("handler received body %q, want the hook-mutated %q", received, mutated)
	}
}

func TestWithFilterOptions_SetsDefaultAuthOnCopy(t *testing.T) {
	loader := openapi3.NewLoader()
	spec, err := loader.LoadFromData([]byte(`
openapi: "3.0.0"
info:
  title: test
  version: "1"
security:
  - bearer: []
components:
  securitySchemes:
    bearer:
      type: http
      scheme: bearer
paths:
  /ping:
    get:
      responses:
        "200":
          description: ok
`))
	if err != nil {
		t.Fatalf("failed to load test spec: %v", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /ping", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	userOpts := &openapi3filter.Options{IncludeResponseStatus: true}
	env, err := httpenv.New(
		func(_ *testing.T, _ *dokime.FactoryContext) http.Handler { return mux },
		openapi.WithAppSpec(spec, openapi.WithFilterOptions(userOpts)),
	)
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *httpenv.Session) {
		s.App.GET("/ping").Expect().Status(http.StatusOK)
	})
	if userOpts.AuthenticationFunc != nil {
		t.Error("WithFilterOptions mutated the caller's Options value")
	}
}

// newEnvWith creates an environment with the option and returns the error.
func newEnvWith(opt httpenv.Option) error {
	_, err := httpenv.New(
		func(_ *testing.T, _ *dokime.FactoryContext) http.Handler { return usersHandler() },
		opt,
	)
	return err
}

func TestWithAppSpec_ReturnsErrorOnNilSpec(t *testing.T) {
	err := newEnvWith(openapi.WithAppSpec(nil))
	if err == nil || !strings.Contains(err.Error(), "spec must not be nil") {
		t.Errorf("httpenv.New(WithAppSpec(nil)): want an error about the nil spec, got %v", err)
	}
}

func TestWithAppSpecData_ReturnsErrorOnInvalidData(t *testing.T) {
	err := newEnvWith(openapi.WithAppSpecData([]byte("{")))
	if err == nil || !strings.Contains(err.Error(), "failed to load OpenAPI spec") {
		t.Errorf("httpenv.New(WithAppSpecData(invalid)): want a load error, got %v", err)
	}
}

func TestWithAppSpecFile_ReturnsErrorOnMissingFile(t *testing.T) {
	err := newEnvWith(openapi.WithAppSpecFile(filepath.Join(t.TempDir(), "missing.yaml")))
	if err == nil || !strings.Contains(err.Error(), "missing.yaml") {
		t.Errorf("httpenv.New(WithAppSpecFile(missing)): want an error that names the file, got %v", err)
	}
}

func TestWithAppSpec_NewAppPanicsOnInvalidSpec(t *testing.T) {
	defer func() {
		r := recover()
		err, ok := r.(error)
		if !ok || !strings.Contains(err.Error(), "spec must not be nil") {
			t.Errorf("NewApp(WithAppSpec(nil)): want a panic with the error, got %v", r)
		}
	}()
	type specSession struct {
		dokime.SessionBase[*specSession]
	}
	env, err := dokime.NewCustomEnvironment(func(_ *testing.T, s *dokime.FactoryContext) *specSession {
		httpenv.NewApp(s, usersHandler(), openapi.WithAppSpec(nil))
		return &specSession{}
	})
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(*specSession) {})
}

func loadSpec(t *testing.T, data string) *openapi3.T {
	t.Helper()
	spec, err := openapi3.NewLoader().LoadFromData([]byte(data))
	if err != nil {
		t.Fatalf("failed to load test spec: %v", err)
	}
	return spec
}

const invalidExampleSpec = `
openapi: "3.0.0"
info: {title: test, version: "1"}
paths:
  /ping:
    get:
      responses:
        "200":
          description: ok
components:
  schemas:
    ID:
      type: string
      minLength: 21
      example: "too-short"
`

func TestWithAppSpec_SkipsExamplesOfSpec(t *testing.T) {
	spec := loadSpec(t, invalidExampleSpec)
	if err := newEnvWith(openapi.WithAppSpec(spec)); err != nil {
		t.Errorf("WithAppSpec(): want no error for the invalid example, got %v", err)
	}

	err := newEnvWith(openapi.WithAppSpec(spec, openapi.WithSpecValidation()))
	if err == nil || !strings.Contains(err.Error(), "invalid example") {
		t.Errorf("WithSpecValidation(): want an error for the invalid example, got %v", err)
	}
}

const serverSpec = `
openapi: "3.0.0"
info: {title: test, version: "1"}
servers:
  - url: "https://{env}.example.com/v1"
    variables:
      env: {default: api}
  - url: "https://staging.example.com/v1"
paths:
  /users:
    get:
      responses:
        "200":
          description: ok
`

// pathServerSpec has servers on a path, not on the document.
const pathServerSpec = `
openapi: "3.0.0"
info: {title: test, version: "1"}
paths:
  /users:
    servers:
      - url: "https://api.example.com/v1"
    get:
      responses:
        "200":
          description: ok
`

func TestWithAppSpec_MatchesPathServerPathOnAnyHost(t *testing.T) {
	spec := loadSpec(t, pathServerSpec)
	env, err := httpenv.New(
		func(_ *testing.T, _ *dokime.FactoryContext) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
		},
		openapi.WithAppSpec(spec),
	)
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *httpenv.Session) {
		s.App.GET("/v1/users").Expect().Status(http.StatusOK)
	})
	// The document of the caller does not change.
	if got := spec.Paths.Value("/users").Servers[0].URL; got != "https://api.example.com/v1" {
		t.Errorf("server URL of the caller = %q, want the original URL", got)
	}
}

func TestWithAppSpec_MatchesServerPathOnAnyHost(t *testing.T) {
	newServerEnv := func(t *testing.T, opts ...openapi.Option) *httpenv.Environment {
		t.Helper()
		env, err := httpenv.New(
			func(_ *testing.T, _ *dokime.FactoryContext) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
			},
			openapi.WithAppSpec(loadSpec(t, serverSpec), opts...),
		)
		if err != nil {
			t.Fatal(err)
		}
		return env
	}

	newServerEnv(t).Run(t, func(s *httpenv.Session) {
		s.App.GET("/v1/users").Expect().Status(http.StatusOK)
	})

	for name, c := range map[string]struct {
		opts []openapi.Option
		path string
	}{
		"path without server path": {path: "/users"},
		"host of the server":       {opts: []openapi.Option{openapi.WithServerHostMatching()}, path: "/v1/users"},
	} {
		t.Run(name, func(t *testing.T) {
			env := newServerEnv(t, c.opts...)
			failed, out := dokimetest.FailedOutput(func(t *testing.T) {
				env.Run(t, func(s *httpenv.Session) { s.App.GET(c.path).Expect() })
			})
			if want := "not found in OpenAPI spec"; !failed || !strings.Contains(out, want) {
				t.Errorf("failed = %v, want %q in output:\n%s", failed, want, out)
			}
		})
	}
}

func TestWithAppSpec_FailsOnUndocumentedStatus(t *testing.T) {
	// The GET operation for 1 user documents only the status codes 200 and 404.
	// A 500 response fails the validation by default.
	cases := map[string]func(s *httpenv.Session){
		"expect": func(s *httpenv.Session) { s.App.GET("/users/42").Expect() },
		// The OnHeaders step validates the status of a stream without its body.
		"stream closed before the body": func(s *httpenv.Session) { s.App.GET("/users/42").Stream().Close() },
	}
	env, err := httpenv.New(
		func(_ *testing.T, _ *dokime.FactoryContext) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/plain")
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte("boom"))
			})
		},
		openapi.WithAppSpec(minSpec(t)),
	)
	if err != nil {
		t.Fatal(err)
	}
	for name, send := range cases {
		t.Run(name, func(t *testing.T) {
			_, out := dokimetest.FailedOutput(func(t *testing.T) {
				env.Run(t, send)
			})
			// The OnComplete step does not report the status of the OnHeaders step
			// again.
			if got := strings.Count(out, "response validation failed for GET /users/42 500"); got != 1 {
				t.Errorf("the status was reported %d times, want 1:\n%s", got, out)
			}
		})
	}
}

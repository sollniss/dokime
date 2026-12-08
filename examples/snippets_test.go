// mdsync copies each "#region" of this file into the README and the guide.

package examples_test

import (
	"crypto/rand"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/PuerkitoBio/goquery"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/sqlstore"
	dokimex "github.com/sollniss/dokime/x"
	"github.com/sollniss/dokime/x/fake"
	"github.com/sollniss/dokime/x/jsonq"
)

func TestQuickstart_CreatesUser(t *testing.T) {
	env, err := httpenv.New(func(_ *testing.T, _ *dokime.FactoryContext) http.Handler {
		return newHandler()
	})
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		s.App.POST("/users").JSON(createUserRequest{
			Name:  "alice",
			Email: "alice@example.com",
		}).Expect().Status(http.StatusCreated)
	})
}

func TestAs_DecodesBody(t *testing.T) {
	env, err := httpenv.New(func(_ *testing.T, _ *dokime.FactoryContext) http.Handler {
		return newHandler()
	})
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		// #region decode_body
		var created struct {
			ID string `json:"id"`
		}
		s.App.POST("/users").JSON(createUserRequest{Name: "bob"}).Expect().
			Status(http.StatusCreated).
			As(&created) // Decode the body, then check it with plain Go.

		if created.ID != "bob" {
			t.Errorf("expected id bob, got %q", created.ID)
		}
		// #endregion
	})
}

func TestRequestBuilder_SetsHeaderAndQuery(t *testing.T) {
	env, err := httpenv.New(func(_ *testing.T, _ *dokime.FactoryContext) http.Handler {
		return newHandler()
	})
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		// #region request_builder
		s.App.GET("/users/alice").
			Header("Accept", "application/json").
			Query("v", "1").
			Expect().Status(http.StatusOK)
		// #endregion
	})
}

func TestWithBeforeRequest_SetsHeader(t *testing.T) {
	// #region before_request
	token := dokime.NewKey[string](nil)
	env, err := httpenv.New(
		func(_ *testing.T, _ *dokime.FactoryContext) http.Handler {
			return newHandler()
		},
		httpenv.WithBeforeRequest(func(s *httpenv.Session, r *http.Request) {
			r.Header.Set("Authorization", "Bearer "+token.Get(s))
		}),
		dokime.WithBeforeEach(func(s *httpenv.Session) { token.Set(s, "test-token") }),
	)
	// #endregion
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		resp := s.App.GET("/users/alice").Expect().Status(http.StatusOK)
		if got := resp.Raw().Request.Header.Get("Authorization"); got != "Bearer test-token" {
			t.Errorf("Authorization = %q, want %q", got, "Bearer test-token")
		}
	})
}

func TestRun_IsolatesSubTests(t *testing.T) {
	// The app stores its users in SQLite. Each sub-test runs in a savepoint
	// that dokime rolls back, so the delete of "can delete" does not reach
	// "can fetch".
	env, err := httpenv.New(func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
		return newUsersApp(sqlstore.DB(s))
	}, sqlstore.WithDB(openUsersDB(t)))
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		// #region subsessions
		s.App.POST("/users").JSON(createUserRequest{Name: "alice"}).Expect().
			Status(http.StatusCreated)

		s.Run("can delete", func(_ *testing.T, s *httpenv.Session) {
			s.App.DELETE("/users/alice").Expect().Status(http.StatusNoContent)
		})

		s.Run("can fetch", func(_ *testing.T, s *httpenv.Session) {
			s.App.GET("/users/alice").Expect().Status(http.StatusOK)
		})
		// #endregion
	})
}

func TestConcurrent_OneTransferWins(t *testing.T) {
	env, err := httpenv.New(func(_ *testing.T, _ *dokime.FactoryContext) http.Handler {
		return newTransferHandler()
	})
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		// #region concurrent
		results := s.Concurrent(10, func(_ dokime.TestingT, s *httpenv.Session, _ int) *httpenv.DefaultResponse {
			return s.App.POST("/transfer").JSON(transferRequest{
				From: "account-1", To: "account-2", Amount: 1,
			}).Expect()
		})

		successes := slices.DeleteFunc(slices.Clone(results), func(r *httpenv.DefaultResponse) bool {
			return r.Raw().StatusCode != http.StatusOK
		})
		if len(successes) != 1 {
			t.Errorf("expected 1 winner, got %d", len(successes))
		}
		// #endregion
	})
}

func TestEventually_WaitsForCondition(t *testing.T) {
	var ready atomic.Int32

	mux := http.NewServeMux()
	mux.HandleFunc("POST /trigger", func(w http.ResponseWriter, _ *http.Request) {
		go func() {
			time.Sleep(20 * time.Millisecond)
			ready.Store(1)
		}()
		w.WriteHeader(http.StatusAccepted)
	})

	env, err := httpenv.New(func(_ *testing.T, _ *dokime.FactoryContext) http.Handler {
		return mux
	})
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		// #region eventually
		s.App.POST("/trigger").Expect().Status(http.StatusAccepted)

		s.Eventually(func() bool {
			return ready.Load() == 1
		}, dokime.Timeout(2*time.Second), dokime.Interval(10*time.Millisecond))
		// #endregion

		// #region eventually_with
		s.EventuallyWith(func() (bool, string) {
			if got := ready.Load(); got != 1 {
				return false, fmt.Sprintf("ready is %d, want 1", got)
			}
			return true, ""
		})
		// #endregion
	})
}

func TestCookieJar_KeepsSessionCookie(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /login", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "session", Value: "s1", Path: "/"})
		http.Redirect(w, r, "/me", http.StatusSeeOther)
	})
	mux.HandleFunc("GET /me", func(w http.ResponseWriter, r *http.Request) {
		if _, err := r.Cookie("session"); err != nil {
			w.WriteHeader(http.StatusUnauthorized)
		}
	})

	// #region cookie_jar
	env, err := httpenv.New(func(_ *testing.T, _ *dokime.FactoryContext) http.Handler {
		return mux
	}, httpenv.WithCookieJar(nil)) // With nil, each test gets a new jar.
	// #endregion
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		// #region no_redirects
		// The client follows the redirect to /me. The jar sends the cookie.
		s.App.POST("/login").Expect().Status(http.StatusOK)
		// NoRedirects returns the redirect itself.
		s.App.POST("/login").Expect(httpenv.NoRedirects()).
			Status(http.StatusSeeOther).
			Header("Location", "/me")
		// #endregion
	})
}

func TestRunInBubble_AdvancesHandlerClock(t *testing.T) {
	// The handler runs in the process of the test, so s.Advance also moves the
	// clock of the handler.
	env, err := httpenv.New(func(_ *testing.T, _ *dokime.FactoryContext) http.Handler {
		return newContractHandler()
	})
	if err != nil {
		t.Fatal(err)
	}

	data := createContractRequest{Plan: "annual"}

	// #region bubble
	env.RunInBubble(t, func(s *httpenv.Session) {
		var contract struct {
			ID string `json:"id"`
		}
		s.App.POST("/contracts").JSON(data).Expect().
			Status(http.StatusCreated).
			As(&contract)
		id := contract.ID

		s.App.GET("/contracts/" + id).Expect().Status(http.StatusOK)

		s.Advance(2 * 365 * 24 * time.Hour)

		s.App.GET("/contracts/" + id).Expect().Status(http.StatusGone)
	})
	// #endregion
}

func TestDokimex_QueriesJSONPath(t *testing.T) {
	env, err := dokimex.New(func(_ *testing.T, _ *dokime.FactoryContext) http.Handler {
		return newHandler()
	})
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *dokimex.Session) {
		// #region extensions_json
		resp := s.App.POST("/users").JSON(createUserRequest{Name: "alice"}).Expect()
		resp.Status(http.StatusCreated).
			JSON("id").String("alice") // String is a typed assertion with a gjson path.

		// Get ends the chain. String returns the value or stops the test with a
		// failure.
		id := resp.JSON("id").Get().String()
		s.App.GET("/users/" + id).Expect().Status(http.StatusOK)
		// #endregion
		if id != "alice" {
			t.Errorf("id = %q, want alice", id)
		}
	})
}

func TestDokimex_QueriesHTML(t *testing.T) {
	env, err := dokimex.New(func(_ *testing.T, _ *dokime.FactoryContext) http.Handler {
		return newHandler()
	})
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *dokimex.Session) {
		// #region extensions_html
		resp := s.App.GET("/html").Expect()

		// HTML takes a CSS selector. The assertions continue the chain.
		resp.HTML("h1").Text("Hello dokime").
			HTML("#items .item").Exists()

		// The Get method ends the chain and returns the *goquery.Selection.
		var items []string
		resp.HTML("#items .item").Get().Each(func(_ int, sel *goquery.Selection) {
			items = append(items, sel.Text())
		})
		if want := []string{"Alpha", "Beta", "Gamma"}; !slices.Equal(items, want) {
			t.Errorf("items = %q, want %q", items, want)
		}
		// #endregion
	})
}

func TestDokimex_GeneratesFakeData(t *testing.T) {
	env, err := dokimex.New(func(_ *testing.T, _ *dokime.FactoryContext) http.Handler {
		return newHandler()
	})
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *dokimex.Session) {
		// #region extensions_fake
		s.App.POST("/users").JSON(createUserRequest{
			Name:  s.Fake.Name(),
			Email: s.Fake.Email(),
		}).Expect().Status(http.StatusCreated)
		// #endregion
	})
}

func TestBeforeEach_SetsSessionValue(t *testing.T) {
	// #region before_each
	userID := dokime.NewKey[string](nil)
	env, err := httpenv.New(
		func(_ *testing.T, _ *dokime.FactoryContext) http.Handler {
			return newHandler()
		},
		dokime.WithBeforeEach(func(s *httpenv.Session) {
			userID.Set(s, "alice")
		}),
	)
	// #endregion
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		s.App.GET("/users/" + userID.Get(s)).Expect().Status(http.StatusOK)
	})
}

func TestConcurrent_PassesWorkerIndex(t *testing.T) {
	env, err := httpenv.New(func(_ *testing.T, _ *dokime.FactoryContext) http.Handler {
		return newHandler()
	})
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		// #region concurrent_indexed
		ids := []string{"alice", "bob", "carol"}
		results := s.Concurrent(len(ids), func(_ dokime.TestingT, s *httpenv.Session, i int) *httpenv.DefaultResponse {
			return s.App.GET("/users/" + ids[i]).Expect()
		})
		for _, r := range results {
			r.Status(http.StatusOK)
		}
		// #endregion
	})
}

func TestHTTPEnvRun_CreatesEnvironment(t *testing.T) {
	// #region standalone
	httpenv.Run(t, newHandler(), func(s *httpenv.Session) {
		s.App.GET("/users/alice").Expect().Status(http.StatusOK)
	})
	// #endregion
}

func TestRandFor_CreatesValuesWithoutSession(t *testing.T) {
	// #region standalone_rand
	email := dokime.RandFor(t).String(8) + "@example.com"
	name := fake.New(t).Name()
	// #endregion
	if email == "" || name == "" {
		t.Error("expected values")
	}
}

func TestOf_AssertsWithoutSession(t *testing.T) {
	// #region standalone_json
	body := []byte(`{"user": {"name": "alice"}, "items": [1, 2, 3]}`)
	jsonq.Of(t, body).
		JSON("user.name").String("alice").
		JSON("items.#").Int(3)
	// #endregion
}

func TestNewCustomEnvironment_HoldsTwoApps(t *testing.T) {
	// #region custom_app
	type MySession struct {
		dokime.SessionBase[*MySession]

		API   httpenv.App
		Admin httpenv.App
	}

	env, err := dokime.NewCustomEnvironment(
		func(_ *testing.T, s *dokime.FactoryContext) *MySession {
			return &MySession{
				API:   httpenv.NewApp(s, newHandler()),
				Admin: httpenv.NewApp(s, newHandler()),
			}
		},
	)
	// #endregion
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *MySession) {
		s.API.GET("/users/alice").Expect().Status(http.StatusOK)
		s.Admin.GET("/users/alice").Expect().Status(http.StatusOK)
	})
}

func TestNewCustomEnvironment_AppsWithResponseType(t *testing.T) {
	type MyResp struct {
		httpenv.ResponseBase[*MyResp]

		jsonq.JSONExt[*MyResp]
	}
	// #region custom_session_response
	type MySession struct {
		dokime.SessionBase[*MySession]
		// The recorded calls have the type *MyResp.
		httpenv.CallsAs[*MyResp]

		API   httpenv.AppOf[*httpenv.DefaultRequest[*MyResp], *MyResp]
		Admin httpenv.AppOf[*httpenv.DefaultRequest[*MyResp], *MyResp]
	}

	env, err := dokime.NewCustomEnvironment(
		func(_ *testing.T, s *dokime.FactoryContext) *MySession {
			return &MySession{
				API:   httpenv.NewAppOf[*httpenv.DefaultRequest[*MyResp], *MyResp](s, newHandler()),
				Admin: httpenv.NewAppOf[*httpenv.DefaultRequest[*MyResp], *MyResp](s, newHandler()),
			}
		},
	)
	// #endregion
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *MySession) {
		s.API.GET("/users/alice").Expect().JSON("name").String("alice")
		s.Admin.GET("/users/alice").Expect().JSON("name").String("alice")
	})
}

func TestWithSlogDefault_RoutesLogs(t *testing.T) {
	// #region slog_default
	env, err := httpenv.New(func(_ *testing.T, _ *dokime.FactoryContext) http.Handler {
		mux := http.NewServeMux()
		mux.HandleFunc("POST /orders", func(w http.ResponseWriter, r *http.Request) {
			// The application logs through the package-level functions of slog.
			// Nothing in the application code is specific to dokime.
			slog.InfoContext(r.Context(), "creating order")
			w.WriteHeader(http.StatusCreated)
		})
		return mux
	}, dokime.WithSlogDefault())
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		// Each log line of the handler goes to this exact test or sub-test. Go
		// shows the line only if that test fails or if you set the -v flag.
		s.App.POST("/orders").Expect().Status(http.StatusCreated)
	})
	// #endregion

	outputContains(t, "creating order", func(t *testing.T) {
		env.Run(t, func(s *httpenv.Session) { s.App.POST("/orders").Expect() })
	})
}

func TestNewSlogHandler_KeepsAppFormat(t *testing.T) {
	// #region slog_handler
	env, err := httpenv.New(func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
		logger := slog.New(dokime.NewSlogHandler(s,
			// WithSlogHandler is optional. Use it to keep your own record
			// format. Your handler writes the records. dokime only decides
			// where the records go.
			dokime.WithSlogHandler(func(w io.Writer) slog.Handler {
				return slog.NewJSONHandler(w, nil)
			}),
		))

		mux := http.NewServeMux()
		mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
			logger.InfoContext(r.Context(), "health checked")
			w.WriteHeader(http.StatusOK)
		})
		return mux
	})
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		s.App.GET("/health").Expect().Status(http.StatusOK)
	})
	// #endregion

	// The record has the JSON format of the handler from WithSlogHandler.
	outputContains(t, `"msg":"health checked"`, func(t *testing.T) {
		env.Run(t, func(s *httpenv.Session) { s.App.GET("/health").Expect() })
	})
}

// outputContains runs fn in a test that fails on purpose, so Go writes the log
// of that test. It then checks that the log contains want.
func outputContains(t *testing.T, want string, fn func(t *testing.T)) {
	t.Helper()
	_, out := dokimetest.FailedOutput(func(t *testing.T) {
		fn(t)
		t.Fail()
	})
	if !strings.Contains(out, want) {
		t.Errorf("the output of the test does not contain %q:\n%s", want, out)
	}
}

func TestSessionFromContext_FailsSendingTest(t *testing.T) {
	// #region session_from_context
	env, err := httpenv.New(func(_ *testing.T, _ *dokime.FactoryContext) http.Handler {
		mux := http.NewServeMux()
		mux.HandleFunc("GET /deprecated", func(_ http.ResponseWriter, r *http.Request) {
			// Fail the exact test or sub-test that sent the request to this fake
			// handler. The handler does not need a *testing.T from a closure or a
			// channel.
			if s, ok := dokime.SessionFromContextAs[*httpenv.Session](r.Context()); ok {
				s.T().Error("unexpected call to /deprecated")
			}
		})
		mux.HandleFunc("GET /ping", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		})
		return mux
	})
	// #endregion
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		s.App.GET("/ping").Expect().Status(http.StatusOK)
	})

	if !dokimetest.Failed(func(t *testing.T) {
		env.Run(t, func(s *httpenv.Session) {
			s.App.GET("/deprecated").Expect()
		})
	}) {
		t.Error("a call to /deprecated did not fail the test")
	}
}

func TestSend_MatchesMethodBuilder(t *testing.T) {
	env, err := httpenv.New(func(_ *testing.T, _ *dokime.FactoryContext) http.Handler {
		return newHandler()
	})
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		// #region send_equivalence
		s.App.Send(s.Request().GET("/users/alice")).Expect().Status(http.StatusOK)
		s.App.GET("/users/alice").Expect().Status(http.StatusOK) // This line does the same thing.
		// #endregion
	})
}

func TestRequest_ReusesTemplate(t *testing.T) {
	env, err := httpenv.New(func(_ *testing.T, _ *dokime.FactoryContext) http.Handler {
		return newHandler()
	})
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		token, newUser := "token-123", createUserRequest{Name: "carol"}

		// #region request_template
		req := s.Request().Header("Authorization", "Bearer "+token)

		s.App.Send(req.GET("/users/alice")).Expect().Status(http.StatusOK)
		s.App.Send(req.POST("/users").JSON(newUser)).Expect().Status(http.StatusCreated)

		s.Run("sub-tests reuse the template", func(_ *testing.T, s *httpenv.Session) {
			s.App.Send(req.GET("/users/alice")).Header("X-Extra", "1").Expect().
				Status(http.StatusOK)
		})
		// #endregion
	})
}

func TestOutput_RoutesLogger(t *testing.T) {
	// #region output
	env, err := httpenv.New(func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
		logger := log.New(s.Output(), "app: ", log.LstdFlags)
		return newHandlerWithLogger(logger)
	})
	// #endregion
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		s.App.GET("/users/alice").Expect().Status(http.StatusOK)
	})
	outputContains(t, "app: ", func(t *testing.T) {
		env.Run(t, func(s *httpenv.Session) { s.App.GET("/users/alice").Expect() })
	})
}

func TestWithDeterministicCrypto_SeedsCryptoRand(t *testing.T) {
	// #region deterministic_crypto
	env, err := httpenv.New(func(_ *testing.T, _ *dokime.FactoryContext) http.Handler {
		return newHandler()
	}, dokime.WithDeterministicCrypto())
	// #endregion
	if err != nil {
		t.Fatal(err)
	}

	// Each run of the same test gets the same seed, so crypto/rand returns the
	// same text.
	var texts []string
	for range 2 {
		env.Run(t, func(s *httpenv.Session) {
			texts = append(texts, rand.Text())
			s.App.GET("/users/alice").Expect().Status(http.StatusOK)
		})
	}
	if texts[0] != texts[1] {
		t.Errorf("crypto/rand returned %q and %q, want the same text", texts[0], texts[1])
	}
}

func newHandlerWithLogger(logger *log.Logger) http.Handler {
	next := newHandler()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		logger.Printf("%s %s", r.Method, r.URL.Path)
		next.ServeHTTP(w, r)
	})
}

func TestStream_ReadsEventsAndSendsBody(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /events", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		rc := http.NewResponseController(w)
		for _, data := range []string{"started", "done"} {
			fmt.Fprintf(w, "data: %s\n\n", data)
			_ = rc.Flush()
		}
	})
	mux.HandleFunc("POST /upload", func(w http.ResponseWriter, r *http.Request) {
		n, _ := io.Copy(io.Discard, r.Body)
		fmt.Fprintf(w, "%d", n)
	})
	env, err := httpenv.New(func(_ *testing.T, _ *dokime.FactoryContext) http.Handler { return mux })
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		// #region stream_events
		stream := s.App.GET("/events").Stream().
			Status(http.StatusOK).
			Header("Content-Type", "text/event-stream")
		var seen []string
		for ev := range stream.Events() {
			seen = append(seen, ev.Data)
			if ev.Data == "done" {
				break
			}
		}
		stream.Close()
		if !slices.Equal(seen, []string{"started", "done"}) {
			t.Errorf("events = %q", seen)
		}
		// #endregion

		// #region stream_next
		next := s.App.GET("/events").Stream()
		// NextEvent fails the test if no event arrives within 5 s.
		if ev := next.NextEvent(); ev.Data != "started" {
			t.Errorf("first event = %q", ev.Data)
		}
		if ev := next.NextEvent(time.Second); ev.Data != "done" {
			t.Errorf("second event = %q", ev.Data)
		}
		next.Close()
		// #endregion

		// #region body_stream
		pr, pw := io.Pipe()
		go func() {
			defer pw.Close()
			for range 3 {
				_, _ = io.WriteString(pw, "chunk")
			}
		}()
		resp := s.App.POST("/upload").
			BodyStream(func() (io.Reader, error) { return pr, nil }).
			Expect().Status(http.StatusOK)
		// The handler answers with the number of bytes that it read.
		if got := resp.String(); got != "15" {
			t.Errorf("handler read %s bytes, want 15", got)
		}
		// #endregion
	})
}

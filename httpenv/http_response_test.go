package httpenv_test

import (
	"encoding/xml"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sollniss/dokime/assertion"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
)

func TestResponseBase_StatusAndHeaderFailWithMessage(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Custom", "hello")
		_, _ = w.Write([]byte(`{"id": 42, "name": "alice"}`))
	})

	t.Run("pass", func(t *testing.T) {
		httpenv.Run(t, h, func(s *httpenv.Session) {
			var body struct {
				Name string `json:"name"`
			}
			s.App.GET("/test").Expect().
				Status(http.StatusOK).
				Header("Content-Type", "application/json").
				Header("X-Custom", "hello").
				As(&body)
			if body.Name != "alice" {
				t.Errorf("expected alice after the chain, got %q", body.Name)
			}
		})
	})

	cases := []struct {
		name   string
		assert func(r *httpenv.DefaultResponse)
		want   string
	}{
		{
			"Status",
			func(r *httpenv.DefaultResponse) { r.Status(http.StatusCreated) },
			"Status(201): assert: expected 201, got 200",
		},
		{
			"Header",
			func(r *httpenv.DefaultResponse) { r.Header("X-Custom", "bye") },
			`Header(X-Custom): assert: expected "bye", got "hello"`,
		},
	}
	for _, c := range cases {
		t.Run(c.name+" fails", func(t *testing.T) {
			failed, output := dokimetest.FailedOutput(func(t *testing.T) {
				httpenv.Run(t, h, func(s *httpenv.Session) {
					c.assert(s.App.GET("/test").Expect())
				})
			})
			if !failed || !strings.Contains(output, c.want) {
				t.Errorf("failed = %v, want output with %q:\n%s", failed, c.want, output)
			}
		})
	}
}

func TestResponseBase_BodyAndStringReturnBody(t *testing.T) {
	body := `{"ok":true}`
	mux := http.NewServeMux()
	mux.HandleFunc("GET /test", func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(body))
	})
	httpenv.Run(t, mux, func(s *httpenv.Session) {
		resp := s.App.GET("/test").Expect().Status(http.StatusOK)

		if got := string(resp.Body()); got != body {
			t.Errorf("expected %q, got %q", body, got)
		}
		if got := resp.String(); got != body {
			t.Errorf("expected %q, got %q", body, got)
		}
	})
}

func TestResponseBase_AsDecodesBody(t *testing.T) {
	type user struct {
		ID   int    `json:"id"`
		Name string `json:"name"`
	}
	type auth struct {
		User  user   `json:"user"`
		Token string `json:"token"`
	}
	type xmlPayload struct {
		XMLName xml.Name `xml:"payload"`
		Value   string   `xml:"value"`
	}
	cases := []struct {
		name      string
		body      string
		unmarshal []func([]byte, any) error
		want      any
	}{
		{name: "struct", body: `{"id": 1, "name": "alice"}`, want: user{ID: 1, Name: "alice"}},
		{
			name: "slice",
			body: `[{"id": 1, "name": "alice"}, {"id": 2, "name": "bob"}]`,
			want: []user{{ID: 1, Name: "alice"}, {ID: 2, Name: "bob"}},
		},
		{name: "map", body: `{"id": 1, "name": "alice"}`, want: map[string]any{"id": float64(1), "name": "alice"}},
		{
			name: "nested",
			body: `{"user": {"id": 1, "name": "alice"}, "token": "abc123"}`,
			want: auth{User: user{ID: 1, Name: "alice"}, Token: "abc123"},
		},
		{
			name:      "custom unmarshaller",
			body:      `<payload><value>hello</value></payload>`,
			unmarshal: []func([]byte, any) error{xml.Unmarshal},
			want:      xmlPayload{XMLName: xml.Name{Local: "payload"}, Value: "hello"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(c.body))
			})
			got := reflect.New(reflect.TypeOf(c.want))
			httpenv.Run(t, h, func(s *httpenv.Session) {
				s.App.GET("/test").Expect().Status(http.StatusOK).As(got.Interface(), c.unmarshal...)
			})
			if !reflect.DeepEqual(got.Elem().Interface(), c.want) {
				t.Errorf("As decoded %+v, want %+v", got.Elem().Interface(), c.want)
			}
		})
	}
}

func TestResponseBase_AsStopsTestOnFailure(t *testing.T) {
	// If an earlier assertion failed, or if the decode fails, As stops the
	// test, so the code after As never runs on zero values.
	cases := []struct {
		name    string
		handler http.HandlerFunc
		send    func(s *httpenv.Session)
	}{
		{
			name: "after-failed-assertion",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"id":1}`))
			},
			send: func(s *httpenv.Session) {
				var v map[string]any
				s.App.GET("/").Expect().Status(http.StatusOK).As(&v)
			},
		},
		{
			name: "decode-error",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`not-json`))
			},
			send: func(s *httpenv.Session) {
				var v map[string]any
				s.App.GET("/").Expect().As(&v)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reached := false
			failed := dokimetest.Failed(func(t *testing.T) {
				httpenv.Run(t, tc.handler, func(s *httpenv.Session) {
					tc.send(s)
					reached = true
				})
			})
			if !failed {
				t.Error("expected the failing As to fail the test")
			}
			if reached {
				t.Error("As did not stop the test")
			}
		})
	}
}

func TestResponseBase_CheckCallsPassingFunctionOnce(t *testing.T) {
	mux := newCheckMux()
	httpenv.Run(t, mux, func(s *httpenv.Session) {
		calls := 0
		s.App.GET("/test").Expect().
			Check(func(r *httpenv.Response) error {
				calls++
				if string(r.Body) != "body" || r.Raw.Header.Get("X-Custom") != "hello" {
					t.Errorf("Check got body %q, header %q", r.Body, r.Raw.Header.Get("X-Custom"))
				}
				return nil
			}).
			Status(http.StatusOK)
		if calls != 1 {
			t.Errorf("Check called the function %d times, want 1", calls)
		}
	})
}

func TestResponseBase_CheckFailureStopsChain(t *testing.T) {
	mux := newCheckMux()
	later := false
	failed, output := dokimetest.FailedOutput(func(t *testing.T) {
		httpenv.Run(t, mux, func(s *httpenv.Session) {
			s.App.GET("/test").WithName("probe").Expect().
				Check(func(*httpenv.Response) error { return errors.New("boom") }).
				Check(func(*httpenv.Response) error { later = true; return nil }).
				Status(http.StatusTeapot)
		})
	})
	if !failed {
		t.Fatal("expected a Check error to fail the test")
	}
	if !strings.Contains(output, "probe: Check: assert: boom") {
		t.Errorf("output does not contain the Check failure:\n%s", output)
	}
	if n := strings.Count(output, "--- failed exchange ---"); n != 1 {
		t.Errorf("output shows the exchange %d times, want 1:\n%s", n, output)
	}
	if later {
		t.Error("Check called the function after a failed assertion")
	}
}

func TestResponseBase_CheckStopsAtFirstFailingFunction(t *testing.T) {
	mux := newCheckMux()
	var calls []string
	record := func(name string, err error) httpenv.CheckFunc {
		return func(*httpenv.Response) error {
			calls = append(calls, name)
			return err
		}
	}
	failed, output := dokimetest.FailedOutput(func(t *testing.T) {
		httpenv.Run(t, mux, func(s *httpenv.Session) {
			s.App.GET("/test").Expect().Check(
				record("a", nil),
				record("b", errors.New("b failed")),
				record("c", nil),
			)
		})
	})
	if !failed || !strings.Contains(output, "Check: assert: b failed") {
		t.Errorf("failed = %v, output:\n%s", failed, output)
	}
	if !slices.Equal(calls, []string{"a", "b"}) {
		t.Errorf("calls = %v, want [a b]", calls)
	}
}

func TestResponseBase_CheckFailsForNilFunction(t *testing.T) {
	mux := newCheckMux()
	for name, check := range map[string]func(*httpenv.Session){
		"CheckFunc":    func(s *httpenv.Session) { s.App.GET("/test").Expect().Check(httpenv.CheckFunc(nil)) },
		"PayloadCheck": func(s *httpenv.Session) { s.App.GET("/test").Expect().Check(assertion.PayloadCheck(nil)) },
	} {
		failed, output := dokimetest.FailedOutput(func(t *testing.T) {
			httpenv.Run(t, mux, check)
		})
		if !failed || !strings.Contains(output, "Check: assert: function must not be nil") {
			t.Errorf("%s: failed = %v, output:\n%s", name, failed, output)
		}
	}
}

func TestResponseBase_CheckStopsAtFirstFailingPayloadCheck(t *testing.T) {
	mux := newCheckMux()
	var bodies []string
	record := func(err error) assertion.PayloadCheck {
		return func(p *assertion.Payload) error {
			bodies = append(bodies, string(p.Body))
			return err
		}
	}
	failed, output := dokimetest.FailedOutput(func(t *testing.T) {
		httpenv.Run(t, mux, func(s *httpenv.Session) {
			s.App.GET("/test").Expect().
				Check(record(nil), record(errors.New("payload failed")), record(nil)).
				// A call can have the other type of function.
				Check(func(*httpenv.Response) error { bodies = append(bodies, "late"); return nil })
		})
	})
	if !failed || !strings.Contains(output, "Check: assert: payload failed") {
		t.Errorf("failed = %v, output:\n%s", failed, output)
	}
	if !slices.Equal(bodies, []string{"body", "body"}) {
		t.Errorf("bodies = %q, want the body for the first 2 functions only", bodies)
	}
}

func TestResponseBase_ContentTypeIgnoresCaseAndParameters(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "Application/JSON; charset=utf-8")
	})
	mux.HandleFunc("GET /none", func(w http.ResponseWriter, _ *http.Request) {
		w.Header()["Content-Type"] = nil
		w.WriteHeader(http.StatusNoContent)
	})

	httpenv.Run(t, mux, func(s *httpenv.Session) {
		s.App.GET("/json").Expect().ContentType("application/json")
		s.App.GET("/json").Stream().ContentType("application/json").Close()
	})

	for name, path := range map[string]string{"other type": "/json", "no header": "/none"} {
		t.Run(name, func(t *testing.T) {
			failed, output := dokimetest.FailedOutput(func(t *testing.T) {
				httpenv.Run(t, mux, func(s *httpenv.Session) {
					s.App.GET(path).Expect().ContentType("text/html")
				})
			})
			if !failed || !strings.Contains(output, `ContentType(text/html): assert: expected media type "text/html"`) {
				t.Errorf("failed = %v, output:\n%s", failed, output)
			}
		})
	}
}

func TestResponseBase_FailureDumpShowsSentRequest(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /users", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	runs := []struct {
		name string
		run  func(t *testing.T, h http.Handler, fn func(s *httpenv.Session))
	}{
		{"server", func(t *testing.T, h http.Handler, fn func(s *httpenv.Session)) { httpenv.Run(t, h, fn) }},
		{"bubble", func(t *testing.T, h http.Handler, fn func(s *httpenv.Session)) { httpenv.RunInBubble(t, h, fn) }},
	}
	for _, r := range runs {
		t.Run(r.name, func(t *testing.T) {
			failed, output := dokimetest.FailedOutput(func(t *testing.T) {
				r.run(t, mux, func(s *httpenv.Session) {
					s.App.POST("/users").JSON(map[string]string{"name": "bob"}).Expect().Status(http.StatusOK)
				})
			})
			if !failed {
				t.Fatal("expected the failed Status to fail the test")
			}
			for _, want := range []string{"request:  POST /users", `"name": "bob"`, "response: 500"} {
				if !strings.Contains(output, want) {
					t.Errorf("failure output missing %q:\n%s", want, output)
				}
			}
		})
	}
}

func TestResponseBase_FailureDumpShowsHookChanges(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
	hook := httpenv.WithBeforeRequest(func(_ *httpenv.Session, r *http.Request) {
		q := r.URL.Query()
		q.Set("auth", "hook")
		r.URL.RawQuery = q.Encode()
		r.Header.Set("X-Hook", "1")
	})
	for name, run := range map[string]func(*testing.T, func(*httpenv.Session)){
		"server": func(t *testing.T, fn func(*httpenv.Session)) { httpenv.Run(t, h, fn, hook) },
		"bubble": func(t *testing.T, fn func(*httpenv.Session)) { httpenv.RunInBubble(t, h, fn, hook) },
	} {
		t.Run(name, func(t *testing.T) {
			failed, output := dokimetest.FailedOutput(func(t *testing.T) {
				run(t, func(s *httpenv.Session) {
					s.App.GET("/ping").Query("u", "bob").Expect().Status(http.StatusOK)
				})
			})
			if !failed {
				t.Fatal("expected the failed Status to fail the test")
			}
			for _, want := range []string{"request:  GET /ping?auth=hook&u=bob", "header:   X-Hook: 1"} {
				if !strings.Contains(output, want) {
					t.Errorf("failure output missing %q:\n%s", want, output)
				}
			}
		})
	}
}

func TestResponseBase_FailureDumpIndentsLinesOfBody(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte("<feed>\n<title>A</title>\n</feed>\n"))
	})
	failed, output := dokimetest.FailedOutput(func(t *testing.T) {
		httpenv.Run(t, h, func(s *httpenv.Session) {
			s.App.GET("/feed").Expect().Status(http.StatusTeapot)
		})
	})
	if !failed {
		t.Fatal("expected the failed Status to fail the test")
	}
	// Each line of the body starts in the column of the first line. The
	// trailing newline adds no line.
	lines := strings.Split(output, "\n")
	first := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, "body:     <feed>") })
	if first < 0 || first+3 > len(lines) {
		t.Fatalf("failure output has no body:\n%s", output)
	}
	col := strings.Index(lines[first], "<feed>")
	for _, l := range lines[first+1 : first+3] {
		if got := len(l) - len(strings.TrimLeft(l, " ")); got != col {
			t.Errorf("line %q starts in column %d, want %d:\n%s", l, got, col, output)
		}
	}
	if l := lines[first+3]; l != "" && strings.TrimSpace(l) == "" {
		t.Errorf("the trailing newline of the body adds an empty line:\n%s", output)
	}
}

func TestResponseBase_MatchReturnsMatchesAndContinuesChain(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("id=1 id=22 open /confirm?token=abc123 to confirm"))
	})
	httpenv.Run(t, handler, func(s *httpenv.Session) {
		resp := s.App.GET("/").Expect().
			Match(`id=\d+`).Count(2).
			Match(`token=`).Exists().
			Match(`password`).None().
			Status(http.StatusOK)
		if got := resp.Match(`token=(\w+)`).First().Group(1); got != "abc123" {
			t.Errorf("Group(1) = %q", got)
		}
		if got := resp.Match(`id=(\d+)`).Last(); got.String() != "id=22" || got.Group(1) != "22" {
			t.Errorf("Last = %q", got)
		}
	})
}

func TestResponseBase_MatchWithoutMatchFails(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("no token here"))
	})
	var token string
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		httpenv.Run(t, handler, func(s *httpenv.Session) {
			// The access to a group of no match gives "", so the test goes
			// on without a panic.
			token = s.App.GET("/").Expect().Match(`token=(\w+)`).First().Group(1)
		})
	})
	if !failed || !strings.Contains(out, "no match at index 0") {
		t.Errorf("want a failure without a match:\n%s", out)
	}
	if token != "" {
		t.Errorf("token = %q, want an empty text", token)
	}
}

// newCheckMux returns the handler of the Check tests. It answers GET /test with
// a header and a body.
func newCheckMux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /test", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Custom", "hello")
		w.Write([]byte("body"))
	})
	return mux
}

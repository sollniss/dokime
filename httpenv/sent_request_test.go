package httpenv_test

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/assertion"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/ext"
	"github.com/sollniss/dokime/httpenv"
)

// thingsApp sends 1 JSON request to the upstream for each POST /.
func thingsApp(client *http.Client) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req, _ := http.NewRequestWithContext(r.Context(), http.MethodPost,
			"https://api.example/v1/things", strings.NewReader(`{"n":1}`))
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
		req.Header.Set("X-Key", "k")
		resp, err := client.Do(req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		// The application changes its request after the call.
		req.Header.Set("X-Key", "changed")
		w.WriteHeader(http.StatusOK)
	})
}

func newThingsEnv(t *testing.T) *httpenv.Environment {
	t.Helper()
	env, err := httpenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			return thingsApp(httpenv.EgressClientFor(s))
		},
		httpenv.WithUpstream("api.example", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"id":"t_1"}`)
		})),
	)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestSentRequest_ChecksRequestOfOutboundCall(t *testing.T) {
	newThingsEnv(t).Run(t, func(s *httpenv.Session) {
		s.App.POST("/").Expect().Status(http.StatusOK)
		call := s.HTTPUpstream("api.example").Calls("POST /v1/things").Count(1).Last()

		var got struct{ N int }
		sent := call.Sent().
			Header("X-Key", "k"). // The header at the time of the call.
			ContentType("application/json").
			Check(func(p *assertion.Payload) error {
				if string(p.Body) != `{"n":1}` {
					return fmt.Errorf("body = %s", p.Body)
				}
				return nil
			}).
			As(&got)
		if got.N != 1 || sent.String() != `{"n":1}` {
			t.Errorf("body = %s, decoded %+v", sent.Body(), got)
		}
		// The response of the call stays the response of the fake.
		if call.String() != `{"id":"t_1"}` {
			t.Errorf("response body = %s", call.String())
		}
	})
}

func TestSentRequest_ChecksRequestOfAppWithHookHeaders(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	hook := httpenv.WithBeforeRequest(func(_ *httpenv.Session, r *http.Request) { r.Header.Set("X-Hook", "1") })
	httpenv.Run(t, handler, func(s *httpenv.Session) {
		sent := s.App.POST("/echo").JSON(map[string]int{"a": 1}).Expect().Status(http.StatusOK).
			Sent().
			Header("X-Hook", "1").
			ContentType("application/json")
		if sent.String() != `{"a":1}` {
			t.Errorf("body = %s", sent.Body())
		}
		if sent.Headers().Get("Dokime-Session") != "" {
			t.Error("the sent request shows an internal header of dokime")
		}
	}, httpenv.WithInProcessTransport(), hook)
}

// SentBodyExt is a mixin that works on each protocol, as the mixins of the
// extension packages do.
type SentBodyExt[Self any] struct {
	*ext.MixinBase[Self]
}

// BodyHas checks that the body has the given part.
func (e *SentBodyExt[Self]) BodyHas(part string) Self {
	if !e.Chain.Failed() && !bytes.Contains(e.Payload.Body, []byte(part)) {
		e.Payload.T.Helper()
		e.Chain.Derive("BodyHas").Failf("assert", "the body has no %q", part)
	}
	return e.Owner
}

type SentThing struct {
	httpenv.SentRequestBase[*SentThing]
	SentBodyExt[*SentThing]
}

func TestSentAs_GivesMixinsTheRequestBody(t *testing.T) {
	newThingsEnv(t).Run(t, func(s *httpenv.Session) {
		s.App.POST("/").Expect().Status(http.StatusOK)
		call := s.HTTPUpstream("api.example").Calls("POST /v1/things").Last()

		httpenv.SentAs[*SentThing](call).BodyHas(`"n":1`).Header("X-Key", "k")
	})
}

func TestSentRequest_FailureNamesSentRequest(t *testing.T) {
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		newThingsEnv(t).Run(t, func(s *httpenv.Session) {
			s.App.POST("/").Expect().Status(http.StatusOK)
			s.HTTPUpstream("api.example").Calls("POST /v1/things").Last().
				Sent().Header("X-Key", "wrong").
				ContentType("text/plain") // Skipped, because the chain failed.
		})
	})
	if !failed {
		t.Fatal("expected the test to fail")
	}
	for _, want := range []string{
		`Sent().Header(X-Key): assert: expected "wrong", got "k"`,
		"--- failed exchange ---",
		`"n": 1`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output does not contain %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "ContentType(text/plain)") {
		t.Errorf("the assertion after the failure ran:\n%s", out)
	}
}

func TestSentRequest_StreamBodyHasNoCopy(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusOK)
	})
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		httpenv.Run(t, handler, func(s *httpenv.Session) {
			sent := s.App.POST("/upload").
				BodyStream(func() (io.Reader, error) { return strings.NewReader("chunk"), nil }).
				Expect().Status(http.StatusOK).Sent()
			if sent.Body() != nil {
				t.Errorf("body = %q, want nil for a stream", sent.Body())
			}
			var v any
			sent.As(&v)
		}, httpenv.WithInProcessTransport())
	})
	if !failed || !strings.Contains(out, "the body of the sent request was a stream") {
		t.Errorf("failed %v, output:\n%s", failed, out)
	}
}

// ThingResp is a response type whose Sent method returns *SentThing.
type ThingResp struct {
	httpenv.ResponseBase[*ThingResp]
	httpenv.SentRequestsAs[*ThingResp, *SentThing]
}

func TestSentRequestsAs_GivesSentTheTypeOfTheMixin(t *testing.T) {
	env, err := httpenv.NewWithResponse[*ThingResp](
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			return thingsApp(httpenv.EgressClientFor(s))
		},
		httpenv.WithUpstream("api.example", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"id":"t_1"}`)
		})),
	)
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *httpenv.ResponseSession[*ThingResp]) {
		// The response of the app has the same Sent method.
		fromApp := s.App.POST("/").Expect().Status(http.StatusOK).Sent()
		hasType[*SentThing](fromApp) // The type of the mixin.
		if fromApp.Body() != nil {
			t.Errorf("body of the sent request = %q, want none", fromApp.Body())
		}

		s.HTTPUpstream("api.example").Calls("POST /v1/things").Last().
			Sent().BodyHas(`"n":1`).Header("X-Key", "k")
	})
}

func TestSent_DefaultResponseReturnsSentRequest(t *testing.T) {
	httpenv.Run(t, okHandler(), func(s *httpenv.Session) {
		sent := s.App.GET("/").Header("X-A", "1").Expect().Sent()
		hasType[*httpenv.SentRequest](sent) // The default type.
		sent.Header("X-A", "1")
	}, httpenv.WithInProcessTransport())
}

// hasType compiles only if the argument has the type T.
func hasType[T any](T) {}

func TestHTTPCallSet_AllGivesEachCallWithIndex(t *testing.T) {
	newThingsEnv(t).Run(t, func(s *httpenv.Session) {
		for range 3 {
			s.App.POST("/").Expect().Status(http.StatusOK)
		}
		calls := s.HTTPUpstream("api.example").Calls("POST /v1/things").Count(3)

		var indexes []int
		for i, call := range calls.All() {
			call.Status(http.StatusOK).Sent().Header("X-Key", "k")
			indexes = append(indexes, i)
		}
		if len(indexes) != 3 || indexes[2] != 2 {
			t.Errorf("indexes = %v, want [0 1 2]", indexes)
		}

		visited := 0
		for range calls.All() {
			visited++
			break
		}
		if visited != 1 {
			t.Errorf("the loop visited %d calls after break, want 1", visited)
		}
	})
}

// formApp sends 1 form to the upstream for each POST /, with a query string.
// The parameter "tag" is in the query 2 times. The parameter "csv" has 1 value
// with a comma.
func formApp(client *http.Client) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		form := url.Values{"type": {"signup"}, "tag": {"new", "vip"}}
		req, _ := http.NewRequestWithContext(r.Context(), http.MethodPost,
			"https://api.example/v1/events?source=web&tag=red&tag=sale&csv=a,b", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		resp, err := client.Do(req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		_ = resp.Body.Close()
		w.WriteHeader(http.StatusOK)
	})
}

func newFormEnv(t *testing.T) *httpenv.Environment {
	t.Helper()
	env, err := httpenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler { return formApp(httpenv.EgressClientFor(s)) },
		httpenv.WithUpstream("api.example", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})),
	)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestSentRequest_ChecksQueryAndFormOfOutboundCall(t *testing.T) {
	newFormEnv(t).Run(t, func(s *httpenv.Session) {
		s.App.POST("/").Expect().Status(http.StatusOK)
		sent := s.HTTPUpstream("api.example").Calls("POST /v1/events").Count(1).Last().Sent().
			Query("source", "web").
			Query("tag", "red", "sale").
			Query("missing").
			FormField("type", "signup").
			FormField("tag", "new", "vip").
			FormField("missing")

		if u := sent.URL(); u.Host != "api.example" || u.Path != "/v1/events" {
			t.Errorf("URL = %s", u)
		}
		form := sent.Form()
		if got := form.Get("type"); got != "signup" {
			t.Errorf("Form type = %q", got)
		}
		// Form returns a copy, so a change does not reach the later checks.
		form.Set("type", "changed")
		sent.FormField("type", "signup")
	})
}

func TestSentRequest_QueryAndFormFieldCheckExactValues(t *testing.T) {
	for _, tc := range []struct {
		name  string
		check func(*httpenv.SentRequest)
		want  string // The failure message, or "" for a pass.
	}{
		{"all values of a repeated key", func(r *httpenv.SentRequest) { r.Query("tag", "red", "sale") }, ""},
		{"1 of the values of a repeated key", func(r *httpenv.SentRequest) { r.Query("tag", "red") },
			`Sent().Query(tag): assert: expected ["red"], got ["red" "sale"]`},
		{"the values in another order", func(r *httpenv.SentRequest) { r.Query("tag", "sale", "red") },
			`Sent().Query(tag): assert: expected ["sale" "red"], got ["red" "sale"]`},
		{"more values than sent", func(r *httpenv.SentRequest) { r.Query("tag", "red", "sale", "new") },
			`Sent().Query(tag): assert: expected ["red" "sale" "new"], got ["red" "sale"]`},
		{"a value with a comma", func(r *httpenv.SentRequest) { r.Query("csv", "a,b") }, ""},
		{"a comma does not separate values", func(r *httpenv.SentRequest) { r.Query("csv", "a", "b") },
			`Sent().Query(csv): assert: expected ["a" "b"], got ["a,b"]`},
		{"a parameter that is absent", func(r *httpenv.SentRequest) { r.Query("page") }, ""},
		{"a parameter that is present", func(r *httpenv.SentRequest) { r.Query("source") },
			`Sent().Query(source): assert: expected no query parameter, got ["web"]`},
		{"a value of a parameter that is absent", func(r *httpenv.SentRequest) { r.Query("page", "1") },
			`Sent().Query(page): assert: expected ["1"], got []`},
		{"all values of a repeated form field", func(r *httpenv.SentRequest) { r.FormField("tag", "new", "vip") }, ""},
		{"1 of the values of a repeated form field", func(r *httpenv.SentRequest) { r.FormField("tag", "new") },
			`Sent().FormField(tag): assert: expected ["new"], got ["new" "vip"]`},
		{"the query is not the form", func(r *httpenv.SentRequest) { r.FormField("source") }, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failed, out := dokimetest.FailedOutput(func(t *testing.T) {
				newFormEnv(t).Run(t, func(s *httpenv.Session) {
					s.App.POST("/").Expect().Status(http.StatusOK)
					tc.check(s.HTTPUpstream("api.example").Calls("POST /v1/events").Last().Sent())
				})
			})
			switch {
			case tc.want == "" && failed:
				t.Errorf("want a pass, got a failure:\n%s", out)
			case tc.want != "" && (!failed || !strings.Contains(out, tc.want)):
				t.Errorf("failed = %v, want output with %q:\n%s", failed, tc.want, out)
			}
		})
	}
}

func TestSentRequest_FormDataChecksWholeForm(t *testing.T) {
	for _, tc := range []struct {
		name  string
		check func(*httpenv.SentRequest)
		want  string // The failure message, or "" for a pass.
	}{
		{"url.Values", func(r *httpenv.SentRequest) {
			r.FormData(url.Values{"type": {"signup"}, "tag": {"new", "vip"}})
		}, ""},
		{"an empty slice is no field", func(r *httpenv.SentRequest) {
			r.FormData(url.Values{"type": {"signup"}, "tag": {"new", "vip"}, "plan": {}})
		}, ""},
		{"map of slices", func(r *httpenv.SentRequest) {
			r.FormData(map[string][]string{"tag": {"new", "vip"}, "type": {"signup"}})
		}, ""},
		{"1 of the values of a repeated field", func(r *httpenv.SentRequest) {
			r.FormData(map[string]string{"type": "signup", "tag": "new"})
		}, `Sent().FormData: assert: the form differs:
          field "tag": expected ["new"], got ["new" "vip"]`},
		{"a field that the map has not", func(r *httpenv.SentRequest) {
			r.FormData(map[string]string{"type": "signup"})
		}, `field "tag": expected no field, got ["new" "vip"]`},
		{"a field that the form has not", func(r *httpenv.SentRequest) {
			r.FormData(url.Values{"type": {"signup"}, "tag": {"new", "vip"}, "plan": {"pro"}})
		}, `field "plan": expected ["pro"], got no field`},
		{"the values in another order", func(r *httpenv.SentRequest) {
			r.FormData(url.Values{"type": {"signup"}, "tag": {"vip", "new"}})
		}, `field "tag": expected ["vip" "new"], got ["new" "vip"]`},
		{"the query is not the form", func(r *httpenv.SentRequest) {
			r.FormData(url.Values{"type": {"signup"}, "tag": {"new", "vip"}, "source": {"web"}})
		}, `field "source": expected ["web"], got no field`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failed, out := dokimetest.FailedOutput(func(t *testing.T) {
				newFormEnv(t).Run(t, func(s *httpenv.Session) {
					s.App.POST("/").Expect().Status(http.StatusOK)
					tc.check(s.HTTPUpstream("api.example").Calls("POST /v1/events").Last().Sent())
				})
			})
			switch {
			case tc.want == "" && failed:
				t.Errorf("want a pass, got a failure:\n%s", out)
			case tc.want != "" && (!failed || !strings.Contains(out, tc.want)):
				t.Errorf("failed = %v, want output with %q:\n%s", failed, tc.want, out)
			}
		})
	}
}

func TestSentRequest_QueryParamsChecksWholeQuery(t *testing.T) {
	for _, tc := range []struct {
		name  string
		check func(*httpenv.SentRequest)
		want  string // The failure message, or "" for a pass.
	}{
		{"all parameters", func(r *httpenv.SentRequest) {
			r.QueryParams(url.Values{"source": {"web"}, "tag": {"red", "sale"}, "csv": {"a,b"}})
		}, ""},
		{"an empty slice is no parameter", func(r *httpenv.SentRequest) {
			r.QueryParams(url.Values{"source": {"web"}, "tag": {"red", "sale"}, "csv": {"a,b"}, "page": {}})
		}, ""},
		{"some parameters", func(r *httpenv.SentRequest) {
			r.QueryParams(map[string]string{"source": "web"})
		}, `Sent().QueryParams: assert: the query differs:
          parameter "csv": expected no parameter, got ["a,b"]
          parameter "tag": expected no parameter, got ["red" "sale"]`},
		{"1 of the values of a repeated parameter", func(r *httpenv.SentRequest) {
			r.QueryParams(map[string]string{"source": "web", "tag": "red", "csv": "a,b"})
		}, `parameter "tag": expected ["red"], got ["red" "sale"]`},
		{"a parameter that the URL has not", func(r *httpenv.SentRequest) {
			r.QueryParams(url.Values{"source": {"web"}, "tag": {"red", "sale"}, "csv": {"a,b"}, "page": {"1"}})
		}, `parameter "page": expected ["1"], got no parameter`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failed, out := dokimetest.FailedOutput(func(t *testing.T) {
				newFormEnv(t).Run(t, func(s *httpenv.Session) {
					s.App.POST("/").Expect().Status(http.StatusOK)
					tc.check(s.HTTPUpstream("api.example").Calls("POST /v1/events").Last().Sent())
				})
			})
			switch {
			case tc.want == "" && failed:
				t.Errorf("want a pass, got a failure:\n%s", out)
			case tc.want != "" && (!failed || !strings.Contains(out, tc.want)):
				t.Errorf("failed = %v, want output with %q:\n%s", failed, tc.want, out)
			}
		})
	}
}

func TestSentRequest_QueryParamsOfAppHasHookParameters(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	hook := httpenv.WithBeforeRequest(func(_ *httpenv.Session, r *http.Request) {
		q := r.URL.Query()
		q.Set("auth", "hook")
		r.URL.RawQuery = q.Encode()
	})
	httpenv.Run(t, handler, func(s *httpenv.Session) {
		s.App.GET("/ping").QueryParams(map[string]string{"u": "bob"}).Expect().Status(http.StatusOK).
			Sent().QueryParams(map[string]string{"u": "bob", "auth": "hook"})
	}, hook)
}

func TestSentRequest_PassesForValuesOfBuilder(t *testing.T) {
	// The values that the builder sends pass the assertion with the same map.
	form := url.Values{"tag": {"new", "vip"}, "user": {"alice"}}
	query := map[string]string{"q": "shoes"}
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	httpenv.Run(t, handler, func(s *httpenv.Session) {
		s.App.POST("/submit").QueryParams(query).FormData(form).Expect().Status(http.StatusOK).
			Sent().QueryParams(query).FormData(form)
	})
}

func TestSentRequest_FormFailsForBodyOfOtherType(t *testing.T) {
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		newThingsEnv(t).Run(t, func(s *httpenv.Session) {
			s.App.POST("/").Expect().Status(http.StatusOK)
			s.HTTPUpstream("api.example").Calls("POST /v1/things").Last().Sent().
				FormField("n", "1")
		})
	})
	want := `Sent().FormField(n): decode: the sent request has Content-Type "application/json; charset=utf-8"`
	if !failed || !strings.Contains(out, want) {
		t.Errorf("failed = %v, want output with %q:\n%s", failed, want, out)
	}
}

func TestSentDescribesTheRequestThatDokimeSentAfterARedirect(t *testing.T) {
	// The test sends POST "/login?next=home" with a form. The handler redirects
	// to GET /me. The client follows the redirect. Sent describes the
	// request that dokime sent: its URL and its body belong to the same
	// request.
	mux := http.NewServeMux()
	mux.HandleFunc("POST /login", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/me", http.StatusSeeOther)
	})
	mux.HandleFunc("GET /me", func(http.ResponseWriter, *http.Request) {})
	httpenv.Run(t, mux, func(s *httpenv.Session) {
		resp := s.App.POST("/login").
			Query("next", "home").
			FormField("user", "alice").
			Expect().Status(http.StatusOK)

		sent := resp.Sent()
		if got := sent.URL().Path; got != "/login" {
			t.Errorf("Sent().URL().Path = %q with the body %q, want %q", got, sent.String(), "/login")
		}
		sent.Query("next", "home").FormField("user", "alice")
	})
}

package dokimex_test

import (
	"io"
	"net/http"
	"testing"

	"github.com/PuerkitoBio/goquery"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
	dokimex "github.com/sollniss/dokime/x"
)

func jsonHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /users", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{"id":42,"name":"Alice"}`))
	})
	return mux
}

func htmlHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /page", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<html><body><h1>Hello</h1><ul><li>A</li><li>B</li></ul></body></html>`))
	})
	return mux
}

func newEnv(t *testing.T, h http.Handler) *dokimex.Environment {
	t.Helper()
	env, err := dokimex.New(func(_ *testing.T, _ *dokime.FactoryContext) http.Handler { return h })
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestResponse_AssertsJSON(t *testing.T) {
	newEnv(t, jsonHandler()).Run(t, func(s *dokimex.Session) {
		// s.Fake is nil if New does not bind the fake.FakeMixin.
		resp := s.App.Send(httpenv.NewRequest().POST("/users").JSON(map[string]any{
			"name": s.Fake.Name(),
		})).Expect()
		resp.Status(http.StatusCreated).
			JSON("id").Int(42).
			JSON("name").String("Alice")

		if got := resp.JSON("id").Get().Int(); got != 42 {
			t.Errorf("expected id 42, got %d", got)
		}
	})
}

func TestResponse_AssertsHTML(t *testing.T) {
	newEnv(t, htmlHandler()).Run(t, func(s *dokimex.Session) {
		var items []string
		s.App.GET("/page").Expect().HTML("li").Count(2).
			HTML("li").Get().Each(func(_ int, sel *goquery.Selection) {
			items = append(items, sel.Text())
		})
		if len(items) != 2 || items[0] != "A" || items[1] != "B" {
			t.Errorf("unexpected items: %v", items)
		}
	})
}

func TestSession_UpstreamCallsHaveJSON(t *testing.T) {
	env, err := dokimex.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			client := httpenv.EgressClientFor(s)
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				req, _ := http.NewRequestWithContext(r.Context(), http.MethodPost,
					"https://api.users.example/users", nil)
				resp, err := client.Do(req)
				if err != nil {
					w.WriteHeader(http.StatusBadGateway)
					return
				}
				_, _ = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				w.WriteHeader(http.StatusNoContent)
			})
		},
		httpenv.WithUpstream("api.users.example", jsonHandler(), dokime.WithName("users")),
	)
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *dokimex.Session) {
		s.App.POST("/signup").Expect().Status(http.StatusNoContent)

		s.HTTPUpstream("users").Calls("POST /users").
			Count(1).
			Last().
			Status(http.StatusCreated).
			JSON("name").String("Alice")
	})
}

// The mixins of Session must not hide each other's methods. Go reports that 2
// methods collide only when code uses the method, so these lines use each one.
var (
	_ = (*dokimex.Session).DB
	_ = (*dokimex.Session).Network
)

package jsonq_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sollniss/dokime/assertion"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/x/jsonq"
)

// The check functions need no response mixin. These tests use the default
// session of httpenv.Run.

func TestCheck_PassesOnMatchingValues(t *testing.T) {
	type address struct {
		City string `json:"city"`
		Zip  string `json:"zip"`
	}
	userID := uint16(1)
	httpenv.Run(t, handler(), func(s *httpenv.Session) {
		s.App.GET("/user").Expect().Status(http.StatusOK).Check(
			jsonq.Exists("id"),
			jsonq.None("password"),
			jsonq.Null("deleted_at"),
			jsonq.String("name", "Alice"),
			jsonq.Int("id", userID),
			jsonq.Int("items.#", 2),
			jsonq.Float("score", 1.5),
			jsonq.Bool("admin", true),
			jsonq.Equal("address", address{City: "Berlin", Zip: "10115"}),
			jsonq.Equal("items.#.id", []int{1, 2}),
			jsonq.Count("tags", 2),
		)
	})
}

func TestCheck_FailsOnMismatch(t *testing.T) {
	cases := map[string]struct {
		check assertion.PayloadCheck
		want  string
	}{
		"Exists": {jsonq.Exists("nope"), "Check: assert: JSON(nope).Exists: path not found"},
		"None":   {jsonq.None("name"), `JSON(name).None: expected no value, got string "Alice"`},
		"Null":   {jsonq.Null("name"), `JSON(name).Null: expected null, got string "Alice"`},
		"String": {jsonq.String("name", "Bob"), `JSON(name).String: expected "Bob", got "Alice"`},
		"Int":    {jsonq.Int("id", 2), "JSON(id).Int: expected 2, got 1"},
		"Float":  {jsonq.Float("score", 2), "JSON(score).Float: expected 2, got 1.5"},
		"Bool":   {jsonq.Bool("admin", false), "JSON(admin).Bool: expected false, got true"},
		"Equal":  {jsonq.Equal("tags", []string{"x"}), "JSON(tags).Equal: not equal"},
		"Count":  {jsonq.Count("tags", 3), "JSON(tags).Count: expected length 3, got 2"},
		"type":   {jsonq.String("id", "1"), `JSON(id).String: expected string "1", got number 1`},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			later := false
			failed, output := dokimetest.FailedOutput(func(t *testing.T) {
				httpenv.Run(t, handler(), func(s *httpenv.Session) {
					s.App.GET("/user").Expect().Check(
						c.check,
						func(*assertion.Payload) error { later = true; return nil },
					)
				})
			})
			if !failed || !strings.Contains(output, c.want) {
				t.Errorf("failed = %v, want %q in output:\n%s", failed, c.want, output)
			}
			if later {
				t.Error("Check called a function after a failed function")
			}
		})
	}
}

func TestCheck_FailsOnNonJSONBody(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<html>{"id": 1}</html>`))
	})
	for name, check := range map[string]assertion.PayloadCheck{
		"Exists": jsonq.Exists("id"),
		"None":   jsonq.None("id"),
	} {
		t.Run(name, func(t *testing.T) {
			failed, output := dokimetest.FailedOutput(func(t *testing.T) {
				httpenv.Run(t, h, func(s *httpenv.Session) {
					s.App.GET("/").Expect().Check(check)
				})
			})
			if !failed || !strings.Contains(output, "the response body is not valid JSON") {
				t.Errorf("failed = %v, output:\n%s", failed, output)
			}
		})
	}
}

func TestCheck_MatchesMixinMessage(t *testing.T) {
	env := newJSONEnv(t)
	_, fromMixin := dokimetest.FailedOutput(func(t *testing.T) {
		env.Run(t, func(s *jsonSession) { s.App.GET("/user").Expect().JSON("name").String("Bob") })
	})
	_, fromCheck := dokimetest.FailedOutput(func(t *testing.T) {
		env.Run(t, func(s *jsonSession) { s.App.GET("/user").Expect().Check(jsonq.String("name", "Bob")) })
	})
	const msg = `expected "Bob", got "Alice"`
	if !strings.Contains(fromMixin, "JSON(name).String: assert: "+msg) {
		t.Errorf("mixin output:\n%s", fromMixin)
	}
	if !strings.Contains(fromCheck, "Check: assert: JSON(name).String: "+msg) {
		t.Errorf("check output:\n%s", fromCheck)
	}
}

func TestCheck_EqualComparesNumbersByValue(t *testing.T) {
	// The Equal function does not depend on how the application writes a
	// number.
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"price": 10.0, "count": 1e2, "items": [{"qty": 2.0}]}`))
	})
	type item struct {
		Qty int `json:"qty"`
	}
	httpenv.Run(t, h, func(s *httpenv.Session) {
		s.App.GET("/").Expect().Check(
			jsonq.Equal("price", 10),
			jsonq.Equal("count", 100.0),
			jsonq.Equal("items", []item{{Qty: 2}}),
		)
	})

	failed := dokimetest.Failed(func(t *testing.T) {
		httpenv.Run(t, h, func(s *httpenv.Session) {
			s.App.GET("/").Expect().Check(jsonq.Equal("price", 10.5))
		})
	})
	if !failed {
		t.Error("expected Equal to fail for a different number")
	}
}

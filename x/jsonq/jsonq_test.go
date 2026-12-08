package jsonq_test

import (
	"math"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/x/jsonq"
)

func handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /user", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{
			"id": 1,
			"name": "Alice",
			"admin": true,
			"score": 1.5,
			"deleted_at": null,
			"created_at": "2026-01-02T15:04:05Z",
			"tags": ["admin", "user"],
			"address": {"city": "Berlin", "zip": "10115"},
			"items": [{"id": 1, "name": "alpha"}, {"id": 2, "name": "beta"}]
		}`))
	})
	return mux
}

type jsonResp struct {
	httpenv.ResponseBase[*jsonResp]
	jsonq.JSONExt[*jsonResp]
}

type jsonSession struct {
	dokime.SessionBase[*jsonSession]

	App httpenv.AppOf[*httpenv.DefaultRequest[*jsonResp], *jsonResp]
}

func newJSONEnv(t *testing.T) *dokime.EnvironmentOf[*jsonSession] {
	t.Helper()
	return newEnvWith(t, handler())
}

// newEnvWith returns an environment of the app with the handler.
func newEnvWith(t *testing.T, h http.Handler) *dokime.EnvironmentOf[*jsonSession] {
	t.Helper()
	env, err := dokime.NewCustomEnvironment(
		func(_ *testing.T, s *dokime.FactoryContext) *jsonSession {
			return &jsonSession{
				App: httpenv.NewAppOf[*httpenv.DefaultRequest[*jsonResp], *jsonResp](s, h),
			}
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestJSONExt_AssertsScalars(t *testing.T) {
	newJSONEnv(t).Run(t, func(s *jsonSession) {
		s.App.GET("/user").Expect().
			Status(http.StatusOK).
			JSON("name").String("Alice").
			JSON("id").Int(1).
			JSON("score").Float(1.5).
			JSON("admin").Bool(true).
			JSON("deleted_at").Null().
			JSON("address.city").Exists()
	})
}

func TestJSONExt_AssertsObjectsAndArrays(t *testing.T) {
	type address struct {
		City string `json:"city"`
		Zip  string `json:"zip"`
	}
	newJSONEnv(t).Run(t, func(s *jsonSession) {
		s.App.GET("/user").Expect().
			JSON("address").Equal(address{City: "Berlin", Zip: "10115"}).
			JSON("address").Equal(map[string]any{"city": "Berlin", "zip": "10115"}).
			JSON("tags").Equal([]string{"admin", "user"}).
			JSON("items.#.id").Equal([]int{1, 2}).
			JSON("items").Count(2).
			JSON("tags.#").Int(2).
			JSON("tags.0").String("admin").
			JSON(`items.#(id==2).name`).String("beta")
	})
}

func TestJSONExt_FailsOnMismatch(t *testing.T) {
	cases := map[string]struct {
		assert func(r *jsonResp)
		want   string
	}{
		// The id field is the number 1. The rendered values are the same, but
		// the types differ.
		"type": {
			func(r *jsonResp) { r.JSON("id").String("1") },
			`JSON(id).String: assert: expected string "1", got number 1`,
		},
		// No value at the path is not the JSON null.
		"missing path": {
			func(r *jsonResp) { r.JSON("nope").Null() },
			"JSON(nope).Null: assert: path not found",
		},
	}
	env := newJSONEnv(t)
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			failed, output := dokimetest.FailedOutput(func(t *testing.T) {
				env.Run(t, func(s *jsonSession) { c.assert(s.App.GET("/user").Expect()) })
			})
			if !failed || !strings.Contains(output, c.want) {
				t.Errorf("failed = %v, want %q in output:\n%s", failed, c.want, output)
			}
		})
	}
}

func TestGetter_ReturnsValues(t *testing.T) {
	newJSONEnv(t).Run(t, func(s *jsonSession) {
		resp := s.App.GET("/user").Expect()
		if got := resp.JSON("name").Get().String(); got != "Alice" {
			t.Errorf("expected Alice, got %q", got)
		}
		if got := resp.JSON("id").Get().Int(); got != 1 {
			t.Errorf("expected 1, got %d", got)
		}
		if got := resp.JSON("score").Get().Float(); got != 1.5 {
			t.Errorf("expected 1.5, got %v", got)
		}
		if !resp.JSON("admin").Get().Bool() {
			t.Error("expected admin true")
		}
		want := time.Date(2026, 1, 2, 15, 4, 5, 0, time.UTC)
		if got := resp.JSON("created_at").Get().Time(); !got.Equal(want) {
			t.Errorf("expected %v, got %v", want, got)
		}
		if raw := resp.JSON("tags").Get().Result(); !raw.IsArray() || len(raw.Array()) != 2 {
			t.Errorf("expected raw gjson array of 2, got %s", raw.Raw)
		}
	})
}

func TestGetter_DecodesValues(t *testing.T) {
	type item struct {
		ID   int    `json:"id"`
		Name string `json:"name"`
	}
	type address struct {
		City string `json:"city"`
	}
	newJSONEnv(t).Run(t, func(s *jsonSession) {
		resp := s.App.GET("/user").Expect()

		var items []item
		resp.JSON("items").Get().As(&items)
		if len(items) != 2 || items[1].Name != "beta" {
			t.Errorf("As: unexpected items: %+v", items)
		}

		if addr := resp.JSON("address").Get().Object[address](); addr.City != "Berlin" {
			t.Errorf("Object: expected Berlin, got %q", addr.City)
		}

		if arr := resp.JSON("items").Get().Array[item](); len(arr) != 2 || arr[0].Name != "alpha" {
			t.Errorf("Array: unexpected items: %+v", arr)
		}
	})
}

func TestGetter_StopsTestOnWrongType(t *testing.T) {
	env := newJSONEnv(t)
	reached := false
	failed := dokimetest.Failed(func(t *testing.T) {
		env.Run(t, func(s *jsonSession) {
			s.App.GET("/user").Expect().JSON("name").Get().Int() // name is a string
			reached = true
		})
	})
	if !failed {
		t.Fatal("expected Int extraction of a string to fail")
	}
	if reached {
		t.Fatal("expected the test body to stop at the failed extraction")
	}
}

func TestJSONExt_NoneTreatsNullAsValue(t *testing.T) {
	env := newJSONEnv(t)
	env.Run(t, func(s *jsonSession) {
		s.App.GET("/user").Expect().
			JSON("password").None().
			JSON("address.country").None()
	})

	// A JSON null is a value.
	for _, path := range []string{"name", "deleted_at"} {
		failed, output := dokimetest.FailedOutput(func(t *testing.T) {
			env.Run(t, func(s *jsonSession) {
				s.App.GET("/user").Expect().JSON(path).None()
			})
		})
		if !failed || !strings.Contains(output, "JSON("+path+").None: assert: expected no value, got") {
			t.Errorf("%s: failed = %v, output:\n%s", path, failed, output)
		}
	}
}

func TestJSONExt_IntAcceptsAnyIntegerType(t *testing.T) {
	type userID uint32
	env := newJSONEnv(t)
	env.Run(t, func(s *jsonSession) {
		id := 1
		s.App.GET("/user").Expect().
			JSON("id").Int(id).
			JSON("id").Int(int8(1)).
			JSON("id").Int(uint64(1)).
			JSON("id").Int(userID(1))
	})

	for name, assert := range map[string]func(r *jsonResp){
		"other value":  func(r *jsonResp) { r.JSON("id").Int(uint8(2)) },
		"negative":     func(r *jsonResp) { r.JSON("id").Int(-1) },
		"above int64":  func(r *jsonResp) { r.JSON("id").Int(uint64(math.MaxUint64)) },
		"not a number": func(r *jsonResp) { r.JSON("name").Int(1) },
		"not whole":    func(r *jsonResp) { r.JSON("score").Int(1) },
	} {
		t.Run(name, func(t *testing.T) {
			failed := dokimetest.Failed(func(t *testing.T) {
				env.Run(t, func(s *jsonSession) { assert(s.App.GET("/user").Expect()) })
			})
			if !failed {
				t.Error("expected the Int assertion to fail")
			}
		})
	}
}

func TestJSONExt_FailsOnNonJSONBody(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<html>{"id": 1}</html>`))
	})
	env, err := dokime.NewCustomEnvironment(
		func(_ *testing.T, s *dokime.FactoryContext) *jsonSession {
			return &jsonSession{
				App: httpenv.NewAppOf[*httpenv.DefaultRequest[*jsonResp], *jsonResp](s, h),
			}
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	for name, use := range map[string]func(r *jsonResp){
		"Exists": func(r *jsonResp) { r.JSON("id").Exists() },
		"None":   func(r *jsonResp) { r.JSON("id").None() },
		"Get":    func(r *jsonResp) { r.JSON("id").Get().Int() },
	} {
		t.Run(name, func(t *testing.T) {
			failed, output := dokimetest.FailedOutput(func(t *testing.T) {
				env.Run(t, func(s *jsonSession) { use(s.App.GET("/").Expect()) })
			})
			if !failed || !strings.Contains(output, "decode: the response body is not valid JSON") {
				t.Errorf("failed = %v, output:\n%s", failed, output)
			}
		})
	}
}

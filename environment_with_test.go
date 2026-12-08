package dokime_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
)

type withLimit struct{ perMinute int }

// newLimitEnv creates an environment whose factory reads the withLimit value.
// The handler answers with the limit.
func newLimitEnv(t *testing.T, opts ...dokime.EnvironmentOption) *httpenv.Environment {
	t.Helper()
	env, err := httpenv.New(func(_ *testing.T, c *dokime.FactoryContext) http.Handler {
		limit, _ := dokime.EnvValue[withLimit](c)
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Limit", strings.Repeat("x", limit.perMinute))
		})
	}, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestEnvironmentWith_OptionReplacesValueOfBase(t *testing.T) {
	base := newLimitEnv(t, dokime.WithEnvValue(withLimit{perMinute: 1}))
	strict, err := base.With(dokime.WithEnvValue(withLimit{perMinute: 3}))
	if err != nil {
		t.Fatal(err)
	}

	t.Run("base", func(t *testing.T) {
		base.Run(t, func(s *httpenv.Session) {
			s.App.GET("/").Expect().Header("X-Limit", "x")
		})
	})
	t.Run("strict", func(t *testing.T) {
		strict.Run(t, func(s *httpenv.Session) {
			s.App.GET("/").Expect().Header("X-Limit", "xxx")
		})
	})
}

func TestEnvironmentWith_RunsHooksOfBaseFirst(t *testing.T) {
	var ran []string
	base := newLimitEnv(
		t,
		dokime.WithBeforeEach(func(*httpenv.Session) { ran = append(ran, "base") }),
	)
	variant, err := base.With(
		dokime.WithBeforeEach(func(*httpenv.Session) { ran = append(ran, "variant") }),
	)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("variant", func(t *testing.T) {
		variant.Run(t, func(*httpenv.Session) {})
	})
	t.Run("base", func(t *testing.T) {
		base.Run(t, func(*httpenv.Session) {})
	})

	if got, want := strings.Join(ran, ","), "base,variant,base"; got != want {
		t.Errorf("hooks ran as %q, want %q", got, want)
	}
}

func TestEnvironmentWith_ReturnsErrorOfOption(t *testing.T) {
	base := newLimitEnv(t)
	_, err := base.With(dokime.WithGlobal(nil))
	if err == nil || !strings.Contains(err.Error(), "WithGlobal") {
		t.Errorf("expected the error of the option, got %v", err)
	}
}

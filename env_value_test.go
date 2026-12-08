package dokime_test

import (
	"io"
	"net/http"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
)

type adapterConfig struct{ name string }

type otherConfig struct{}

func TestWithEnvValue_LastValueReachesEverySession(t *testing.T) {
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
		dokime.WithEnvValue(adapterConfig{name: "first"}),
		dokime.WithEnvValue(adapterConfig{name: "second"}),
	)
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *httpenv.Session) {
		check := func(s dokime.Session) {
			t.Helper()
			if v, ok := dokime.EnvValue[adapterConfig](s); !ok || v.name != "second" {
				t.Errorf("EnvValue = %v, %v", v, ok)
			}
		}
		check(s)
		s.Run("sub-test", func(_ *testing.T, s *httpenv.Session) { check(s) })
		s.Concurrent(2, func(_ dokime.TestingT, s *httpenv.Session, _ int) bool {
			check(s)
			return true
		})
		if _, ok := dokime.EnvValue[otherConfig](s); ok {
			t.Error("EnvValue of a type without a value must report false")
		}
	})
}

func TestEnvValue_NilInterfaceValue(t *testing.T) {
	// EnvValue returns a nil interface value and true for a key that WithEnvValue
	// set to nil.
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
		dokime.WithEnvValue[io.Writer](nil),
	)
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *httpenv.Session) {
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("EnvValue panicked: %v", r)
			}
		}()
		v, ok := dokime.EnvValue[io.Writer](s)
		if !ok || v != nil {
			t.Errorf("EnvValue = %v, %v; want nil, true", v, ok)
		}
	})
}

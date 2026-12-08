package dokime_test

import (
	"context"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/fixture"
)

// overrideMixin has methods with the names of methods of SessionBase.
type overrideMixin struct{}

func (overrideMixin) Fixture() string { return "mixin" }

func (overrideMixin) Rand() string { return "mixin" }

func (overrideMixin) Invoke(string, func(ctx context.Context) error) string { return "mixin" }

type overrideSession struct {
	dokime.SessionBase[*overrideSession]
	overrideMixin
}

func TestSessionBase_MixinMethodReplacesBaseMethod(t *testing.T) {
	env, err := dokime.NewCustomEnvironment(func(_ *testing.T, _ *dokime.FactoryContext) *overrideSession {
		return &overrideSession{}
	})
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *overrideSession) {
		if got := s.Fixture(); got != "mixin" {
			t.Errorf("s.Fixture() = %q, want the method of the mixin", got)
		}
		if got := s.Rand(); got != "mixin" {
			t.Errorf("s.Rand() = %q, want the method of the mixin", got)
		}
		if got := s.Invoke("job", nil); got != "mixin" {
			t.Errorf("s.Invoke() = %q, want the method of the mixin", got)
		}
		if s.SessionBase.Rand() == nil {
			t.Error("s.SessionBase.Rand() = nil, want the generator of the session")
		}
		if _, fixtureErr := s.SessionBase.TryFixture[struct{}](fixture.Bare()); fixtureErr == nil {
			t.Error("s.SessionBase.TryFixture for a type without a fixture returned no error")
		}
	})
}

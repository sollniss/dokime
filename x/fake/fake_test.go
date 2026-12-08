package fake_test

import (
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/x/fake"
)

type testSession struct {
	dokime.SessionBase[*testSession]
	fake.FakeMixin
}

func newTestEnv(t *testing.T) *dokime.EnvironmentOf[*testSession] {
	t.Helper()
	env, err := dokime.NewCustomEnvironment(
		func(_ *testing.T, s *dokime.FactoryContext) *testSession {
			return &testSession{FakeMixin: fake.NewFakeMixin(s)}
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestMixin_RepeatsDataForSameTest(t *testing.T) {
	env := newTestEnv(t)

	var first, second string
	env.Run(t, func(s *testSession) { first = s.Fake.Name() })
	env.Run(t, func(s *testSession) { second = s.Fake.Name() })

	if first != second {
		t.Errorf("expected deterministic output, got %q and %q", first, second)
	}
}

func TestMixin_VariesDataAcrossTests(t *testing.T) {
	env := newTestEnv(t)

	var nameA, nameB string
	t.Run("A", func(t *testing.T) {
		env.Run(t, func(s *testSession) { nameA = s.Fake.Name() })
	})
	t.Run("B", func(t *testing.T) {
		env.Run(t, func(s *testSession) { nameB = s.Fake.Name() })
	})

	if nameA == nameB {
		t.Errorf("expected different names for different tests, both got %q", nameA)
	}
}

func TestMixin_SeedsSubTestFromOwnSession(t *testing.T) {
	env := newTestEnv(t)

	// dokimetest.Failed always runs a test with the same name, so the
	// sub-test has the same seed in both runs. With the gofakeit.Faker of the
	// parent, the data of the sub-test depends on the calls of the parent.
	childName := func(parentDraws int) string {
		var name string
		dokimetest.Failed(func(t *testing.T) {
			env.Run(t, func(s *testSession) {
				for range parentDraws {
					s.Fake.Name()
				}
				s.Run("child", func(_ *testing.T, s *testSession) { name = s.Fake.Name() })
			})
		})
		return name
	}
	if a, b := childName(0), childName(3); a == "" || a != b {
		t.Errorf("the sub-test got %q and %q, want the same name", a, b)
	}
}

func TestNew_RepeatsDataForSameTest(t *testing.T) {
	// dokimetest.Failed always runs a test with the same name.
	name := func() (v string) {
		dokimetest.Failed(func(t *testing.T) { v = fake.New(t).Name() })
		return v
	}
	if a, b := name(), name(); a != b {
		t.Errorf("expected deterministic output, got %q and %q", a, b)
	}
}

func TestNew_FakersOfOneTestShareStream(t *testing.T) {
	// If 2 Fakers have their own streams, they give the same UUID.
	if a, b := fake.New(t).UUID(), fake.New(t).UUID(); a == b {
		t.Errorf("2 Fakers of 1 test gave the same UUID %q", a)
	}
}

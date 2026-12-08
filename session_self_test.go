package dokime_test

import (
	"sync/atomic"
	"testing"

	"github.com/sollniss/dokime"
)

// selfSession is a custom session with helpers. SessionBase and each helper
// start as zero values.
type selfSession struct {
	dokime.SessionBase[*selfSession]

	Users  selfUsers
	Admin  selfAdmin
	Tagged selfTagged

	// audit is an unexported named field, as is common in a test package.
	audit selfAudit
}

type selfUsers struct{ dokime.Self[*selfSession] }

type selfAudit struct{ dokime.Self[*selfSession] }

func (u selfUsers) TestName() string { return u.Owner.T().Name() }

// selfAdmin embeds another helper, so dokime must set both Self fields.
type selfAdmin struct {
	dokime.Self[*selfSession]
	selfUsers
}

// selfTagged holds state next to its Self.
type selfTagged struct {
	dokime.Self[*selfSession]

	Tag string
}

func newSelfEnv(t *testing.T, opts ...dokime.EnvironmentOption) *dokime.EnvironmentOf[*selfSession] {
	t.Helper()
	env, err := dokime.NewCustomEnvironment(
		func(*testing.T, *dokime.FactoryContext) *selfSession { return &selfSession{} },
		opts...,
	)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestSelf_PointsAtRootSession(t *testing.T) {
	var hookSaw *selfSession
	env := newSelfEnv(t, dokime.WithBeforeEach(func(s *selfSession) { hookSaw = s.Users.Owner }))

	env.Run(t, func(s *selfSession) {
		if s.T() == nil {
			t.Fatal("SessionBase left zero by the factory must be filled")
		}
		if s.Users.Owner != s || s.Admin.Owner != s || s.Tagged.Owner != s {
			t.Fatal("every Self must point at the root session")
		}
		if s.Admin.selfUsers.Owner != s {
			t.Fatal("a Self inside a nested helper must be tied too")
		}
		if s.audit.Owner != s {
			t.Fatal("a Self in an unexported named field must be tied too")
		}
		if hookSaw != s {
			t.Fatal("BeforeEach must see a tied session")
		}
	})
}

func TestSelf_FollowsSubTests(t *testing.T) {
	newSelfEnv(t).Run(t, func(root *selfSession) {
		root.Run("child", func(t *testing.T, child *selfSession) {
			if child == root {
				t.Fatal("sub-test must get its own session")
			}
			if child.Users.Owner != child || child.Admin.selfUsers.Owner != child {
				t.Fatal("Self must point at the child session")
			}
			if got := child.Users.TestName(); got != t.Name() {
				t.Fatalf("helper reports to %q, want the sub-test %q", got, t.Name())
			}
			child.Run("grandchild", func(t *testing.T, gc *selfSession) {
				if gc.Users.Owner != gc {
					t.Fatal("Self must point at the grandchild session")
				}
			})
		})
		if root.Users.Owner != root {
			t.Fatal("tying a child must not move the parent's Self")
		}
	})
}

func TestSelf_FollowsConcurrentWorkers(t *testing.T) {
	newSelfEnv(t).Run(t, func(root *selfSession) {
		var tied atomic.Int32
		root.Concurrent(4, func(_ dokime.TestingT, w *selfSession, _ int) struct{} {
			if w != root && w.Users.Owner == w && dokime.CoreOf(w) != dokime.CoreOf(root) {
				tied.Add(1)
			}
			return struct{}{}
		})
		if got := tied.Load(); got != 4 {
			t.Fatalf("expected 4 workers tied to their own session, got %d", got)
		}
	})
}

func TestSelf_HelperStateForksWithSession(t *testing.T) {
	newSelfEnv(t).Run(t, func(root *selfSession) {
		root.Tagged.Tag = "parent"
		root.Run("child", func(t *testing.T, child *selfSession) {
			if child.Tagged.Tag != "parent" {
				t.Fatalf("child must inherit helper state, got %q", child.Tagged.Tag)
			}
			child.Tagged.Tag = "child"
		})
		if root.Tagged.Tag != "parent" {
			t.Fatalf("a sub-test's helper state must not leak to the parent, got %q", root.Tagged.Tag)
		}
	})
}

// selfHelperOf is a helper for any session type, so each session type of the
// tests can give its own type as the type parameter.
type selfHelperOf[S any] struct{ dokime.Self[S] }

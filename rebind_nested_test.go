package dokime_test

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/ext"
	"github.com/sollniss/dokime/httpenv"
)

// boundTo records the last session core that dokime bound it to.
type boundTo struct {
	core *dokime.Core
	// binds counts the calls. dokime copies this field, so if each Bind ran
	// once, the value is 1 on the root session and 2 on a child session.
	binds int
}

func (b *boundTo) Bind(_ *testing.T, s *dokime.FactoryContext) {
	b.core = dokime.CoreOf(s)
	b.binds++
}

// nestedSession holds bound fields at each level that the automatic bind must
// reach:
//   - inside a helper
//   - inside a plain struct that holds other fields
//   - through an embedded helper with an unexported name
//   - through unexported named fields
type nestedSession struct {
	dokime.SessionBase[*nestedSession]

	Payments payments
	Apps     struct {
		API   httpenv.App
		Bound boundTo
	}
	Audit audit

	hidden struct{ bound boundTo }
}

type payments struct {
	dokime.Self[*nestedSession]

	App   httpenv.App
	Bound boundTo
}

// audit embeds a helper with an unexported name, so dokime reaches the fields
// of the helper through an unexported embedded field.
type audit struct {
	auditLog
}

type auditLog struct {
	dokime.Self[*nestedSession]

	Bound boundTo
}

func newNestedEnv(t *testing.T) (*dokime.EnvironmentOf[*nestedSession], *atomic.Pointer[dokime.Core]) {
	t.Helper()
	var seen atomic.Pointer[dokime.Core]
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", func(_ http.ResponseWriter, r *http.Request) {
		if s, ok := dokime.SessionFromContext(r.Context()); ok {
			seen.Store(dokime.CoreOf(s))
		}
	})
	env, err := dokime.NewCustomEnvironment(func(_ *testing.T, s *dokime.FactoryContext) *nestedSession {
		sess := &nestedSession{}
		sess.Payments.App = httpenv.NewApp(s, mux)
		sess.Apps.API = httpenv.NewApp(s, mux)
		return sess
	})
	if err != nil {
		t.Fatal(err)
	}
	return env, &seen
}

func (s *nestedSession) checkBound(t *testing.T, want *dokime.Core, generation int) {
	t.Helper()
	if s.Payments.Bound.core != want {
		t.Error("a Bind hook inside a helper must run for the copy")
	}
	if s.Apps.Bound.core != want {
		t.Error("a Bind hook inside a grouping struct must run for the copy")
	}
	if s.Audit.Bound.core != want {
		t.Error("a Bind hook reached through an unexported embedded helper must run for the copy")
	}
	if s.hidden.bound.core != want {
		t.Error("a Bind hook reached through unexported named fields must run for the copy")
	}
	for _, b := range []boundTo{s.Payments.Bound, s.Apps.Bound, s.Audit.Bound, s.hidden.bound} {
		if b.binds != generation {
			t.Errorf("a Bind hook must run once per copy, ran %d times by generation %d", b.binds, generation)
		}
	}
}

// sendsAs returns the session that the handler received.
func sendsAs(app httpenv.App, seen *atomic.Pointer[dokime.Core]) *dokime.Core {
	app.GET("/").Expect().Status(http.StatusOK)
	return seen.Load()
}

func TestRebind_ReachesFieldsInsideValueStructs(t *testing.T) {
	env, seen := newNestedEnv(t)
	env.Run(t, func(root *nestedSession) {
		root.checkBound(t, dokime.CoreOf(root), 1)
		if sendsAs(root.Payments.App, seen) != dokime.CoreOf(root) {
			t.Error("a request through the root's app must carry the root session")
		}

		root.Run("child", func(t *testing.T, child *nestedSession) {
			child.checkBound(t, dokime.CoreOf(child), 2)
			if sendsAs(child.Payments.App, seen) != dokime.CoreOf(child) {
				t.Error("a request through a helper's app must carry the child session")
			}
			if sendsAs(child.Apps.API, seen) != dokime.CoreOf(child) {
				t.Error("a request through a grouping struct's app must carry the child session")
			}
		})
		root.checkBound(t, dokime.CoreOf(root), 1)
		if sendsAs(root.Apps.API, seen) != dokime.CoreOf(root) {
			t.Error("the root's app must stay bound to the root after a sub-test")
		}

		var ok atomic.Int32
		root.Concurrent(3, func(_ dokime.TestingT, w *nestedSession, _ int) struct{} {
			if w.Payments.Bound.core == dokime.CoreOf(w) && w.Apps.Bound.core == dokime.CoreOf(w) &&
				dokime.CoreOf(w) != dokime.CoreOf(root) && w.Apps.Bound.binds == 2 {
				ok.Add(1)
			}
			return struct{}{}
		})
		if got := ok.Load(); got != 3 {
			t.Fatalf("expected 3 workers with nested fields bound, got %d", got)
		}
	})
}

// rebindDataSession holds bound fields. It also holds fields that cannot get
// to a bound value. dokime must copy these fields as data:
//   - a dokime handle that the session holds as a value
//   - a library struct with interface fields and a mutex
//   - a time value
//   - a tree of pointers, slices, and maps that contains its own type
type rebindDataSession struct {
	dokime.SessionBase[*rebindDataSession]

	Payments dokime.UpstreamHandle[string]
	Client   http.Client
	Started  time.Time
	Tree     *rebindNode
	Group    struct {
		Bound boundTo
	}
}

type rebindNode struct {
	Next   *rebindNode
	Kids   []rebindNode
	ByName map[string]*rebindNode
}

func TestRebind_CopiesFieldsWithoutBoundValues(t *testing.T) {
	env, err := dokime.NewCustomEnvironment(func(*testing.T, *dokime.FactoryContext) *rebindDataSession {
		return &rebindDataSession{Started: time.Now(), Tree: &rebindNode{}}
	})
	if err != nil {
		t.Fatalf("fields reaching no bound value must be accepted, got %v", err)
	}
	env.Run(t, func(root *rebindDataSession) {
		root.Run("child", func(t *testing.T, child *rebindDataSession) {
			if child.Started != root.Started || child.Tree != root.Tree {
				t.Error("data fields must be copied unchanged")
			}
			if child.Group.Bound.core != dokime.CoreOf(child) {
				t.Error("a Bind hook inside a grouping struct must run for the copy")
			}
		})
	})
}

// bindingWrapper embeds a boundTo and has its own Bind method. This method must
// call the Bind method of the embedded boundTo, because Go promotes the
// embedded hook. dokime does not run the embedded hook on its own.
type bindingWrapper struct {
	boundTo

	outer *dokime.Core
}

func (w *bindingWrapper) Bind(t *testing.T, s *dokime.FactoryContext) {
	w.outer = dokime.CoreOf(s)
	w.boundTo.Bind(t, s)
}

// promotingWrapper embeds a boundTo and has no Bind method. The promoted Bind
// method must run only once.
type promotingWrapper struct {
	boundTo

	Name string
}

type rebindPromotionSession struct {
	dokime.SessionBase[*rebindPromotionSession]

	Declares bindingWrapper
	Promotes promotingWrapper
}

func TestRebind_BindFollowsMethodPromotion(t *testing.T) {
	env, err := dokime.NewCustomEnvironment(func(*testing.T, *dokime.FactoryContext) *rebindPromotionSession {
		return &rebindPromotionSession{}
	})
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(root *rebindPromotionSession) {
		root.Run("child", func(t *testing.T, child *rebindPromotionSession) {
			if child.Declares.outer != dokime.CoreOf(child) || child.Declares.core != dokime.CoreOf(child) {
				t.Error("an outer Bind must run, and reach the embedded one through its own call")
			}
			if child.Declares.binds != 2 {
				t.Errorf(
					"an embedded Bind called by the outer's must not run again, ran %d times",
					child.Declares.binds,
				)
			}
			if child.Promotes.core != dokime.CoreOf(child) || child.Promotes.binds != 2 {
				t.Errorf("a promoted Bind must run once as the outer's, ran %d times", child.Promotes.binds)
			}
		})
	})
}

// derivedSession has a field that only a WithRebind function can set.
type derivedSession struct {
	dokime.SessionBase[*derivedSession]

	Users selfHelperOf[*derivedSession]
	App   httpenv.App
	Bound boundTo
	Depth int
}

func TestWithRebind_ReceivesReboundChildAndImmediateParent(t *testing.T) {
	env, err := dokime.NewCustomEnvironment(
		func(_ *testing.T, s *dokime.FactoryContext) *derivedSession {
			return &derivedSession{App: httpenv.NewApp(s, http.NotFoundHandler())}
		},
		dokime.WithRebind(func(t *testing.T, child *dokime.FactoryContext, parent, s *derivedSession) *derivedSession {
			if s == parent {
				t.Error("rebound must be a copy of the parent")
			}
			if dokime.CoreOf(s) != dokime.CoreOf(child) {
				t.Error("rebound must carry the session core of the child")
			}
			if s.Bound.core != dokime.CoreOf(child) {
				t.Error("Bind hooks of rebound must already have run")
			}
			if s.Users.Owner != s {
				t.Error("Self fields of rebound must already be tied to it")
			}
			s.Depth = parent.Depth + 1
			return s
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(root *derivedSession) {
		root.Run("child", func(t *testing.T, child *derivedSession) {
			if child.Depth != 1 || child.T() != t || child.Users.Owner != child {
				t.Fatal("the child must be the adjusted rebound session, tied to the sub-test")
			}
			if child.Bound.binds != 2 {
				t.Errorf("a rebind that returns rebound must not bind it again, Bind ran %d times", child.Bound.binds)
			}
			child.App.GET("/").Expect().Status(http.StatusNotFound)
			child.Run("grandchild", func(t *testing.T, gc *derivedSession) {
				// WithRebind receives the child as the parent, not the root.
				if gc.Depth != 2 {
					t.Errorf("grandchild depth = %d, want 2", gc.Depth)
				}
			})
		})
	})
}

func TestWithRebind_ParentCopyIsReboundToChild(t *testing.T) {
	env := newSelfEnv(t, dokime.WithRebind(
		func(_ *testing.T, _ *dokime.FactoryContext, parent, _ *selfSession) *selfSession {
			// The copy keeps the SessionBase of the parent session. dokime
			// must replace that SessionBase.
			cp := *parent
			return &cp
		},
	))
	env.Run(t, func(root *selfSession) {
		root.Run("child", func(t *testing.T, child *selfSession) {
			if child.Users.Owner != child {
				t.Fatal("Self must be tied after an explicit rebind")
			}
			if child.T() != t {
				t.Fatal("SessionBase copied from the parent by an explicit rebind must be rebound to the child")
			}
		})
	})
}

func TestWithRebind_RejectsInvalidFunction(t *testing.T) {
	type sessA struct{ dokime.SessionBase[*sessA] }
	type sessB struct{ dokime.SessionBase[*sessB] }

	for _, tc := range []struct {
		name string
		new  func() error
	}{
		{"nil", func() error {
			_, err := dokime.NewCustomEnvironment(
				func(*testing.T, *dokime.FactoryContext) *sessA { return &sessA{} },
				dokime.WithRebind[*sessA](nil),
			)
			return err
		}},
		{"mismatched session type", func() error {
			_, err := dokime.NewCustomEnvironment(
				func(*testing.T, *dokime.FactoryContext) *sessA { return &sessA{} },
				dokime.WithRebind(func(_ *testing.T, _ *dokime.FactoryContext, _, s *sessB) *sessB { return s }),
			)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.new(); err == nil {
				t.Fatal("expected NewCustomEnvironment to reject the WithRebind function")
			}
		})
	}
}

// rebindLenient holds all fields for which the automatic bind returns an error.
type rebindLenient struct {
	dokime.SessionBase[*rebindLenient]

	Group *struct{ Bound boundTo }
	Apps  []httpenv.App
}

func TestWithRebind_AcceptsShapesAutomaticRebindRejects(t *testing.T) {
	// WithRebind sets the fields that the automatic bind cannot create, so
	// dokime does not check these fields.
	for _, tc := range []struct {
		name string
		new  func() error
	}{
		{"pointer and slice fields", func() error {
			_, err := dokime.NewCustomEnvironment(
				func(*testing.T, *dokime.FactoryContext) *rebindLenient { return &rebindLenient{} },
				dokime.WithRebind(func(_ *testing.T, _ *dokime.FactoryContext, _, s *rebindLenient) *rebindLenient {
					return s
				}),
			)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.new(); err != nil {
				t.Fatalf("expected WithRebind to accept shapes left to it, got %v", err)
			}
		})
	}
}

// staleCore holds the session in a *Core field and has no Bind method, so
// nothing sets the field on a copy.
type staleCore struct {
	core *dokime.Core //nolint:unused // dokime must reject this field.
}

// staleSession holds the session in a field of the interface type Session
// and has no Bind method.
type staleSession struct {
	s dokime.Session //nolint:unused // dokime must reject this field.
}

// refHolder holds the session in an ext.SessionRef, which dokime sets on each
// copy.
type refHolder struct {
	ref ext.SessionRef
}

type (
	staleCoreSession struct {
		dokime.SessionBase[*staleCoreSession]

		Helper staleCore
	}
	staleIfaceSession struct {
		dokime.SessionBase[*staleIfaceSession]

		Helper staleSession
	}
	refSession struct {
		dokime.SessionBase[*refSession]

		Helper refHolder
		Net    ext.Network
	}
)

func TestRebind_RejectsSessionFieldsThatNoHookSets(t *testing.T) {
	_, err := dokime.NewCustomEnvironment(func(*testing.T, *dokime.FactoryContext) *staleCoreSession {
		return &staleCoreSession{}
	})
	if err == nil || !strings.Contains(err.Error(), "Helper.core is a *dokime.Core field") {
		t.Errorf("a *Core field without a Bind hook: got %v, want an error that names the field", err)
	}
	_, err = dokime.NewCustomEnvironment(func(*testing.T, *dokime.FactoryContext) *staleIfaceSession {
		return &staleIfaceSession{}
	})
	if err == nil || !strings.Contains(err.Error(), "Helper.s is a dokime.Session field") {
		t.Errorf("a Session field without a Bind hook: got %v, want an error that names the field", err)
	}
}

func TestRebind_SetsEachSessionRef(t *testing.T) {
	env, err := dokime.NewCustomEnvironment(func(_ *testing.T, c *dokime.FactoryContext) *refSession {
		return &refSession{Net: ext.NetworkFor(c)}
	})
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(root *refSession) {
		if root.Helper.ref.Session() != dokime.CoreOf(root) {
			t.Error("the SessionRef of the root session must hold the root session")
		}
		root.Run("child", func(t *testing.T, child *refSession) {
			if child.Helper.ref.Session() != dokime.CoreOf(child) {
				t.Error("the SessionRef of a copy must hold the session of the copy")
			}
			if _, listenErr := child.Net.Listen("probe"); listenErr != nil {
				t.Errorf("a Network that the session holds must work in a copy: %v", listenErr)
			}
		})
	})
}

package dokime_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
)

func TestRun_PanicsOnHandConstructedT(t *testing.T) {
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("expected a panic for a hand-constructed testing.T")
		}
		if msg, ok := r.(string); !ok || !strings.Contains(msg, "dokimetest.Failed") {
			t.Errorf("panic message should point at dokimetest.Failed, got: %v", r)
		}
	}()
	httpenv.Run(&testing.T{}, nil, func(*httpenv.Session) {})
}

func newEnvErr[S dokime.SessionPointer[T], T any]() error {
	_, err := dokime.NewCustomEnvironment(func(*testing.T, *dokime.FactoryContext) S {
		var zero S
		return zero
	})
	return err
}

type selfBadPointer struct {
	dokime.SessionBase[*selfBadPointer]

	Users *struct{ dokime.Self[*selfBadPointer] }
}

type selfBadOwner struct {
	dokime.SessionBase[*selfBadOwner]

	Users selfUsers // The type parameter of this Self is *selfSession.
}

type selfBadBase struct {
	dokime.SessionBase[*selfSession]
}

type selfBadSlice struct {
	dokime.SessionBase[*selfBadSlice]

	Users []struct{ dokime.Self[*selfBadSlice] }
}

type selfBadMap struct {
	dokime.SessionBase[*selfBadMap]

	Users map[string]*struct{ dokime.Self[*selfBadMap] }
}

type selfBadGrid struct {
	dokime.SessionBase[*selfBadGrid]

	Users [][]selfHelperOf[*selfBadGrid]
}

type selfBadPointerToSlice struct {
	dokime.SessionBase[*selfBadPointerToSlice]

	Users *[]selfHelperOf[*selfBadPointerToSlice]
}

type selfBadChan struct {
	dokime.SessionBase[*selfBadChan]

	Users chan selfHelperOf[*selfBadChan]
}

// selfBadGroupSlice and selfBadGroupPointer put the helper inside a plain
// struct that holds other fields. This struct holds no Self by value itself.
type selfBadGroupSlice struct {
	dokime.SessionBase[*selfBadGroupSlice]

	Group struct {
		Users []selfHelperOf[*selfBadGroupSlice]
	}
}

type selfBadGroupPointer struct {
	dokime.SessionBase[*selfBadGroupPointer]

	Group struct {
		User *selfHelperOf[*selfBadGroupPointer]
	}
}

type rebindBadPointer struct {
	dokime.SessionBase[*rebindBadPointer]

	Group *struct{ App httpenv.App }
}

type rebindBadUnexportedPointer struct {
	dokime.SessionBase[*rebindBadUnexportedPointer]

	group *struct{ Bound boundTo } //nolint:unused // dokime must return an error for this field.
}

type rebindBadPointerApp struct {
	dokime.SessionBase[*rebindBadPointerApp]

	App *httpenv.App
}

type rebindBadArray struct {
	dokime.SessionBase[*rebindBadArray]

	Apps [2]httpenv.App
}

type rebindBadSlice struct {
	dokime.SessionBase[*rebindBadSlice]

	Apps []httpenv.App
}

type rebindBadMap struct {
	dokime.SessionBase[*rebindBadMap]

	Apps map[string]httpenv.App
}

type rebindBadNestedBase struct {
	dokime.SessionBase[*rebindBadNestedBase]

	Helper struct {
		dokime.SessionBase[*rebindBadNestedBase]
	}
}

type rebindBadAmbiguousBind struct {
	dokime.SessionBase[*rebindBadAmbiguousBind]

	// Both embeds 2 types that have a Bind method at the same level, so Go
	// promotes neither method.
	Both struct {
		boundTo
		bindingWrapper
	}
}

type ambiguousHookSession struct {
	dokime.SessionBase[*ambiguousHookSession]

	Group ambiguousGroup
}

// ambiguousGroup embeds 2 helpers with BeforeEach at the same level, so Go
// promotes neither method.
type ambiguousGroup struct {
	hookA
	hookB
}

type hookA struct {
	dokime.Self[*ambiguousHookSession]
}

func (hookA) BeforeEach() {}

type hookB struct {
	dokime.Self[*ambiguousHookSession]
}

func (hookB) BeforeEach() {}

func TestNewCustomEnvironment_RejectsUnbindableSessionType(t *testing.T) {
	cases := []struct {
		name string
		new  func() error
		want string
	}{
		{"pointer helper", newEnvErr[*selfBadPointer], "use a value field"},
		{"wrong owner", newEnvErr[*selfBadOwner], "use dokime.Self[*dokime_test.selfBadOwner]"},
		{"wrong base", newEnvErr[*selfBadBase], "must be the session type itself"},
		{"slice of helpers", newEnvErr[*selfBadSlice], "give each helper and app its own field"},
		{"map of helper pointers", newEnvErr[*selfBadMap], "give each helper and app its own field"},
		{"slice of slices of helpers", newEnvErr[*selfBadGrid], "give each helper and app its own field"},
		{"pointer to a slice of helpers", newEnvErr[*selfBadPointerToSlice], "give each helper and app its own field"},
		{"channel of helpers", newEnvErr[*selfBadChan], "give each helper and app its own field"},
		{"slice inside a grouping struct", newEnvErr[*selfBadGroupSlice], "give each helper and app its own field"},
		{"pointer inside a grouping struct", newEnvErr[*selfBadGroupPointer], "use a value field"},
		{"pointer to a group holding an app", newEnvErr[*rebindBadPointer], "use a value field"},
		{"unexported pointer to a group with a Bind hook", newEnvErr[*rebindBadUnexportedPointer], "use a value field"},
		{"pointer to an app", newEnvErr[*rebindBadPointerApp], "use a value field"},
		{"array of apps", newEnvErr[*rebindBadArray], "give each helper and app its own field"},
		{"slice of apps", newEnvErr[*rebindBadSlice], "give each helper and app its own field"},
		{"map of apps", newEnvErr[*rebindBadMap], "give each helper and app its own field"},
		{"SessionBase inside a field", newEnvErr[*rebindBadNestedBase], "SessionBase belongs on the session itself"},
		{"two embedded Bind hooks", newEnvErr[*rebindBadAmbiguousBind], "more than one field with a Bind method"},
		{"two embedded BeforeEach hooks", newEnvErr[*ambiguousHookSession], "declare BeforeEach on"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.new()
			if err == nil {
				t.Fatal("expected an error at environment construction")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error not actionable, want it to mention %q: %v", tc.want, err)
			}
		})
	}
}

// selfIfaceSession and rebindIfaceSession hold a value behind an interface,
// which the session type does not show. So dokime creates the environment
// without an error. But the first session fails the test.
type selfIfaceSession struct {
	dokime.SessionBase[*selfIfaceSession]

	Any any
}

type rebindIfaceSession struct {
	dokime.SessionBase[*rebindIfaceSession]

	Any any
}

func TestNewCustomEnvironment_ValueBehindInterfaceFailsTest(t *testing.T) {
	t.Run("helper", func(t *testing.T) {
		env, err := dokime.NewCustomEnvironment(func(*testing.T, *dokime.FactoryContext) *selfIfaceSession {
			return &selfIfaceSession{Any: selfHelperOf[*selfIfaceSession]{}}
		})
		if err != nil {
			t.Fatal(err)
		}
		if !dokimetest.Failed(func(t *testing.T) { env.Run(t, func(*selfIfaceSession) {}) }) {
			t.Fatal("a helper held behind an interface must fail the test when the session is built")
		}
	})
	t.Run("app", func(t *testing.T) {
		env, err := dokime.NewCustomEnvironment(func(_ *testing.T, s *dokime.FactoryContext) *rebindIfaceSession {
			return &rebindIfaceSession{Any: struct{ App httpenv.App }{App: httpenv.NewApp(s, http.NotFoundHandler())}}
		})
		if err != nil {
			t.Fatal(err)
		}
		if !dokimetest.Failed(func(t *testing.T) { env.Run(t, func(*rebindIfaceSession) {}) }) {
			t.Fatal("an app held behind an interface must fail the test when the session is built")
		}
	})
}

// factoryContextBinder keeps the FactoryContext of its Bind hook.
type factoryContextBinder struct{ got *dokime.FactoryContext }

func (b *factoryContextBinder) Bind(_ *testing.T, c *dokime.FactoryContext) { b.got = c }

type factoryContextSession struct {
	dokime.SessionBase[*factoryContextSession]

	B factoryContextBinder
}

func TestNewCustomEnvironment_FactoryAndBindShareFactoryContext(t *testing.T) {
	// The factory, a Bind hook, and Core.FactoryContext all see the same
	// FactoryContext of a session.
	var inFactory *dokime.FactoryContext
	env, err := dokime.NewCustomEnvironment(func(_ *testing.T, c *dokime.FactoryContext) *factoryContextSession {
		inFactory = c
		return &factoryContextSession{}
	})
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *factoryContextSession) {
		fc := dokime.CoreOf(s).FactoryContext()
		if s.B.got != fc {
			t.Errorf("Bind hook got %p, want the FactoryContext %p of Core.FactoryContext", s.B.got, fc)
		}
		if inFactory != fc {
			t.Errorf("factory got %p, want the FactoryContext %p of Core.FactoryContext", inFactory, fc)
		}
	})
}

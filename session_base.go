// This file contains [SessionBase], the base of each custom session, and
// [Self], the link from a helper to its session.

package dokime

import (
	"reflect"
	"testing"
)

// SessionBase is the base that a custom session type S embeds. It holds the
// state of the session and adds the methods for tests, also the methods with
// S in their signatures, for example Run. The factory can leave SessionBase at
// its zero value: the environment sets it on the session and on each copy.
//
// The methods of SessionBase come from embedded types, 1 level below
// SessionBase. A session type embeds SessionBase and its mixins at the same
// level:
//
//	type Session struct {
//		dokime.SessionBase[*Session]              // level 1, its methods at level 2
//		httpenv.CallsAs[*httpenv.DefaultResponse] // level 1
//	}
//
// Go selects the method at the level with the smallest number. So a method of
// a mixin replaces the method of SessionBase with the same name, for example
// the Invoke of [github.com/sollniss/dokime/httpenv.CallsAs]. A method of the
// session type itself replaces both. To call the method of SessionBase in
// such a session, select it through the field: s.SessionBase.Invoke.
//
// The methods for tests without S are also methods of [Core]. Protocol
// packages get the Core of the session with [CoreOf].
type SessionBase[S Session] struct {
	// sessionAPI adds the methods for tests that Core also has.
	sessionAPI
	// typedMethods adds the methods with S in their signatures.
	typedMethods[S]
}

// NewSessionBase returns a SessionBase that is bound to the session s. Use it
// for a session that [NewCustomEnvironment] does not create:
//
//	sess := &Session{SessionBase: dokime.NewSessionBase[*Session](s)}
func NewSessionBase[S Session](s Session) SessionBase[S] {
	var b SessionBase[S]
	if c := CoreOf(s); c != nil {
		b.bindSession(c)
	}
	return b
}

// core implements [Session].
func (b SessionBase[S]) core() *Core { return b.sessionAPI.c }

// bindSession implements sessionBound.
func (b *SessionBase[S]) bindSession(core *Core) {
	b.sessionAPI = sessionAPI{c: core}
	b.typedMethods = typedMethods[S]{c: core}
}

func (SessionBase[S]) sessionBaseType() reflect.Type { return reflect.TypeFor[S]() }

type sessionBaseMarker interface{ sessionBaseType() reflect.Type }

// SessionPointer is the type constraint of the custom session type S of
// [NewCustomEnvironment] and [WithRebind]. S is a pointer to a struct T that
// embeds [SessionBase]. Go infers T from S, so a caller never writes either
// type.
type SessionPointer[T any] interface {
	*T
	Session
}

// sessionAPI holds the methods for tests of a session. Core and SessionBase
// both embed it, so each method has 1 declaration and 1 documentation. The
// methods are in the files of their topics, for example Fixture in fixture.go.
// Each method starts with s := api.c and then uses the Core s.
//
// sessionAPI has 3 jobs:
//
//   - It keeps the methods for protocol packages, for example StartSpan,
//     Recorder, and CallsMatching, away from the sessions of the tests. These
//     methods are on *Core, so only Core has them.
//   - It puts the methods for tests 1 level below the mixins of a session.
//     SessionBase and the mixins are at level 1 of the session, so the methods
//     of sessionAPI are at level 2. If 2 methods with the same name are at the
//     same level, Go selects neither method. A call of the method then does
//     not compile: "ambiguous selector". With the methods at level 2, a mixin method
//     replaces the method of sessionAPI. So a new method for tests never breaks
//     a session with a mixin that has a method with the same name.
//   - The documentation tools of Go show the methods of an embedded unexported
//     type as methods of the outer type. So Core and SessionBase both show the
//     methods. An embedded alias or an embedded exported type does not give
//     this result.
//
// For these reasons, SessionBase declares no exported field and no exported
// method.
// TestSessionBase_DeclaresNoExportedIdentifiers checks it. Declare each new
// method for tests on sessionAPI. If the method needs S, declare it on
// typedMethods. Declare a method for protocol packages on *Core. Unexported methods can stay on
// SessionBase, because no type of another package can have the same
// unexported method.
type sessionAPI struct {
	c *Core
}

// typedMethods holds the methods for tests. The signature of each method has
// the session type S. It is at the level of sessionAPI, for the same reasons.
// See [sessionAPI].
type typedMethods[S Session] struct {
	c *Core
}

// Self gives a helper the session that the helper is a field of. Embed Self
// in a helper struct. Hold the helper as a value field of a session that
// [NewCustomEnvironment] creates. The environment sets Owner on the session and
// on each copy for a sub-session or a [SessionBase.Concurrent] worker. So Owner
// is always the session through which the code reached the helper.
//
// A helper can have BeforeEach and AfterEach methods. The environment runs them
// once for each top-level test, on the root session.
type Self[S any] struct {
	// Owner is the session that this helper belongs to.
	Owner S
}

func (Self[S]) selfOwnerType() reflect.Type { return reflect.TypeFor[S]() }

type selfMarker interface{ selfOwnerType() reflect.Type }

// Binder is the hook of a value field of a session that gets its state from
// its session. The environment calls Bind on the session from the factory and
// on each copy, after it binds the [SessionBase], the [Self] fields, and the
// apps. A field that only needs its session embeds [Self] instead.
type Binder interface {
	Bind(t *testing.T, c *FactoryContext)
}

// sessionBound is a value of this package that [sessionShape.tie] binds on each
// copy of the session, before the [Binder] hooks. Only the types of this
// package implement sessionBound.
type sessionBound interface{ bindSession(*Core) }

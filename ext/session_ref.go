package ext

import (
	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/internal/engine"
)

// SessionRef is the session of a session mixin of a protocol package, for
// example httpenv.CallsAs. The mixin holds it in an unexported field and
// reads the session with [SessionRef.Session].
// [dokime.NewCustomEnvironment] sets the session in each SessionRef that a
// session holds by value, also in the copy for a sub-session or a worker. A
// mixin that a test creates itself uses [NewSessionRef].
//
// [dokime.NewCustomEnvironment] rejects a field of the type *Core or
// [dokime.Session] outside a value with a Bind method. Use a SessionRef for such a value.
type SessionRef struct {
	r engine.Ref[dokime.Core]
}

// NewSessionRef returns a SessionRef for the session s. If s is nil,
// NewSessionRef panics.
func NewSessionRef(s dokime.Session) SessionRef {
	c := dokime.CoreOf(s)
	if c == nil {
		panic("ext: a session mixin needs a session")
	}
	return SessionRef{r: engine.NewRef(c)}
}

// Session returns the session. For the methods of the session core, use
// [dokime.CoreOf]. If SessionRef has no session, Session panics.
func (r *SessionRef) Session() dokime.Session {
	c := engine.RefCore(r.r)
	if c == nil {
		panic("ext: a session mixin is not bound: hold it by value in a session that " +
			"dokime.NewCustomEnvironment creates, or create it with the New function of its package, if it has one")
	}
	return c
}

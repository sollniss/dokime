package websocket

import (
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/ext"
)

// ConnsAs adds the Dial and Accept methods to a custom session. The
// connections of these methods return messages of type M, so M can embed
// extensions such as jsonq.JSONExt next to [MessageBase]. Embed ConnsAs as a
// value, not as a pointer. If M does not embed [MessageBase] correctly, the
// first session panics.
type ConnsAs[M MessageMixin] struct {
	s ext.SessionRef
}

// DialMixin is the session mixin with the message type [*DefaultMessage].
type DialMixin = ConnsAs[*DefaultMessage]

// NewDialMixin returns a DialMixin that is bound to s. Use it only for a
// DialMixin outside a session from [dokime.NewCustomEnvironment]. If s is nil
// or has no core, NewDialMixin panics.
func NewDialMixin(s dokime.Session) DialMixin {
	core := dokime.CoreOf(s)
	if core == nil {
		panic("websocket: NewDialMixin requires a session")
	}
	return DialMixin{s: ext.NewSessionRef(core)}
}

// Bind implements [dokime.Binder]. If M is not a valid message type, Bind
// panics.
func (m *ConnsAs[M]) Bind(*testing.T, *dokime.FactoryContext) {
	if err := ext.CheckComposite[M, MessageBase[M], ext.MixinBase[M]](); err != nil {
		panic(err.Error())
	}
}

// Dial sends the handshake and returns the connection. See [Dial].
func (m *ConnsAs[M]) Dial(req Upgrader, opts ...Option) *ConnOf[M] {
	s := dokime.CoreOf(m.s.Session())
	s.Reporter().Helper()
	return dial[M](s, req, opts...)
}

// Accept returns the next connection that the application opened to the
// fake upstream. See [Upstream.Accept].
func (m *ConnsAs[M]) Accept(u *Upstream, opts ...Option) *ConnOf[M] {
	s := dokime.CoreOf(m.s.Session())
	s.Reporter().Helper()
	return accept[M](u, s, opts...)
}

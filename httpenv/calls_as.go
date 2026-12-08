package httpenv

import (
	"context"
	"net/http"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/ext"
)

// CallsAs is a session mixin that gives the response type R to the recorded
// HTTP calls. The extensions of R thus also apply to the outbound requests.
// Embed CallsAs in a custom session. If R does not embed [ResponseBase]
// correctly, the first session panics.
type CallsAs[R ResponseMixin] struct {
	s ext.SessionRef
}

// Bind implements [dokime.Binder]. If R is not a valid response type, Bind
// panics.
func (m *CallsAs[R]) Bind(*testing.T, *dokime.FactoryContext) {
	if err := ext.CheckComposite[R, ResponseBase[R], ext.MixinBase[R]](); err != nil {
		panic(err.Error())
	}
}

// EgressClient returns the HTTP client of the application, as [EgressClientFor]
// does.
func (m *CallsAs[R]) EgressClient() *http.Client {
	return EgressClientFor(m.s.Session())
}

// HTTPUpstream returns the handle of a fake HTTP upstream, as [UpstreamFor]
// does. The calls of the handle have the response type R.
func (m *CallsAs[R]) HTTPUpstream(hostOrName string) *HTTPUpstreamOf[R] {
	s := dokime.CoreOf(m.s.Session())
	s.Reporter().Helper()
	return httpUpstream[R](s, hostOrName)
}

// Egress returns the egress handle of the session, as [EgressFor] does. The
// calls of the handle have the response type R.
func (m *CallsAs[R]) Egress() *EgressOf[R] {
	return &EgressOf[R]{s: dokime.CoreOf(m.s.Session())}
}

// Invoke runs fn as an invocation of the application, as
// the Invoke method of a session does. The calls of the result have the
// response type R.
func (m *CallsAs[R]) Invoke(
	name string,
	fn func(ctx context.Context) error,
	opts ...dokime.InvokeOption,
) *InvocationOf[R] {
	s := dokime.CoreOf(m.s.Session())
	s.Reporter().Helper()
	return &InvocationOf[R]{
		Invocation: s.Invoke(name, fn, opts...),
		t:          s.Reporter(),
	}
}

package toxiproxy

import (
	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/ext"
)

// ProxyMixin adds the Proxy and Dialer methods to a custom session. Embed it as
// a value, not as a pointer. The methods report to the session that calls
// them, also in a sub-session or a [dokime.SessionBase.Concurrent] worker.
type ProxyMixin struct {
	s ext.SessionRef
}

// NewProxyMixin returns a ProxyMixin that is bound to s. Use it only outside a
// session from [dokime.NewCustomEnvironment], because that function binds its
// own mixins. NewProxyMixin does not open a proxy. If s is nil or has no core,
// NewProxyMixin panics.
func NewProxyMixin(s dokime.Session) ProxyMixin {
	return ProxyMixin{s: ext.NewSessionRef(s)}
}

// Proxy returns the named proxy and opens it at its first use. See [ProxyFor].
func (m *ProxyMixin) Proxy(name string) *Proxy {
	s := m.s.Session()
	dokime.CoreOf(s).Reporter().Helper()
	return ProxyFor(s, name)
}

// Dialer returns a dialer for the named proxies. See [DialerFor].
func (m *ProxyMixin) Dialer(names ...string) *Dialer {
	s := m.s.Session()
	dokime.CoreOf(s).Reporter().Helper()
	return DialerFor(s, names...)
}

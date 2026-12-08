package netfault

import (
	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/ext"
)

// NetworkMixin gives a custom session the method Network. Embed it in a
// session that [dokime.NewCustomEnvironment] creates. The function
// [NetworkFor] works without the mixin.
type NetworkMixin struct {
	s ext.SessionRef
}

// Network returns the network of the upstream with the given name, as
// [NetworkFor] does.
func (m *NetworkMixin) Network(name string) *Network {
	dokime.CoreOf(m.s.Session()).Reporter().Helper()
	return NetworkFor(m.s.Session(), name)
}

// This file contains the link between a session tree and its network in
// package engine. The network knows connections, not protocols. Only the
// session knows 2 parts of a test: the cleanup of the top-level test and the
// test that runs now. The session gives these parts to the network.

package dokime

import (
	"reflect"

	"github.com/sollniss/dokime/internal/engine"
)

// activeReporter returns the handle of the test that runs now in the session
// tree of the top-level test s.
func (s *Core) activeReporter() TestingT {
	if s.upstreams != nil {
		if at := s.upstreams.activeT(); at != nil {
			return at
		}
	}
	return s.t
}

type faults = engine.Faults[Core]

// newNetwork creates the network of the session tree of the top-level test
// root. The engine calls it when a package first needs the network.
func newNetwork(root *Core) *engine.Network[Core] {
	f, _ := root.envValues[reflect.TypeFor[*faults]()].(*faults)
	cfg := engine.NetworkConfig[Core]{
		Root:      root,
		Cleanup:   root.t.Cleanup,
		Reporter:  func() engine.Reporter { return root.activeReporter() },
		Upstreams: engine.UpstreamsOf(&root.coreState),
		Faults:    f,
	}
	if root.tree != nil {
		cfg.Tracker = root.tree.dialed
	}
	return engine.NewNetwork(cfg)
}

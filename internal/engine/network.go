// This file contains the network of a session tree: the endpoints on the
// in-process network, the dials to them, and the faults of package netfault.
// It knows connections, not protocols.

package engine

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"reflect"
	"sync"

	"github.com/sollniss/dokime/internal/memnet"
)

// Reporter is the part of dokime.TestingT that the network uses.
type Reporter interface {
	Helper()
	Errorf(format string, args ...any)
}

// FaultNetwork is the fault state of 1 fake upstream in 1 top-level test.
// Package netfault implements it.
type FaultNetwork interface {
	// Attach gives the listener of the server of the fake upstream to the
	// state. The network calls Attach once per server.
	Attach(ln *memnet.Listener)
}

// Faults is the fault configuration of an environment. [EnableFaults] stores
// it in the configuration.
type Faults[C any] struct {
	// names holds the names that netfault.WithFaults gives.
	names []string
	// enabled holds the registered names of the upstreams with faults.
	enabled map[string]bool
	// newNetwork creates the fault state of 1 upstream. root is the core of
	// the top-level test. The network calls newNetwork with its lock held, so
	// newNetwork must not call the network.
	newNetwork func(root *C, name string) FaultNetwork
}

// EnableFaults records the names of the upstreams with faults in the
// configuration. newNetwork creates the fault state of each upstream.
func EnableFaults[C, E any](
	c *Config[C, E], names []string, newNetwork func(root *C, name string) FaultNetwork,
) {
	f := faultsOf(c)
	f.names = append(f.names, names...)
	f.newNetwork = newNetwork
}

// ResolveFaults finds the registered upstream of each name of [EnableFaults].
// A name can be an alias. ResolveFaults must run after all options, because
// an option of netfault can come before the option of its upstream.
func ResolveFaults[C, E any](c *Config[C, E]) error {
	v, ok := LookupConfigValue(c, reflect.TypeFor[*Faults[C]]())
	if !ok {
		return nil
	}
	f := v.(*Faults[C]) //nolint:errcheck // The key is the type.
	if len(f.names) == 0 {
		return nil
	}
	f.enabled = make(map[string]bool, len(f.names))
	for _, name := range f.names {
		canonical, found := c.upstreams.Name(name)
		if !found {
			return fmt.Errorf("dokime: netfault.WithFaults: no upstream has the name %q; registered: %s",
				name, c.upstreams.Registered())
		}
		f.enabled[canonical] = true
	}
	return nil
}

func faultsOf[C, E any](c *Config[C, E]) *Faults[C] {
	return ConfigValue(c, reflect.TypeFor[*Faults[C]](), func() any { return &Faults[C]{} }).(*Faults[C]) //nolint:errcheck // The key is the type.
}

// NetworkConfig holds the values from package dokime that the network of a
// session tree needs.
type NetworkConfig[C any] struct {
	// Root is the core of the top-level test.
	Root *C
	// Cleanup registers a function that runs when the top-level test ends.
	Cleanup func(func())
	// Reporter returns the handle of the test that runs now, for the failure
	// of a dial to a missing host.
	Reporter func() Reporter
	// Upstreams is the namespace of the upstreams of the environment. If it is
	// nil, a name is its own registered name.
	Upstreams *Upstreams
	// Faults is the fault configuration of the environment, or nil.
	Faults *Faults[C]
	// Tracker tracks the connections of the tree, or is nil.
	Tracker *ConnTracker
}

// Network is the network of 1 session tree. The sub-sessions and the workers of
// a top-level test share it.
type Network[C any] struct {
	cfg NetworkConfig[C]

	mu sync.Mutex
	// hosts maps each host of an endpoint to the endpoint. A host can have a
	// port.
	hosts map[string]*Endpoint
	// faultNets holds the fault state of each upstream with faults.
	faultNets map[string]FaultNetwork
}

// NewNetwork returns the network of a session tree.
func NewNetwork[C any](cfg NetworkConfig[C]) *Network[C] {
	return &Network[C]{cfg: cfg, hosts: map[string]*Endpoint{}}
}

// NetworkOf returns the network of the session tree of s. The network starts
// on the first call. If s is in no tree, NetworkOf returns nil.
func NetworkOf[C any](s *Session[C]) *Network[C] {
	tr := s.tree
	if tr == nil {
		return nil
	}
	tr.netOnce.Do(func() { tr.net = tr.newNetwork(tr.root.owner) })
	return tr.net
}

// Endpoint is a server of 1 session tree on the in-process network: the
// server of a fake upstream, or the server of an application. The endpoint
// tracks its dials, so the end of the test closes them and finds the
// connections that stay open.
type Endpoint struct {
	*memnet.Listener

	name    string
	tracker *ConnTracker
}

// SealedEndpoint is the unexported part of the endpoint interface of package
// ext. The interface embeds it, so only [Endpoint] implements that interface.
type SealedEndpoint interface {
	sealedEndpoint()
}

// Name returns the name of the endpoint, or "".
func (e *Endpoint) Name() string { return e.name }

// Dial opens a connection to the endpoint and returns the client end. The
// network and the address appear only in messages.
func (e *Endpoint) Dial(ctx context.Context, network, address string) (net.Conn, error) {
	c, err := e.Listener.Dial(ctx, network, address)
	if err != nil {
		return nil, err
	}
	return e.tracker.Track(c, address), nil
}

// DialTLS opens a connection as Dial does, but the server end is a TLS
// server. The caller starts TLS on the client end.
func (e *Endpoint) DialTLS(ctx context.Context, network, address string, server *tls.Config) (net.Conn, error) {
	c, err := e.Listener.DialTLS(ctx, network, address, server)
	if err != nil {
		return nil, err
	}
	return e.tracker.Track(c, address), nil
}

func (*Endpoint) sealedEndpoint() {}

// Listen opens an endpoint with the name. A dial to one of the hosts reaches
// it. The listener closes when the top-level test ends.
func (n *Network[C]) Listen(name string, hosts []string) (*Endpoint, error) {
	addr := "example.com"
	switch {
	case len(hosts) > 0:
		addr = hosts[0]
	case name != "":
		addr = name
	}
	ep := &Endpoint{Listener: memnet.NewListener(memnet.Addr(addr)), name: name, tracker: n.cfg.Tracker}

	n.mu.Lock()
	defer n.mu.Unlock()
	for _, h := range hosts {
		if h == "" {
			return nil, errors.New("dokime: listen: a host must not be empty")
		}
		if other, dup := n.hosts[h]; dup {
			return nil, fmt.Errorf("dokime: listen: the host %q already belongs to the endpoint %q", h, other.name)
		}
	}
	for _, h := range hosts {
		n.hosts[h] = ep
	}
	if canonical, ok := n.faultName(name); ok {
		n.faultNetworkLocked(canonical).Attach(ep.Listener)
	}
	n.cfg.Cleanup(func() { _ = ep.Close() })
	return ep, nil
}

// Dial dials the endpoint of the address. A dial to an address without an
// endpoint fails the test and returns the DNS error of a missing host.
func (n *Network[C]) Dial(ctx context.Context, network, address string) (net.Conn, error) {
	ep, ok := n.lookup(address)
	if !ok {
		host := address
		if h, _, err := net.SplitHostPort(address); err == nil {
			host = h
		}
		rt := n.cfg.Reporter()
		rt.Helper()
		rt.Errorf("dokime: network: dial %s %s: no endpoint has this host", network, address)
		return nil, &net.OpError{
			Op:  "dial",
			Net: network,
			Err: &net.DNSError{Err: "no such host", Name: host, IsNotFound: true},
		}
	}
	return ep.Dial(ctx, network, address)
}

// Track counts a connection of the tree until it closes.
func (n *Network[C]) Track(c net.Conn, address string) net.Conn {
	return n.cfg.Tracker.Track(c, address)
}

// TrackDial returns a dial function that tracks the connections of dial. A
// nil dial is the dial of [net.Dialer].
func (n *Network[C]) TrackDial(
	dial func(ctx context.Context, network, address string) (net.Conn, error),
) func(ctx context.Context, network, address string) (net.Conn, error) {
	if n.cfg.Tracker == nil && dial == nil {
		return (&net.Dialer{}).DialContext
	}
	return n.cfg.Tracker.WrapDial(dial)
}

// TrackIdle registers a transport whose idle connections the end of the test
// closes.
func (n *Network[C]) TrackIdle(t interface{ CloseIdleConnections() }) {
	n.cfg.Tracker.AddTransport(t)
}

// Fault returns the fault state of the upstream with the name. If
// netfault.WithFaults did not name the upstream, Fault returns an error.
func (n *Network[C]) Fault(name string) (FaultNetwork, error) {
	canonical := name
	if n.cfg.Upstreams != nil {
		u, ok := n.cfg.Upstreams.Name(name)
		if !ok {
			return nil, fmt.Errorf("netfault: no upstream has the name %q; registered: %s",
				name, n.cfg.Upstreams.Registered())
		}
		canonical = u
	}
	if f := n.cfg.Faults; f == nil || !f.enabled[canonical] {
		return nil, fmt.Errorf(
			"netfault: the upstream %q has no faults: add netfault.WithFaults(%q) to the environment",
			canonical, canonical,
		)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.faultNetworkLocked(canonical), nil
}

// lookup returns the endpoint for the address of a dial. A host with the port
// wins over the host alone.
func (n *Network[C]) lookup(address string) (*Endpoint, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if ep, ok := n.hosts[address]; ok {
		return ep, true
	}
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return nil, false
	}
	ep, ok := n.hosts[host]
	return ep, ok
}

// faultName returns the registered name of the upstream with faults for the
// name of an endpoint.
func (n *Network[C]) faultName(name string) (string, bool) {
	f := n.cfg.Faults
	if name == "" || f == nil || len(f.enabled) == 0 {
		return "", false
	}
	canonical := name
	if u, ok := n.cfg.Upstreams.Name(name); ok {
		canonical = u
	}
	return canonical, f.enabled[canonical]
}

// faultNetworkLocked returns the fault state of the upstream with the name
// and creates it on the first call. The caller holds n.mu.
func (n *Network[C]) faultNetworkLocked(name string) FaultNetwork {
	if fn, ok := n.faultNets[name]; ok {
		return fn
	}
	if n.faultNets == nil {
		n.faultNets = map[string]FaultNetwork{}
	}
	fn := n.cfg.Faults.newNetwork(n.cfg.Root, name)
	n.faultNets[name] = fn
	return fn
}

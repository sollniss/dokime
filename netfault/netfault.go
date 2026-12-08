package netfault

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/internal/engine"
)

// WithFaults enables the faults for the upstreams with the given names. A name
// can be the name or an alias of an upstream of any protocol. The host of an
// upstream of [github.com/sollniss/dokime/httpenv.WithUpstream] is an
// alias. If no upstream has a name, the function that creates the environment
// returns an error.
func WithFaults(names ...string) dokime.EnvironmentOption {
	return dokime.EnvironmentOptionFunc(func(c *dokime.EnvironmentConfig) error {
		engine.EnableFaults(engine.ConfigOf[dokime.Core, dokime.EnvironmentConfig](c), names, newFaultNetwork)
		return nil
	})
}

// Network is the network between the application and 1 fake upstream, for the
// session that [NetworkFor] got it for. The faults that the session adds end
// when the test of the session ends. When the top-level test ends, the network
// resets its open connections. A failure in a [dokime.SessionBase.Concurrent]
// worker stops only that worker.
type Network struct {
	n *network
	s *dokime.Core
}

// NetworkFor returns the network of the fake upstream with the name. It works
// with every [dokime.Session], also in a factory and in a hook. If [WithFaults]
// did not name the upstream, NetworkFor fails the test and stops it.
func NetworkFor(s dokime.Session, name string) *Network {
	core := dokime.CoreOf(s)
	report := core.Reporter()
	report.Helper()
	n, err := engine.NetworkOf(engine.Of[dokime.Core](core)).Fault(name)
	if err != nil {
		report.Fatal(err)
	}
	return &Network{n: n.(*network), s: core} //nolint:errcheck // newFaultNetwork creates only *network values.
}

// Name returns the name of the upstream.
func (nw *Network) Name() string { return nw.n.name }

// Add starts a fault with the effects on all connections: each open connection
// at its current offset, and each new connection. The fault stays until
// [Fault.Remove] or until the test of the session ends. If an effect is not
// valid, Add fails the test and stops it.
func (nw *Network) Add(effects ...Effect) *Fault {
	report := nw.s.Reporter()
	report.Helper()
	return nw.add(nil, effects)
}

// On returns a selection of the connections that all selectors select. Its
// Add method adds a fault only on these connections.
func (nw *Network) On(selectors ...Selector) *Selection {
	return &Selection{nw: nw, selectors: selectors}
}

// Selection is a part of the connections of a [Network].
type Selection struct {
	nw        *Network
	selectors []Selector
}

// Add starts a fault with the effects on the selected connections, as
// [Network.Add] does on all connections.
func (sel *Selection) Add(effects ...Effect) *Fault {
	report := sel.nw.s.Reporter()
	report.Helper()
	return sel.nw.add(sel.selectors, effects)
}

// Down starts an outage. Each dial then fails with ECONNREFUSED. Down also
// closes the upstream end of the open connections, as the operating system
// does when the upstream process stops: the client reads the rest and then
// [io.EOF], or gets ECONNRESET if the upstream had unread bytes. The outage
// continues until [Outage.Restore] or until the test of the session ends. If
// more than 1 outage is open, the upstream stays down until every outage ends.
func (nw *Network) Down() *Outage {
	n := nw.n
	n.mu.Lock()
	n.down++
	n.recordLocked(Event{What: "down"})
	n.mu.Unlock()
	n.closeServers()
	o := &Outage{n: n}
	nw.s.T().Cleanup(o.Restore)
	return o
}

// History returns the events of the network in their order. The events have
// these kinds:
//
//   - started faults
//   - resets
//   - closes
//   - blackholes
//   - refused dials
//   - outages
func (nw *Network) History() []Event { return nw.n.history() }

func (nw *Network) add(selectors []Selector, effects []Effect) *Fault {
	report := nw.s.Reporter()
	report.Helper()
	if len(effects) == 0 {
		report.Fatal("netfault: Add needs at least 1 effect")
	}
	for _, e := range effects {
		if err := e.validate(); err != nil {
			report.Fatal(err)
		}
	}
	for _, s := range selectors {
		if s.err != nil {
			report.Fatal(s.err)
		}
		if s.kind == 0 {
			report.Fatal("netfault: the zero Selector is not valid")
		}
	}
	n := nw.n
	n.mu.Lock()
	n.nextFault++
	f := &Fault{
		n:         n,
		id:        n.nextFault,
		effects:   slices.Clone(effects),
		selectors: slices.Clone(selectors),
	}
	n.faults = append(n.faults, f)
	for _, c := range n.conns {
		if !c.dirs[0].cut || !c.dirs[1].cut {
			c.consider(f)
		}
	}
	n.mu.Unlock()
	nw.s.T().Cleanup(f.Remove)
	return f
}

// Fault is a fault that [Network.Add] or [Selection.Add] started.
type Fault struct {
	n         *network
	id        int
	effects   []Effect
	selectors []Selector
	removed   bool
}

// Remove ends the fault. Bytes that are already on the way keep their
// arrival. A second call has no effect.
func (f *Fault) Remove() {
	n := f.n
	n.mu.Lock()
	defer n.mu.Unlock()
	if f.removed {
		return
	}
	f.removed = true
	for i, g := range n.faults {
		if g == f {
			n.faults = append(n.faults[:i:i], n.faults[i+1:]...)
			break
		}
	}
	n.recordLocked(Event{What: "fault " + f.label() + " ends"})
}

func (f *Fault) label() string {
	parts := make([]string, len(f.effects))
	for i, e := range f.effects {
		parts[i] = e.String()
	}
	return "#" + strconv.Itoa(f.id) + " (" + strings.Join(parts, ", ") + ")"
}

// Outage is an outage that [Network.Down] started.
type Outage struct {
	n        *network
	restored bool
}

// Restore ends the outage. A second call has no effect.
func (o *Outage) Restore() {
	n := o.n
	n.mu.Lock()
	defer n.mu.Unlock()
	if o.restored {
		return
	}
	o.restored = true
	n.down--
	if n.down == 0 {
		n.recordLocked(Event{What: "restore"})
	}
}

// Event is 1 thing that the faults of a network did.
type Event struct {
	// At is the time of the event since the start of the network, on the fake
	// clock in a bubble. For a reset or a close, it is the time when it
	// arrives.
	At time.Duration
	// Conn is the number of the connection, from 1. It is 0 for an event of
	// the whole network.
	Conn int
	// Dir and Offset are the direction and the offset of a reset, a close,
	// or a blackhole.
	Dir    Direction
	Offset int64
	// What says what happened, for example "reset".
	What string
}

func (e Event) String() string {
	var b strings.Builder
	b.WriteByte('+')
	b.WriteString(e.At.String())
	if e.Conn > 0 {
		b.WriteString(" conn ")
		b.WriteString(strconv.Itoa(e.Conn))
	}
	if e.Dir != 0 {
		b.WriteByte(' ')
		b.WriteString(e.Dir.String())
		b.WriteString(" at byte ")
		b.WriteString(strconv.FormatInt(e.Offset, 10))
	}
	b.WriteString(": ")
	b.WriteString(e.What)
	return b.String()
}

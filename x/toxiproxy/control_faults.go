package toxiproxy

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
)

// FaultControl is the handle for the toxics that 1 Add call applied. Its
// methods return errors. If you do not call Remove, the cleanup of the test
// that added the fault removes it.
type FaultControl struct {
	proxy *sharedProxy
	name  string
	names []string

	mu     sync.Mutex
	active bool
}

// Name returns the name of the fault. The name is unique in its proxy.
func (f *FaultControl) Name() string { return f.name }

// Names returns the names of the toxics on the Toxiproxy server. If the fault
// has 1 toxic, that toxic has the name of the fault. In a group, each toxic
// has the fault name and the suffix ".N", where N is the position of the
// toxic, from 1.
func (f *FaultControl) Names() []string { return slices.Clone(f.names) }

// Remove removes the toxics of the fault. After Remove returns nil, later
// calls to Remove do nothing. If Remove fails, the cleanup calls it again.
// After the proxy closes, Remove does nothing.
func (f *FaultControl) Remove() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.removeLocked()
}

func (f *FaultControl) removeLocked() error {
	sp := f.proxy
	if !f.active || sp.isClosed() {
		return nil
	}
	var errs []error
	for _, name := range f.names {
		if err := sp.backend.RemoveToxic(name); err != nil {
			errs = append(errs, err)
		}
	}
	err := errors.Join(errs...)
	sp.record(Event{Kind: EventRemove, Fault: f.name, Err: err})
	if err != nil {
		return sp.wrap("remove "+f.name, err)
	}
	f.active = false
	return nil
}

// Add applies 1 or more toxics as 1 fault. When the test of the handle ends,
// the cleanup removes the fault. If the backend rejects a toxic of a group,
// Add rolls back the whole group.
func (p *Control) Add(toxics ...Toxic) (*FaultControl, error) {
	p.t.Helper()
	sp := p.proxy
	if len(toxics) == 0 {
		return nil, sp.wrap("add", fmt.Errorf("%w: at least one toxic is required", ErrInvalidToxic))
	}
	frozen := make([]Toxic, len(toxics))
	for i, toxic := range toxics {
		t, err := toxic.freeze()
		if err != nil {
			return nil, sp.wrap("add", fmt.Errorf("%w: %w", ErrInvalidToxic, err))
		}
		frozen[i] = t
	}
	sp.mu.Lock()
	if sp.closed {
		sp.mu.Unlock()
		return nil, sp.wrap("add", ErrClosed)
	}
	sp.nextID++
	name := "fault-" + strconv.FormatUint(sp.nextID, 10)
	sp.mu.Unlock()

	fault := &FaultControl{proxy: sp, name: name, names: toxicNames(name, len(frozen)), active: true}
	// Register the cleanup first, because the response can fail to arrive
	// after the backend applied the request.
	fault.mu.Lock()
	defer fault.mu.Unlock()
	p.t.Cleanup(func() {
		if err := fault.Remove(); err != nil {
			p.t.Errorf("toxiproxy: cleanup: %v", err)
		}
	})
	for i, toxic := range frozen {
		if err := sp.backend.AddToxic(fault.names[i], toxic); err != nil {
			sp.record(Event{Kind: EventAdd, Fault: name, Toxics: frozen, Err: err})
			return nil, errors.Join(sp.wrap("add "+name, err), fault.removeLocked())
		}
	}
	sp.record(Event{Kind: EventAdd, Fault: name, Toxics: frozen})
	return fault, nil
}

func toxicNames(fault string, n int) []string {
	if n == 1 {
		return []string{fault}
	}
	names := make([]string, n)
	for i := range names {
		names[i] = fault + "." + strconv.Itoa(i+1)
	}
	return names
}

// OutageControl is the handle for the outage of 1 Down call. Its methods
// return errors. The proxy counts the open outages and listens again only
// after every outage ends.
type OutageControl struct {
	proxy  *sharedProxy
	active bool // The proxy.outageMu lock guards this field.
}

// Restore ends this outage. After Restore returns nil, later calls to Restore
// do nothing. If Restore fails, the cleanup calls it again. After the proxy
// closes, Restore does nothing. If another process took the port during the
// outage, Restore can fail.
func (o *OutageControl) Restore() error {
	sp := o.proxy
	sp.outageMu.Lock()
	defer sp.outageMu.Unlock()
	return o.restoreLocked()
}

func (o *OutageControl) restoreLocked() error {
	sp := o.proxy
	if !o.active || sp.isClosed() {
		return nil
	}
	if sp.outages == 1 {
		if err := sp.backend.SetEnabled(true); err != nil {
			sp.record(Event{Kind: EventRestore, Outages: sp.outages, Err: err})
			return sp.wrap("restore", err)
		}
	}
	sp.outages--
	o.active = false
	sp.record(Event{Kind: EventRestore, Outages: sp.outages})
	return nil
}

// Down stops the listener of the proxy and closes its connections. The outage
// continues until Restore, or until the test of the handle ends.
func (p *Control) Down() (*OutageControl, error) {
	p.t.Helper()
	sp := p.proxy
	sp.outageMu.Lock()
	defer sp.outageMu.Unlock()
	if sp.isClosed() {
		return nil, sp.wrap("down", ErrClosed)
	}
	outage := &OutageControl{proxy: sp, active: true}
	sp.outages++
	p.t.Cleanup(func() {
		if err := outage.Restore(); err != nil {
			p.t.Errorf("toxiproxy: cleanup: %v", err)
		}
	})
	// Stop the listener even if another outage is open. If the response to a
	// restore did not arrive, the proxy can listen while the count shows an
	// outage.
	if err := sp.backend.SetEnabled(false); err != nil {
		sp.record(Event{Kind: EventDown, Outages: sp.outages, Err: err})
		return nil, errors.Join(sp.wrap("down", err), outage.restoreLocked())
	}
	sp.record(Event{Kind: EventDown, Outages: sp.outages})
	return outage, nil
}

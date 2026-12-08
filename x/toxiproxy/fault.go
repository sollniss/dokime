package toxiproxy

import (
	"github.com/sollniss/dokime"
)

// Fault is the fail-fast handle for the toxics that 1 Add call applied.
type Fault struct {
	control *FaultControl
	report  dokime.TestingT
}

// Name returns the name of the fault. The name is unique in its proxy.
func (f *Fault) Name() string { return f.control.Name() }

// Names returns the names of the toxics on the Toxiproxy server. See
// [FaultControl.Names].
func (f *Fault) Names() []string { return f.control.Names() }

// Control returns the control for the same fault.
func (f *Fault) Control() *FaultControl { return f.control }

// Remove removes the toxics of the fault. If the removal fails, Remove fails
// the bound test or worker and stops it. After a successful Remove call, later
// calls do nothing.
func (f *Fault) Remove() {
	f.report.Helper()
	if err := f.control.Remove(); err != nil {
		f.report.Fatal(err)
	}
}

// Outage is the fail-fast handle for the outage of 1 Down call.
type Outage struct {
	control *OutageControl
	report  dokime.TestingT
}

// Control returns the control for the same outage.
func (o *Outage) Control() *OutageControl { return o.control }

// Restore ends the outage. If the restore fails, Restore fails the bound test
// or worker and stops it. After a successful Restore call, later calls do
// nothing.
func (o *Outage) Restore() {
	o.report.Helper()
	if err := o.control.Restore(); err != nil {
		o.report.Fatal(err)
	}
}

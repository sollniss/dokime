package toxiproxy

import (
	"context"
	"net"
	"testing"

	"github.com/sollniss/dokime"
)

// Proxy is the fail-fast handle for 1 TCP proxy. Its methods do not return
// errors. If an operation fails, the handle fails the bound test and stops it.
// In a [dokime.SessionBase.Concurrent] worker, it stops only that worker. Use
// [Proxy.Control] on goroutines that are not test goroutines.
type Proxy struct {
	// name is the registry name, not the name on the Toxiproxy server.
	name    string
	control *Control
	report  dokime.TestingT
}

// Field returns a Proxy for the named upstream of the registry, for use as a
// field of a custom session. Every sub-session and every worker gets a copy of
// the field that reports to its own session.
func Field(name string) Proxy {
	return Proxy{name: name}
}

// Bind implements [dokime.Binder]. After Bind, the handle reports to the
// session of c. When the test of that session ends, the cleanup removes the
// faults that the handle added.
func (p *Proxy) Bind(t *testing.T, c *dokime.FactoryContext) {
	switch {
	case p.control != nil:
		p.control = p.control.ForTest(t)
	case p.name != "":
		p.control = ControlFor(c, p.name)
	default:
		return
	}
	p.report = dokime.CoreOf(c).Reporter()
}

// New starts a proxy that forwards to the upstream address, which is a TCP
// address in the form "host:port". If the start fails, New fails t and stops
// it. When t ends, the cleanup closes the proxy and removes its faults. When
// New returns, the listener is open, but New does not check that the upstream
// is available.
func New(t *testing.T, upstream string, opts ...Option) *Proxy {
	t.Helper()
	control, err := NewControl(t, upstream, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return &Proxy{control: control, report: t}
}

// Control returns the control for the same proxy and the same test.
func (p *Proxy) Control() *Control { return p.control }

// Name returns the unique name of the proxy on the Toxiproxy server, not the
// registry name.
func (p *Proxy) Name() string { return p.control.Name() }

// Addr returns the address that the application dials. [WithAddress] can
// change this address.
func (p *Proxy) Addr() string { return p.control.Addr() }

// ListenAddr returns the listen address on the network of the Toxiproxy
// server.
func (p *Proxy) ListenAddr() string { return p.control.ListenAddr() }

// Upstream returns the upstream address on the network of the Toxiproxy
// server.
func (p *Proxy) Upstream() string { return p.control.Upstream() }

// History returns every control change that the package tried until now.
func (p *Proxy) History() []Event { return p.control.History() }

// ForTest returns a handle that uses t for its reports and for the cleanup of
// its new faults. In a dokime environment, use [ProxyFor] or [ProxyMixin],
// because those handles report to the correct worker.
func (p *Proxy) ForTest(t *testing.T) *Proxy {
	return &Proxy{control: p.control.ForTest(t), report: t}
}

// DialContext ignores the address and always dials the proxy. See
// [Control.DialContext].
func (p *Proxy) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	return p.control.DialContext(ctx, network, address)
}

// Dial calls DialContext for TCP. Use it with grpc.WithContextDialer.
func (p *Proxy) Dial(ctx context.Context, address string) (net.Conn, error) {
	return p.control.Dial(ctx, address)
}

// Add applies 1 or more toxics as 1 fault. The fault stays active until
// [Fault.Remove] or until the cleanup of the bound test. If Add cannot apply
// the fault, it fails the bound test and stops it.
func (p *Proxy) Add(toxics ...Toxic) *Fault {
	p.report.Helper()
	control, err := p.control.Add(toxics...)
	if err != nil {
		p.report.Fatal(err)
	}
	return &Fault{control: control, report: p.report}
}

// Down stops the listener of the proxy and closes its connections. The outage
// continues until [Outage.Restore] or until the bound test ends. If more than 1
// outage is open, the proxy stays down until every outage ends. If Down cannot
// start the outage, it fails the bound test and stops it.
func (p *Proxy) Down() *Outage {
	p.report.Helper()
	control, err := p.control.Down()
	if err != nil {
		p.report.Fatal(err)
	}
	return &Outage{control: control, report: p.report}
}

// During applies the toxics while fn runs. If During cannot add the toxics, it
// fails the test and stops it before fn runs.
//
// When fn returns, panics, or calls FailNow, During removes the toxics. If the
// removal fails, During fails the test. The test stops only if fn returned. The
// cleanup retries a failed removal.
func (p *Proxy) During(fn func(), toxics ...Toxic) {
	p.report.Helper()
	if fn == nil {
		p.report.Fatal("toxiproxy: During callback must not be nil")
	}
	fault := p.Add(toxics...)
	runScope(p.report, fault.control.Remove, fn)
}

// WhileDown runs fn during an outage. It handles errors and panics in the same
// way as [Proxy.During]. The outages that other calls started stay open after
// fn.
func (p *Proxy) WhileDown(fn func()) {
	p.report.Helper()
	if fn == nil {
		p.report.Fatal("toxiproxy: WhileDown callback must not be nil")
	}
	outage := p.Down()
	runScope(p.report, outage.control.Restore, fn)
}

func runScope(report dokime.TestingT, release func() error, fn func()) {
	report.Helper()
	returned := false
	defer func() {
		if err := release(); err != nil {
			if returned {
				report.Fatal(err)
			} else {
				// Keep the panic or the FailNow of the function. report.Fatal
				// calls runtime.Goexit a second time, but report.Error does
				// not.
				report.Error(err)
			}
		}
	}()
	fn()
	returned = true
}

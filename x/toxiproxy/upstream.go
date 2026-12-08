package toxiproxy

import (
	"errors"
	"fmt"
	"testing"

	"github.com/sollniss/dokime"
)

// WithUpstream registers a named proxy for a fixed upstream address. The proxy
// opens once for each top-level test, at the first call to [ProxyFor], [AddrFor],
// or [DialerFor]. It closes when that test ends.
func WithUpstream(name, upstream string, opts ...Option) dokime.EnvironmentOption {
	return dokime.EnvironmentOptionFunc(func(c *dokime.EnvironmentConfig) error {
		if err := validateDialAddress(upstream); err != nil {
			return fmt.Errorf("toxiproxy: upstream %q: %w", name, err)
		}
		return WithUpstreamFunc(name, func(*testing.T, *dokime.UpstreamContext) (string, error) {
			return upstream, nil
		}, opts...).Apply(c)
	})
}

// WithUpstreamFunc is like [WithUpstream], but the upstream function returns
// the upstream address once for each top-level test, before the proxy starts.
// The proxy closes before the upstream closes.
func WithUpstreamFunc(
	name string,
	upstream func(*testing.T, *dokime.UpstreamContext) (string, error),
	opts ...Option,
) dokime.EnvironmentOption {
	return dokime.EnvironmentOptionFunc(func(c *dokime.EnvironmentConfig) error {
		if upstream == nil {
			return errors.New("toxiproxy: upstream factory must not be nil")
		}
		cfg, err := configure(opts)
		if err != nil {
			return err
		}
		return dokime.WithUpstream(name, func(t *testing.T, uc *dokime.UpstreamContext) (*Control, error) {
			if dokime.CoreOf(uc.Session()).InBubble() {
				return nil, errors.New("toxiproxy: real TCP requires Run, not RunInBubble")
			}
			target, targetErr := upstream(t, uc)
			if targetErr != nil {
				return nil, fmt.Errorf("toxiproxy: resolve upstream %q: %w", name, targetErr)
			}
			return openProxy(t, target, cfg)
		}).Apply(c)
	})
}

// ProxyFor returns the named proxy and opens it at its first use. The handle
// reports to the session that calls ProxyFor. When the test of that session
// ends, the cleanup removes the faults that the handle added.
func ProxyFor(s dokime.Session, name string) *Proxy {
	core := dokime.CoreOf(s)
	core.Reporter().Helper()
	return &Proxy{control: ControlFor(core, name), report: core.Reporter()}
}

// ControlFor is [ProxyFor] for the control. If the registry does not have the
// name, ControlFor panics. If the proxy cannot open, ControlFor fails the test
// and stops the test or the worker. [ProxyFor], [AddrFor], and [DialerFor] fail in
// the same way. To get the start errors as return values, use [NewControl].
func ControlFor(s dokime.Session, name string) *Control {
	core := dokime.CoreOf(s)
	core.Reporter().Helper()
	return core.Upstream[*Control](name).Ref.ForTest(core.T())
}

// AddrFor returns the address of the named proxy. Use it in a factory that needs
// only the address.
func AddrFor(s dokime.Session, name string) string {
	core := dokime.CoreOf(s)
	core.Reporter().Helper()
	return ProxyFor(core, name).Addr()
}

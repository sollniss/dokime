package toxiproxy

import (
	"context"
	"fmt"
	"net"

	"github.com/sollniss/dokime"
)

// Dialer routes each dial by its address. A dial to the upstream of a proxy
// goes through that proxy. Every other dial goes directly to its address.
// So 1 transport can serve the whole application. Every request keeps its URL,
// its Host, and its TLS server name. The dialer treats all loopback hosts as
// equal, so "localhost:5432" matches the upstream "127.0.0.1:5432".
type Dialer struct {
	routes map[string]*Control
	direct net.Dialer
}

// NewDialer returns a dialer that routes to the proxies by their upstream
// addresses. If 2 different proxies have the same upstream address, the
// configuration is wrong and NewDialer panics.
func NewDialer(proxies ...*Proxy) *Dialer {
	d := &Dialer{routes: make(map[string]*Control, len(proxies))}
	for _, p := range proxies {
		key := routeKey(p.Upstream())
		if prev, dup := d.routes[key]; dup && prev.proxy != p.control.proxy {
			panic(fmt.Sprintf("toxiproxy: NewDialer: proxies %s and %s both front %s",
				prev.Name(), p.Name(), p.Upstream()))
		}
		d.routes[key] = p.control
	}
	return d
}

// DialerFor calls [NewDialer] with the named proxies of the registry and
// opens each proxy that is not open yet. Call it in the application factory,
// before the clients dial.
func DialerFor(s dokime.Session, names ...string) *Dialer {
	core := dokime.CoreOf(s)
	core.Reporter().Helper()
	proxies := make([]*Proxy, len(names))
	for i, name := range names {
		proxies[i] = ProxyFor(core, name)
	}
	return NewDialer(proxies...)
}

// DialContext has the signature of the DialContext field of [http.Transport].
// It returns errors and does not report them to the test, because a failed
// dial can be the result that the test expects.
func (d *Dialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	if err := checkNetwork(network); err != nil {
		return nil, err
	}
	if control, ok := d.routes[routeKey(address)]; ok {
		return control.DialContext(ctx, network, address)
	}
	return d.direct.DialContext(ctx, network, address)
}

// Dial calls DialContext for TCP. Use it with grpc.WithContextDialer.
func (d *Dialer) Dial(ctx context.Context, address string) (net.Conn, error) {
	return d.DialContext(ctx, "tcp", address)
}

func routeKey(address string) string {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return address
	}
	if host == "localhost" || net.ParseIP(host).IsLoopback() {
		host = "loopback"
	}
	return net.JoinHostPort(host, port)
}

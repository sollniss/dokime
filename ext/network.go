package ext

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/internal/engine"
)

// TestCertificate returns the certificate of the TLS servers of dokime. It
// has the names "127.0.0.1", "::1", "example.com", and "*.example.com", and an
// ECDSA P-256 key. Its key is a constant, so [dokime.WithDeterministicCrypto]
// gives the same values in each run. A client of the network does not check the
// certificate, as the client of the in-process network of
// [net/http/httptest] does.
func TestCertificate() tls.Certificate {
	return engine.TestCertificate()
}

// GetTestCertificate selects the certificate of a TLS server of a protocol
// package. Set it as the GetCertificate field of the [tls.Config] of the
// server.
//
// A client that asks for a name with SNI gets a certificate for that host.
// [TestCertificate] signs this certificate. A client that dials an IP address
// sends no name. It gets a certificate for the IP address of the server end of
// the connection. A client with [TestCertPool] accepts each host. After
// [dokime.TrustTestCertificate], each client accepts the hosts of that call.
func GetTestCertificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	return engine.GetTestCertificate(hello)
}

// TestCertPool returns a new pool with [TestCertificate]. Give it as RootCAs
// to a client that must check the certificates of the TLS servers of dokime.
func TestCertPool() *x509.CertPool {
	return engine.TestCertPool()
}

// NetworkFor returns the network of the session tree of s. The top-level
// test, its sub-sessions, and its workers share the network. If s has no core,
// NetworkFor panics.
func NetworkFor(s dokime.Session) Network {
	c := dokime.CoreOf(s)
	if c == nil {
		panic("ext: NetworkFor needs a session")
	}
	return Network{ref: engine.NewRef(c)}
}

// Network is the network of the session tree of a top-level test. It knows
// connections, not protocols. A protocol package runs a real server of its
// protocol on an [Endpoint] and gives the application a client that dials
// through the network. The network is in the process, so the network needs no
// ports and works in a bubble of [dokime.EnvironmentOf.RunInBubble].
//
// When the top-level test ends, the network closes the idle connections of
// the transports from [Network.TrackIdle]. Then the network fails the test
// for each connection that stays open. A session can hold a Network as a
// value.
type Network struct {
	ref engine.Ref[dokime.Core]
}

// Listen opens an endpoint. A dial of [Network.DialContext] to one of the
// hosts reaches it. A host is "name" or "name:port". A host without a port
// matches each port.
//
// If the name is the name or an alias of an upstream with faults, package
// netfault applies the faults to the connections of the endpoint. An endpoint
// without a name and without hosts is reachable only through its own dial
// methods.
//
// If a host already belongs to another endpoint of the tree, Listen returns
// an error.
func (n Network) Listen(name string, hosts ...string) (Endpoint, error) {
	ep, err := n.net().Listen(name, hosts)
	if err != nil {
		return nil, err
	}
	return ep, nil
}

// Endpoint is a server of 1 session tree on the network: the server of a
// fake upstream, or the server of the application. Accept returns the server
// end of each connection. The listener closes when the top-level test ends.
//
// Endpoint embeds an interface of an internal package of dokime. So only the
// endpoints of [Network.Listen] implement it.
type Endpoint interface {
	engine.SealedEndpoint
	net.Listener
	// Name returns the name of the endpoint, or "".
	Name() string
	// Dial opens a connection to the endpoint and returns the client end.
	// The network and the address do not select the endpoint. They appear
	// only in errors and in failure messages.
	Dial(ctx context.Context, network, address string) (net.Conn, error)
	// DialTLS opens a connection as Dial does, but Accept returns the server
	// end as a TLS server with the given [tls.Config]. The client end has no
	// TLS. Start TLS on it, for example with [tls.Client].
	DialTLS(ctx context.Context, network, address string, server *tls.Config) (net.Conn, error)
}

// The engine endpoint is the endpoint of [Network.Listen].
var _ Endpoint = (*engine.Endpoint)(nil)

// DialContext dials the endpoint of the host of the address. Give it to the
// client of the application as the dialer. If no endpoint has the host,
// DialContext fails the test and returns the error of a missing host.
func (n Network) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	return n.net().Dial(ctx, network, address)
}

// TrackDial returns a dial function that tracks the connections of dial, as
// the network tracks its own connections. Use it for a client that dials
// another network. A nil dial is the dial of [net.Dialer].
//
// Track the connection below TLS, so the TLS connection writes its
// close_notify alert before the network counts it as closed.
func (n Network) TrackDial(
	dial func(ctx context.Context, network, address string) (net.Conn, error),
) func(ctx context.Context, network, address string) (net.Conn, error) {
	return n.net().TrackDial(dial)
}

// TrackConn returns a connection that the network tracks as its own
// connections. Use TrackConn for a connection from another dial function. The
// address appears in the failure message of a connection that stays open.
func (n Network) TrackConn(c net.Conn, address string) net.Conn {
	return n.net().Track(c, address)
}

// TrackIdle registers a transport, for example a [net/http.Transport]. When
// the top-level test ends, the network calls CloseIdleConnections before the
// network waits for the connections to close.
func (n Network) TrackIdle(t interface{ CloseIdleConnections() }) {
	n.net().TrackIdle(t)
}

func (n Network) net() *engine.Network[dokime.Core] {
	c := engine.RefCore(n.ref)
	if c == nil {
		panic("ext: Network has no session: get it with NetworkFor")
	}
	return engine.NetworkOf(engine.Of(c))
}

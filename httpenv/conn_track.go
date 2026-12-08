// This file tracks the connections of the app clients. See [ext.Network].

package httpenv

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"

	"github.com/sollniss/dokime/ext"
)

// transportTracker tracks the connections of the transports of an app client
// on the network of the session tree. A nil tracker does nothing, for an app
// of a session that no environment created.
type transportTracker struct {
	n ext.Network
	// endpoint is true if the transport dials an endpoint of the network.
	// The network tracks those dials already.
	endpoint bool
}

// track counts the connections of a transport and closes its idle connections
// at the end of the test.
//
// The transport needs the *[tls.Conn] type for HTTP/2, so the tracker cannot
// wrap the connection of DialTLSContext. It starts TLS again on a tracked
// connection below. Then the TLS connection writes its close_notify alert
// before the tracker counts the connection as closed.
func (t *transportTracker) track(tr *http.Transport) {
	if t == nil {
		return
	}
	if !t.endpoint {
		tr.DialContext = t.n.TrackDial(tr.DialContext)
	}
	if dialTLS := tr.DialTLSContext; dialTLS != nil {
		tr.DialTLSContext = func(ctx context.Context, network, address string) (net.Conn, error) {
			c, err := dialTLS(ctx, network, address)
			if err != nil {
				return nil, err
			}
			tc, ok := c.(*tls.Conn)
			if !ok {
				return t.n.TrackConn(c, address), nil
			}
			return tls.Client(t.n.TrackConn(tc.NetConn(), address), tr.TLSClientConfig), nil
		}
	}
	t.n.TrackIdle(tr)
}

// idle registers a transport whose idle connections the end of the test
// closes. The transport must use the dial functions of a tracked transport.
func (t *transportTracker) idle(tr *http.Transport) {
	if t != nil {
		t.n.TrackIdle(tr)
	}
}

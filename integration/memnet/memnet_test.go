// Package memnet_test runs the [nettest.TestConn] tests on the in-process
// network of dokime. The tests are in this module, because the root module
// does not depend on golang.org/x/net.
package memnet_test

import (
	"net"
	"testing"

	"golang.org/x/net/nettest"

	"github.com/sollniss/dokime/internal/memnet"
)

func TestNewConnPair_PassesConformance(t *testing.T) {
	nettest.TestConn(t, func() (net.Conn, net.Conn, func(), error) {
		client, server := memnet.NewConnPair(memnet.Addr("client"), memnet.Addr("server"))
		return client, server, func() { _, _ = client.Close(), server.Close() }, nil
	})
}

func TestListener_PassesConformance(t *testing.T) {
	// The client end comes from Dial and the server end from Accept, as for
	// the HTTP client and the HTTP server of dokime.
	nettest.TestConn(t, func() (net.Conn, net.Conn, func(), error) {
		ln := memnet.NewListener(memnet.Addr("server"))
		accepted := make(chan net.Conn, 1)
		go func() {
			c, err := ln.Accept()
			if err == nil {
				accepted <- c
			}
		}()
		client, err := ln.Dial(t.Context(), "tcp", "example.com:80")
		if err != nil {
			return nil, nil, nil, err
		}
		server := <-accepted
		return client, server, func() { _, _, _ = client.Close(), server.Close(), ln.Close() }, nil
	})
}

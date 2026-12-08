package toxiproxy_test

import (
	"net"
	"strconv"
	"testing"

	"github.com/sollniss/dokime/x/toxiproxy"
)

func TestDown_KeepsPortFree(t *testing.T) {
	// The default port is below the ephemeral range, so no other socket gets
	// it during an outage.
	for _, mode := range backendModes() {
		t.Run(mode.name, func(t *testing.T) {
			upstream := echoUpstream(t)
			p := newProxy(t, upstream, mode.options(t)...)
			_, portText, err := net.SplitHostPort(p.ListenAddr())
			if err != nil {
				t.Fatal(err)
			}
			port, err := strconv.Atoi(portText)
			if err != nil {
				t.Fatal(err)
			}
			if start := toxiproxy.EphemeralPortStart(); port >= start {
				t.Fatalf("proxy port %d is in the ephemeral range from %d", port, start)
			}

			outage := down(t, p)
			assertNotListening(t, p.Addr())
			assertPortStaysFree(t, upstream, port)
			if err = outage.Restore(); err != nil {
				t.Fatal(err)
			}
			assertEcho(t, p)
		})
	}
}

// assertPortStaysFree opens and closes many sockets, and checks that none of
// them gets port. Other sockets get ephemeral ports while the port is free.
func assertPortStaysFree(t *testing.T, upstream string, port int) {
	t.Helper()
	for range 500 {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		c, err := net.Dial("tcp", upstream)
		if err != nil {
			t.Fatal(err)
		}
		lnPort := ln.Addr().(*net.TCPAddr).Port
		dialPort := c.LocalAddr().(*net.TCPAddr).Port
		_, _ = ln.Close(), c.Close()
		if lnPort == port || dialPort == port {
			t.Fatalf("a socket got the port %d of the proxy during the outage", port)
		}
	}
}

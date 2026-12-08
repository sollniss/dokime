package ext_test

import (
	"bufio"
	"errors"
	"io"
	"net"
	"strings"
	"syscall"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/ext"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/netfault"
)

// serveEcho serves a fake upstream of a line protocol: it answers each line
// with the same line. It runs on an endpoint of the network, as the fake
// upstream of an outside protocol package does.
func serveEcho(ep ext.Endpoint) {
	go func() {
		for {
			c, err := ep.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				r := bufio.NewReader(c)
				for {
					line, readErr := r.ReadString('\n')
					if readErr != nil {
						return
					}
					if _, writeErr := io.WriteString(c, line); writeErr != nil {
						return
					}
				}
			}()
		}
	}()
}

// withEcho registers the line upstream. Its open function opens the endpoint
// with the name of the upstream, so the faults of netfault apply.
func withEcho() dokime.EnvironmentOption {
	return dokime.WithUpstream("echo", func(_ *testing.T, c *dokime.UpstreamContext) (ext.Endpoint, error) {
		ep, err := ext.NetworkFor(c.Session()).Listen("echo", "echo.internal:7000")
		if err != nil {
			return nil, err
		}
		serveEcho(ep)
		return ep, nil
	})
}

// roundTrip dials the line upstream by host and sends 1 line, as the
// application does.
func roundTrip(s dokime.Session, line string) (string, error) {
	core := dokime.CoreOf(s)
	c, err := ext.NetworkFor(core).DialContext(core.Context(), "tcp", "echo.internal:7000")
	if err != nil {
		return "", err
	}
	defer c.Close()
	if _, err = io.WriteString(c, line+"\n"); err != nil {
		return "", err
	}
	got, err := bufio.NewReader(c).ReadString('\n')
	return strings.TrimSuffix(got, "\n"), err
}

func TestNetwork_ConnectsOutsideProtocolToEndpoint(t *testing.T) {
	httpenv.Run(t, nil, func(s *httpenv.Session) {
		s.Upstream[ext.Endpoint]("echo") // opens the endpoint
		got, err := roundTrip(s, "hello")
		if err != nil || got != "hello" {
			t.Fatalf("echo: got %q, %v", got, err)
		}
		s.Run("sub", func(t *testing.T, sub *httpenv.Session) {
			if subGot, subErr := roundTrip(sub, "again"); subErr != nil || subGot != "again" {
				t.Fatalf("a sub-test must reach the endpoint of the tree: got %q, %v", subGot, subErr)
			}
		})
	}, withEcho())
}

func TestNetwork_AppliesFaultsToAnyProtocol(t *testing.T) {
	httpenv.Run(t, nil, func(s *httpenv.Session) {
		s.Upstream[ext.Endpoint]("echo")
		netfault.NetworkFor(s, "echo").Add(netfault.ResetAfter(netfault.Downstream, 0))
		_, err := roundTrip(s, "hello")
		if !errors.Is(err, syscall.ECONNRESET) {
			t.Fatalf("the reset of netfault must reach the client of the protocol, got %v", err)
		}
	}, withEcho(), netfault.WithFaults("echo"))
}

func TestNetwork_UnknownHostFailsTheTest(t *testing.T) {
	var dialErr error
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		httpenv.Run(t, nil, func(s *httpenv.Session) {
			_, dialErr = ext.NetworkFor(s).DialContext(t.Context(), "tcp", "nowhere.internal:1")
		})
	})
	if !failed || !strings.Contains(out, "no endpoint has this host") {
		t.Fatalf("a dial to an unknown host must fail the test, output:\n%s", out)
	}
	var dnsErr *net.DNSError
	if !errors.As(dialErr, &dnsErr) || !dnsErr.IsNotFound || dnsErr.Name != "nowhere.internal" {
		t.Errorf("the application must get the error of a missing host, got %v", dialErr)
	}
}

func TestNetwork_RejectsSecondEndpointForHost(t *testing.T) {
	httpenv.Run(t, nil, func(s *httpenv.Session) {
		n := ext.NetworkFor(s)
		if _, err := n.Listen("a", "shared.internal"); err != nil {
			t.Fatal(err)
		}
		if _, err := n.Listen("b", "shared.internal"); err == nil {
			t.Fatal("2 endpoints with 1 host must give an error")
		}
	})
}

package toxiproxy_test

import (
	"net"
	"strings"
	"testing"

	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/x/toxiproxy"
)

func TestDialer_RoutesOnlyProxiedUpstreams(t *testing.T) {
	t.Parallel()
	proxied, direct := httpUpstream(t), httpUpstream(t)
	p := toxiproxy.New(t, proxied)
	dialer := toxiproxy.NewDialer(p)
	_, port, err := net.SplitHostPort(proxied)
	if err != nil {
		t.Fatal(err)
	}
	byLocalhost := "http://localhost:" + port
	assertUpstreamVia(t, dialer.DialContext, "http://"+proxied)
	assertUpstreamVia(t, dialer.DialContext, byLocalhost)
	assertUpstreamVia(t, dialer.DialContext, "http://"+direct)
	p.WhileDown(func() {
		for _, url := range []string{"http://" + proxied, byLocalhost} {
			if _, dialErr := getVia(t, dialer.DialContext, url); dialErr == nil {
				t.Errorf("GET %s bypassed the proxy", url)
			}
		}
		assertUpstreamVia(t, dialer.DialContext, "http://"+direct)
	})
	ctx := t.Context()
	conn, err := dialer.Dial(ctx, proxied)
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	_, err = dialer.DialContext(ctx, "udp", proxied)
	if err == nil || !strings.Contains(err.Error(), "only TCP") {
		t.Fatalf("unsupported network = %v", err)
	}
}

func TestNewDialer_PanicsOnConflictingRoutes(t *testing.T) {
	t.Parallel()
	upstream := httpUpstream(t)
	p := toxiproxy.New(t, upstream)
	// If 2 handles have the same proxy, the dialer has 1 route and does not panic.
	toxiproxy.NewDialer(p, p.ForTest(t))
	defer func() {
		if message, _ := recover().(string); !strings.Contains(message, "both front "+upstream) {
			t.Errorf("conflicting routes panic = %q", message)
		}
	}()
	toxiproxy.NewDialer(p, toxiproxy.New(t, upstream))
}

func TestDialerFor_RoutesNamedProxies(t *testing.T) {
	t.Parallel()
	first, second := httpUpstream(t), httpUpstream(t)
	env := proxyEnvironment(t,
		toxiproxy.WithUpstream("first", first),
		toxiproxy.WithUpstream("second", second),
	)
	env.Run(t, func(s *httpenv.Session) {
		dialer := toxiproxy.DialerFor(s, "first", "second")
		assertUpstreamVia(t, dialer.DialContext, "http://"+first)
		assertUpstreamVia(t, dialer.DialContext, "http://"+second)
		toxiproxy.ProxyFor(s, "second").WhileDown(func() {
			assertUpstreamVia(t, dialer.DialContext, "http://"+first)
			if _, err := getVia(t, dialer.DialContext, "http://"+second); err == nil {
				t.Error("registry dialer bypassed the second proxy")
			}
		})
	})
}

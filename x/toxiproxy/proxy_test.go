package toxiproxy_test

import (
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/x/toxiproxy"
)

func TestNewControl_ForwardsTraffic(t *testing.T) {
	t.Parallel()
	for _, mode := range backendModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			upstream := httpUpstream(t)
			p := newProxy(t, upstream, mode.options(t)...)
			if !strings.HasPrefix(p.Name(), "dokime-") || p.Upstream() != upstream || p.Addr() != p.ListenAddr() {
				t.Fatalf("unexpected identity: %q %q %q %q", p.Name(), p.Upstream(), p.Addr(), p.ListenAddr())
			}
			if _, port, err := net.SplitHostPort(p.Addr()); err != nil || port == "0" {
				t.Fatalf("unresolved address %q: %v", p.Addr(), err)
			}
			assertHTTPForwarding(t, p)
			if len(p.History()) != 0 {
				t.Fatalf("traffic must not enter fault history: %v", p.History())
			}
		})
	}
}

func TestNewControl_OccupiedPortFails(t *testing.T) {
	t.Parallel()
	for _, mode := range backendModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			upstream := httpUpstream(t)
			occupied := listen(t, "127.0.0.1:0")
			opts := append(mode.options(t), toxiproxy.WithListen(occupied.Addr().String()))
			p, err := toxiproxy.NewControl(t, upstream, opts...)
			if p != nil || err == nil || !strings.Contains(err.Error(), "open") {
				t.Fatalf("startup on an occupied port = %v, %v", p, err)
			}
			// The failed start must not block a second start.
			assertHTTPForwarding(t, newProxy(t, upstream, mode.options(t)...))
		})
	}
}

func TestControlDialContext_KeepsHostAndServerName(t *testing.T) {
	t.Parallel()
	type observed struct{ host, serverName string }
	seen := make(chan observed, 1)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- observed{host: r.Host, serverName: r.TLS.ServerName}
		io.WriteString(w, "secure response")
	}))
	t.Cleanup(server.Close)
	p := newProxy(t, server.Listener.Addr().String())
	base, ok := server.Client().Transport.(*http.Transport)
	if !ok {
		t.Fatal("httptest client has no HTTP transport")
	}
	transport := base.Clone()
	transport.DialContext = p.DialContext
	transport.TLSClientConfig = &tls.Config{RootCAs: base.TLSClientConfig.RootCAs, MinVersion: tls.VersionTLS12}
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	// The TLS configuration of the httptest.Server has this host name. The
	// dialer must not replace it with the loopback address of the proxy,
	// because the TLS check and the HTTP route use this host name.
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://example.com:8443/resource", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || string(body) != "secure response" {
		t.Fatalf("secure response = %q, %v", body, err)
	}
	if got := <-seen; got.host != "example.com:8443" || got.serverName != "example.com" {
		t.Fatalf("dial redirection changed protocol identity: %+v", got)
	}
}

func TestControlDialContext_IgnoresAddress(t *testing.T) {
	t.Parallel()
	p := newProxy(t, echoUpstream(t))
	// dialProxy dials an address that does not resolve.
	assertEcho(t, p)
	conn, err := p.Dial(t.Context(), "ignored.invalid:1")
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
}

func TestNewControl_RejectsInvalidOption(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		opt  toxiproxy.Option
		want string
	}{
		{name: "nil option", want: "nil option"},
		{name: "nil client", opt: toxiproxy.WithClient(nil), want: "client must not be nil"},
		{name: "nil backend", opt: toxiproxy.WithBackend(nil), want: "backend opener must not be nil"},
		{name: "nil resolver", opt: toxiproxy.WithAddress(nil), want: "resolver must not be nil"},
		{name: "empty name", opt: toxiproxy.WithNamePrefix(""), want: "name prefix"},
		{name: "slash name", opt: toxiproxy.WithNamePrefix("a/b"), want: "name prefix"},
		{name: "missing port", opt: toxiproxy.WithListen("localhost"), want: "listen address"},
		{name: "named port", opt: toxiproxy.WithListen("localhost:http"), want: "listen address"},
		{name: "negative port", opt: toxiproxy.WithListen("127.0.0.1:-1"), want: "listen address"},
		{name: "large port", opt: toxiproxy.WithListen("127.0.0.1:65536"), want: "listen address"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p, err := toxiproxy.NewControl(t, "127.0.0.1:1", tc.opt)
			if p != nil || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("New = %v, %v; want nil proxy and %q", p, err, tc.want)
			}
		})
	}
}

func TestNewControl_RejectsInvalidUpstream(t *testing.T) {
	t.Parallel()
	for _, address := range []string{
		"", "localhost", "http://localhost:80", "localhost:http", ":80", "127.0.0.1:0",
		"127.0.0.1:-1", "127.0.0.1:65536", "::1:80",
	} {
		t.Run(address, func(t *testing.T) {
			t.Parallel()
			p, err := toxiproxy.NewControl(t, address)
			if p != nil || err == nil || !strings.Contains(err.Error(), "upstream address") {
				t.Fatalf("New(%q) = %v, %v", address, p, err)
			}
		})
	}
}

func TestWithAddress_ResolvesOnce(t *testing.T) {
	t.Parallel()
	var resolved string
	calls := 0
	p := newProxy(t, httpUpstream(t), toxiproxy.WithListen("127.0.0.1:0"),
		toxiproxy.WithLogger(zerolog.Nop()), toxiproxy.WithAddress(func(listen string) string {
			calls++
			resolved = listen
			_, port, err := net.SplitHostPort(listen)
			if err != nil {
				t.Fatal(err)
			}
			return net.JoinHostPort("localhost", port)
		}))
	if calls != 1 || resolved != p.ListenAddr() || p.Addr() == p.ListenAddr() {
		t.Fatalf("address resolver: calls=%d, input=%q, listen=%q, address=%q",
			calls, resolved, p.ListenAddr(), p.Addr())
	}
	assertHTTPForwarding(t, p)
	outage := down(t, p)
	if err := outage.Restore(); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || p.ListenAddr() != resolved {
		t.Fatal("restore reran resolver or changed listen address")
	}
	assertHTTPForwarding(t, p)
}

func TestWithAddress_InvalidAddressClosesListener(t *testing.T) {
	t.Parallel()
	for _, address := range []string{"", "127.0.0.1:0", ":80", "localhost:http"} {
		t.Run(address, func(t *testing.T) {
			t.Parallel()
			var listen string
			p, err := toxiproxy.NewControl(t, "127.0.0.1:1", toxiproxy.WithAddress(func(bound string) string {
				listen = bound
				return address
			}))
			if p != nil || err == nil || !strings.Contains(err.Error(), "application address") {
				t.Fatalf("invalid mapping = %v, %v", p, err)
			}
			if listen == "" {
				t.Fatal("resolver was not invoked")
			}
			assertNotListening(t, listen)
		})
	}
}

func TestNewControl_CleanupClosesProxy(t *testing.T) {
	upstream := httpUpstream(t)
	var p *toxiproxy.Control
	t.Run("owner", func(t *testing.T) {
		p = newProxy(t, upstream)
		addFault(t, p, toxiproxy.Latency(0, 0))
		down(t, p)
	})
	assertNotListening(t, p.Addr())
	// The cleanup ends the outage and removes the fault before it closes the
	// proxy.
	want := []string{"add fault-1", "down 1", "restore 0", "remove fault-1", "close"}
	if got := summary(p.History()); !slices.Equal(got, want) {
		t.Fatalf("history = %v, want %v", got, want)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestNewControl_FailedTestLogsHistory(t *testing.T) {
	failed, output := dokimetest.FailedOutput(func(t *testing.T) {
		p := newProxy(t, "127.0.0.1:1")
		addFault(t, p, toxiproxy.Latency(0, 0))
		t.Fatal("intentional failure")
	})
	if !failed {
		t.Fatal("expected the nested test to fail")
	}
	for _, want := range []string{"history:", "add fault-1 [latency", "remove fault-1"} {
		if !strings.Contains(output, want) {
			t.Errorf("output lacks %q:\n%s", want, output)
		}
	}
}

func TestWithAddress_PanicClosesListener(t *testing.T) {
	var listen string
	t.Run("owner", func(t *testing.T) {
		assertPanic(t, func() {
			_, _ = toxiproxy.NewControl(t, "127.0.0.1:1", toxiproxy.WithAddress(func(bound string) string {
				listen = bound
				panic("scope panic")
			}))
		})
	})
	if listen == "" {
		t.Fatal("resolver was not invoked")
	}
	assertNotListening(t, listen)
}

func TestControlForTest_CleanupRemovesOwnFaults(t *testing.T) {
	p := newProxy(t, httpUpstream(t))
	parentFault := addFault(t, p, toxiproxy.Latency(0, 0))
	parentOutage := down(t, p)
	var childFault *toxiproxy.FaultControl
	t.Run("child", func(t *testing.T) {
		child := p.ForTest(t)
		if child == p || child.Name() != p.Name() || child.Addr() != p.Addr() {
			t.Fatal("ForTest must return a new handle over the same proxy")
		}
		childFault = addFault(t, child, toxiproxy.Latency(0, 0))
		if childFault.Name() == parentFault.Name() {
			t.Fatal("fault names must be unique across child handles")
		}
		down(t, child)
		assertNotListening(t, p.Addr())
	})
	got := summary(p.History())
	if len(got) != 6 || !slices.Equal(got[4:], []string{"restore 1", "remove " + childFault.Name()}) {
		t.Fatalf("child cleanup: %v", got)
	}
	if slices.Contains(got, "remove "+parentFault.Name()) {
		t.Fatal("child removed its parent's fault")
	}
	assertNotListening(t, p.Addr())
	if err := parentOutage.Restore(); err != nil {
		t.Fatal(err)
	}
	assertHTTPForwarding(t, p)
	if err := parentFault.Remove(); err != nil {
		t.Fatal(err)
	}
}

func TestControlDown_ListensAfterLastRestore(t *testing.T) {
	t.Parallel()
	p := newProxy(t, echoUpstream(t))
	conn := dialProxy(t, p)
	first := down(t, p)
	second := down(t, p)
	assertNotListening(t, p.Addr())
	if _, err := conn.Read(make([]byte, 1)); err == nil {
		t.Fatal("Down did not close an existing connection")
	}
	for range 2 {
		if err := first.Restore(); err != nil {
			t.Fatal(err)
		}
		assertNotListening(t, p.Addr())
	}
	for range 2 {
		if err := second.Restore(); err != nil {
			t.Fatal(err)
		}
	}
	assertEcho(t, p)
	want := []string{"down 1", "down 2", "restore 1", "restore 0"}
	if got := summary(p.History()); !slices.Equal(got, want) {
		t.Fatalf("outage history = %v, want %v", got, want)
	}
}

func TestOutageControlRestore_RetriesOccupiedPort(t *testing.T) {
	t.Parallel()
	for _, mode := range backendModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			p := newProxy(t, httpUpstream(t), mode.options(t)...)
			outage := down(t, p)
			occupied := listen(t, p.ListenAddr())
			if err := outage.Restore(); err == nil {
				t.Fatal("restore succeeded on an occupied port")
			}
			if err := occupied.Close(); err != nil {
				t.Fatal(err)
			}
			if err := outage.Restore(); err != nil {
				t.Fatalf("retry restore: %v", err)
			}
			want := []string{"down 1", "restore 1 !", "restore 0"}
			if got := summary(p.History()); !slices.Equal(got, want) {
				t.Fatalf("history = %v, want %v", got, want)
			}
			assertHTTPForwarding(t, p)
		})
	}
}

func TestControlClose_IdempotentAcrossHandles(t *testing.T) {
	t.Parallel()
	p := newProxy(t, echoUpstream(t))
	child := p.ForTest(t)
	fault := addFault(t, child, toxiproxy.Latency(0, 0))
	outage := down(t, p)
	want := append(summary(p.History()), "close")
	for range 2 {
		if err := child.Close(); err != nil {
			t.Fatal(err)
		}
		if err := p.Close(); err != nil {
			t.Fatal(err)
		}
		if err := fault.Remove(); err != nil {
			t.Fatal(err)
		}
		if err := outage.Restore(); err != nil {
			t.Fatal(err)
		}
	}
	if got := summary(p.History()); !slices.Equal(got, want) {
		t.Fatalf("closed handles changed history: %v, want %v", got, want)
	}
	if f, err := p.Add(toxiproxy.Latency(0, 0)); f != nil || !errors.Is(err, toxiproxy.ErrClosed) {
		t.Fatalf("Add after Close = %v, %v", f, err)
	}
	if o, err := child.Down(); o != nil || !errors.Is(err, toxiproxy.ErrClosed) {
		t.Fatalf("Down after Close = %v, %v", o, err)
	}
	conn, err := p.DialContext(t.Context(), "tcp", "ignored:1")
	if conn != nil {
		conn.Close()
		t.Fatal("closed proxy returned a connection")
	}
	if !errors.Is(err, toxiproxy.ErrClosed) {
		t.Fatalf("DialContext after Close = %v", err)
	}
	assertNotListening(t, p.Addr())
}

func TestControl_ConcurrentUse(t *testing.T) {
	t.Parallel()
	p := newProxy(t, httpUpstream(t))
	const workers = 12
	faults := make(chan *toxiproxy.FaultControl, workers)
	outages := make(chan *toxiproxy.OutageControl, workers)
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			f, err := p.Add(toxiproxy.Latency(0, 0))
			if err != nil {
				t.Error(err)
				return
			}
			faults <- f
			o, err := p.Down()
			if err != nil {
				t.Error(err)
				return
			}
			outages <- o
			_ = p.History()
		})
	}
	wg.Wait()
	close(faults)
	close(outages)
	if len(faults) != workers || len(outages) != workers {
		t.Fatal("concurrent acquisition failed")
	}
	assertNotListening(t, p.Addr())
	removeFaultsConcurrently(t, faults, &wg)
	restoreOutagesConcurrently(t, outages, &wg)
	wg.Wait()
	if got := len(p.History()); got != 4*workers {
		t.Fatalf("concurrent idempotence: history has %d changes, want %d", got, 4*workers)
	}
	assertHTTPForwarding(t, p)
	for range workers {
		wg.Go(func() {
			if err := p.Close(); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	assertNotListening(t, p.Addr())
}

func removeFaultsConcurrently(t *testing.T, faults <-chan *toxiproxy.FaultControl, wg *sync.WaitGroup) {
	t.Helper()
	names := make(map[string]bool)
	for fault := range faults {
		if names[fault.Name()] {
			t.Fatalf("duplicate fault name %q", fault.Name())
		}
		names[fault.Name()] = true
		for range 2 {
			wg.Go(func() {
				if err := fault.Remove(); err != nil {
					t.Error(err)
				}
			})
		}
	}
}

func restoreOutagesConcurrently(t *testing.T, outages <-chan *toxiproxy.OutageControl, wg *sync.WaitGroup) {
	t.Helper()
	for outage := range outages {
		for range 2 {
			wg.Go(func() {
				if err := outage.Restore(); err != nil {
					t.Error(err)
				}
			})
		}
	}
}

func TestWithClient_CloseKeepsOtherProxies(t *testing.T) {
	t.Parallel()
	client := externalClient(t)
	upstream := httpUpstream(t)
	first := newProxy(t, upstream, toxiproxy.WithClient(client))
	second := newProxy(t, upstream, toxiproxy.WithClient(client))
	if first.Name() == second.Name() || first.Addr() == second.Addr() {
		t.Fatal("external proxies must have unique identities")
	}
	fault := addFault(t, second, toxiproxy.Latency(0, 0))
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	proxies, err := client.Proxies()
	if err != nil {
		t.Fatal(err)
	}
	remaining := proxies[second.Name()]
	if len(proxies) != 1 || remaining == nil || len(remaining.ActiveToxics) != 1 ||
		remaining.ActiveToxics[0].Name != fault.Name() {
		t.Fatalf("Close modified another owned proxy: %+v", proxies)
	}
	assertHTTPForwarding(t, second)
}

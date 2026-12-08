package toxiproxy_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	core "github.com/Shopify/toxiproxy/v2"
	toxiclient "github.com/Shopify/toxiproxy/v2/client"
	"github.com/rs/zerolog"

	"github.com/sollniss/dokime/x/toxiproxy"
)

// backendMode is 1 way to open a proxy: the in-process server or an external
// server.
type backendMode struct {
	name    string
	options func(t *testing.T) []toxiproxy.Option
}

func backendModes() []backendMode {
	return []backendMode{
		{name: "embedded", options: func(*testing.T) []toxiproxy.Option { return nil }},
		{name: "external", options: func(t *testing.T) []toxiproxy.Option {
			return []toxiproxy.Option{toxiproxy.WithClient(externalClient(t))}
		}},
	}
}

func newProxy(t *testing.T, upstream string, opts ...toxiproxy.Option) *toxiproxy.Control {
	t.Helper()
	p, err := toxiproxy.NewControl(t, upstream, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func addFault(t *testing.T, p *toxiproxy.Control, toxics ...toxiproxy.Toxic) *toxiproxy.FaultControl {
	t.Helper()
	fault, err := p.Add(toxics...)
	if err != nil {
		t.Fatal(err)
	}
	return fault
}

func down(t *testing.T, p *toxiproxy.Control) *toxiproxy.OutageControl {
	t.Helper()
	outage, err := p.Down()
	if err != nil {
		t.Fatal(err)
	}
	return outage
}

// summary returns 1 short line for each event of a history.
func summary(events []toxiproxy.Event) []string {
	lines := make([]string, len(events))
	for i, e := range events {
		switch e.Kind {
		case toxiproxy.EventAdd, toxiproxy.EventRemove:
			lines[i] = string(e.Kind) + " " + e.Fault
		case toxiproxy.EventDown, toxiproxy.EventRestore:
			lines[i] = fmt.Sprintf("%s %d", e.Kind, e.Outages)
		case toxiproxy.EventClose:
			lines[i] = string(e.Kind)
		}
		if e.Err != nil {
			lines[i] += " !"
		}
	}
	return lines
}

func httpUpstream(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "upstream response")
	}))
	t.Cleanup(server.Close)
	return server.Listener.Addr().String()
}

func assertHTTPForwarding(t *testing.T, p *toxiproxy.Control) {
	t.Helper()
	assertUpstreamVia(t, p.DialContext, "http://dependency.invalid/resource")
}

type dialFunc = func(ctx context.Context, network, address string) (net.Conn, error)

// assertUpstreamVia sends a request to url through dial. If the answer is not
// the answer of httpUpstream, it fails the test.
func assertUpstreamVia(t *testing.T, dial dialFunc, url string) {
	t.Helper()
	body, err := getVia(t, dial, url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	if body != "upstream response" {
		t.Fatalf("GET %s = %q, want the upstream response", url, body)
	}
}

func getVia(t *testing.T, dial dialFunc, url string) (string, error) {
	t.Helper()
	transport := &http.Transport{DialContext: dial, DisableKeepAlives: true}
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return "", err
	}
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("status %d: %s", response.StatusCode, body)
	}
	return string(body), nil
}

func echoUpstream(t *testing.T) string {
	t.Helper()
	listener := listen(t, "127.0.0.1:0")
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			conn, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			wg.Go(func() {
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(5 * time.Second))
				io.Copy(conn, conn)
			})
		}
	})
	// Close the listener first, because the goroutine that gets new connections
	// ends only when the listener closes.
	t.Cleanup(func() {
		listener.Close()
		wg.Wait()
	})
	return listener.Addr().String()
}

func listen(t *testing.T, address string) net.Listener {
	t.Helper()
	var cfg net.ListenConfig
	listener, err := cfg.Listen(t.Context(), "tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	return listener
}

func dialProxy(t *testing.T, p *toxiproxy.Control) net.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn, err := p.DialContext(ctx, "tcp", "dependency.invalid:1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if err = conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	return conn
}

func assertEcho(t *testing.T, p *toxiproxy.Control) {
	t.Helper()
	conn := dialProxy(t, p)
	defer conn.Close()
	const payload = "bidirectional TCP payload"
	if _, err := io.WriteString(conn, payload); err != nil {
		t.Fatal(err)
	}
	body := make([]byte, len(payload))
	if _, err := io.ReadFull(conn, body); err != nil || string(body) != payload {
		t.Fatalf("TCP echo = %q, %v", body, err)
	}
}

func assertNotListening(t *testing.T, address string) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", address, time.Second)
	if conn != nil {
		conn.Close()
	}
	if err == nil {
		t.Fatalf("proxy still accepts connections at %s", address)
	}
}

func externalClient(t *testing.T) *toxiclient.Client {
	t.Helper()
	server := core.NewServer(core.NewMetricsContainer(nil), zerolog.Nop())
	httpServer := httptest.NewServer(server.Routes())
	t.Cleanup(httpServer.Close)
	t.Cleanup(func() {
		for _, p := range server.Collection.Proxies() {
			p.Stop()
		}
	})
	return toxiclient.NewClient(httpServer.URL)
}

func assertPanic(t *testing.T, fn func()) {
	t.Helper()
	defer func() {
		if got := recover(); got != "scope panic" {
			t.Errorf("panic = %v, want scope panic", got)
		}
	}()
	fn()
	t.Error("callback did not panic")
}

func isTimeout(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

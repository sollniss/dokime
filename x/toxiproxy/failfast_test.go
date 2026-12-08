package toxiproxy_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/x/toxiproxy"
)

func TestProxy_FailedOperationStopsTest(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(*testing.T, *toxiproxy.Proxy, *controlErrorServer)
	}{
		{"New", func(t *testing.T, p *toxiproxy.Proxy, server *controlErrorServer) {
			server.failNext(http.MethodPost, "/proxies", true)
			toxiproxy.New(t, p.Upstream(), toxiproxy.WithClient(server.client))
		}},
		{"Add", func(_ *testing.T, p *toxiproxy.Proxy, server *controlErrorServer) {
			server.failNext(http.MethodPost, "/proxies/*/toxics", true)
			p.Add(toxiproxy.Latency(0, 0))
		}},
		{"Down", func(_ *testing.T, p *toxiproxy.Proxy, server *controlErrorServer) {
			server.failNext(http.MethodPost, "/proxies/*", true)
			p.Down()
		}},
		{"Remove", func(_ *testing.T, p *toxiproxy.Proxy, server *controlErrorServer) {
			fault := p.Add(toxiproxy.Latency(0, 0))
			server.failNext(http.MethodDelete, "/proxies/*/toxics/*", false)
			fault.Remove()
		}},
		{"Restore", func(_ *testing.T, p *toxiproxy.Proxy, server *controlErrorServer) {
			outage := p.Down()
			server.failNext(http.MethodPost, "/proxies/*", false)
			outage.Restore()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var invoked, returned bool
			failed, output := dokimetest.FailedOutput(func(nested *testing.T) {
				// With go test -count, this function runs more than once. So
				// set the values again at the start of each run.
				invoked, returned = false, false
				server := newControlErrorServer(nested)
				p := toxiproxy.New(nested, httpUpstream(nested), toxiproxy.WithClient(server.client))
				invoked = true
				tc.run(nested, p, server)
				returned = true
			})
			if !failed || !invoked || returned {
				t.Fatalf("fail-fast operation: failed=%v, invoked=%v, returned=%v", failed, invoked, returned)
			}
			if !strings.Contains(output, "injected control failure") {
				t.Fatalf("operation did not report the injected error:\n%s", output)
			}
		})
	}
}

func TestProxyScopes_InvalidInputSkipsCallback(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(*toxiproxy.Proxy, func())
	}{
		{"nil During callback", func(p *toxiproxy.Proxy, _ func()) { p.During(nil, toxiproxy.Latency(0, 0)) }},
		{"nil WhileDown callback", func(p *toxiproxy.Proxy, _ func()) { p.WhileDown(nil) }},
		{"invalid toxic", func(p *toxiproxy.Proxy, fn func()) { p.During(fn, toxiproxy.Toxic{}) }},
		{"no toxics", func(p *toxiproxy.Proxy, fn func()) { p.During(fn) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := toxiproxy.New(t, httpUpstream(t))
			var called, returned bool
			failed := dokimetest.Failed(func(nested *testing.T) {
				called, returned = false, false
				tc.run(p.ForTest(nested), func() { called = true })
				returned = true
			})
			if !failed || called || returned {
				t.Fatalf("invalid scope: failed=%v, callback=%v, returned=%v", failed, called, returned)
			}
			if len(p.History()) != 0 {
				t.Fatalf("invalid scope changed configuration: %v", p.History())
			}
			assertHTTPForwarding(t, p.Control())
		})
	}
}

func TestProxyForTest_ReportsToBoundTest(t *testing.T) {
	// The handle of p reports to t. If the bound handle reports there too,
	// this test fails.
	p := toxiproxy.New(t, "127.0.0.1:1")
	var invoked, returned, childFailed bool
	failed := dokimetest.Failed(func(child *testing.T) {
		invoked, returned, childFailed = false, false, false
		bound := p.ForTest(child)
		if bound == p || bound.Control() == p.Control() || bound.Name() != p.Name() {
			t.Error("ForTest must return a new handle and control for the same proxy")
		}
		defer func() { childFailed = child.Failed() }()
		invoked = true
		bound.Add(toxiproxy.Toxic{})
		returned = true
	})
	if !failed || !invoked || returned || !childFailed {
		t.Fatalf("child failure: failed=%v, invoked=%v, returned=%v, child=%v", failed, invoked, returned, childFailed)
	}
}

func TestCleanup_ReportsErrorsAndContinues(t *testing.T) {
	var p *toxiproxy.Proxy
	var server *controlErrorServer
	var healthyFault string
	var bodyReturned, firstCleanup, lastCleanup bool
	var runs int
	failed, output := dokimetest.FailedOutput(func(nested *testing.T) {
		runs++
		bodyReturned, firstCleanup, lastCleanup = false, false, false
		server = newControlErrorServer(t)
		nested.Cleanup(func() { lastCleanup = true })
		p = toxiproxy.New(nested, httpUpstream(nested), toxiproxy.WithClient(server.client))
		healthyFault = p.Add(toxiproxy.Latency(0, 0)).Name()
		fault := p.Add(toxiproxy.Latency(0, 0))
		p.Down()
		server.failNext(http.MethodPost, "/proxies/*", false)
		server.failNext(http.MethodDelete, "/proxies/*/toxics/"+fault.Name(), false)
		server.failNext(http.MethodDelete, "/proxies/"+p.Name(), false)
		nested.Cleanup(func() { firstCleanup = true })
		bodyReturned = true
	})
	if !failed || !bodyReturned || !firstCleanup || !lastCleanup {
		t.Fatalf("cleanup failure: failed=%v, body=%v, before=%v, after=%v",
			failed, bodyReturned, firstCleanup, lastCleanup)
	}
	// The history in the failure output also shows the errors, so count only
	// the cleanup reports.
	if strings.Count(output, "toxiproxy: cleanup:") != 3*runs {
		t.Fatalf("cleanup did not report outage, toxic, and proxy release errors:\n%s", output)
	}
	if got := server.calls(http.MethodDelete, "/proxies/*/toxics/"+healthyFault); got != 1 {
		t.Fatalf("unrelated fault cleanup calls = %d, want 1", got)
	}
	if err := p.Control().Close(); err != nil {
		t.Fatal(err)
	}
	assertNotListening(t, p.Addr())
}

type failfastScope struct {
	name    string
	run     func(*toxiproxy.Proxy, func())
	method  string
	pattern string
}

func TestProxyScopes_ReleaseAndReport(t *testing.T) {
	for _, scope := range []failfastScope{
		{"During", func(p *toxiproxy.Proxy, fn func()) { p.During(fn, toxiproxy.Latency(0, 0)) },
			http.MethodDelete, "/proxies/*/toxics/*"},
		{"WhileDown", (*toxiproxy.Proxy).WhileDown, http.MethodPost, "/proxies/*"},
	} {
		for _, mode := range []string{"return", "panic", "fatal"} {
			for _, release := range []string{"success", "failure"} {
				t.Run(scope.name+"/"+mode+"/"+release, func(t *testing.T) {
					checkFailfastScope(t, scope, mode, release)
				})
			}
		}
	}
}

func checkFailfastScope(t *testing.T, scope failfastScope, mode, release string) {
	t.Helper()
	server := newControlErrorServer(t)
	p := toxiproxy.New(t, httpUpstream(t), toxiproxy.WithClient(server.client))
	var called, returned, failedBeforeCleanup bool
	var recovered any
	var start, runs int
	var beforeCleanup []toxiproxy.Event
	failed, output := dokimetest.FailedOutput(func(nested *testing.T) {
		runs++
		called, returned, failedBeforeCleanup = false, false, false
		recovered, beforeCleanup = nil, nil
		start = len(p.History())
		defer func() {
			recovered = recover()
			failedBeforeCleanup = nested.Failed()
			beforeCleanup = p.History()
		}()
		scope.run(p.ForTest(nested), func() {
			called = true
			if release == "failure" {
				server.failNext(scope.method, scope.pattern, false)
			}
			switch mode {
			case "panic":
				panic("scope panic")
			case "fatal":
				nested.Fatal("intentional scoped failure")
			}
		})
		returned = true
	})
	wantFailed := release == "failure" || mode == "fatal"
	if !called || failed != wantFailed || failedBeforeCleanup != wantFailed ||
		returned != (mode == "return" && release == "success") {
		t.Fatalf("scope flow: called=%v, failed=%v, failed before cleanup=%v, returned=%v",
			called, failed, failedBeforeCleanup, returned)
	}
	var wantPanic any
	if mode == "panic" {
		wantPanic = "scope panic"
	}
	if recovered != wantPanic {
		t.Fatalf("scope replaced the callback panic: got %v, want %v", recovered, wantPanic)
	}
	// If the release fails, the cleanup tries it again, so the history has 1
	// more event.
	wantAfter := 2
	if release == "failure" {
		wantAfter = 3
		if strings.Count(output, "injected control failure") != runs {
			t.Fatalf("restoration error was lost during %s:\n%s", mode, output)
		}
		if beforeCleanup[len(beforeCleanup)-1].Err == nil {
			t.Fatalf("failed release was not recorded: %v", summary(beforeCleanup))
		}
	}
	final := p.History()
	if len(beforeCleanup)-start != 2 || len(final)-start != wantAfter || final[len(final)-1].Err != nil {
		t.Fatalf("restoration timing: before=%v, after=%v", summary(beforeCleanup[start:]), summary(final[start:]))
	}
	assertHTTPForwarding(t, p.Control())
}

func TestProxyControl_SharesState(t *testing.T) {
	p := toxiproxy.New(t, httpUpstream(t))
	control := p.Control()
	if p.Name() != control.Name() || p.Addr() != control.Addr() ||
		p.ListenAddr() != control.ListenAddr() || p.Upstream() != control.Upstream() {
		t.Fatal("handle metadata differs from its control")
	}
	fault := p.Add(toxiproxy.Latency(0, 0))
	if fault.Name() != fault.Control().Name() || !slices.Equal(fault.Names(), fault.Control().Names()) ||
		!slices.Equal(summary(control.History()), summary(p.History())) {
		t.Fatal("fault handle or history differs from its control")
	}
	if err := fault.Control().Remove(); err != nil {
		t.Fatal(err)
	}
	fault.Remove()
	outage := p.Down()
	if err := outage.Control().Restore(); err != nil {
		t.Fatal(err)
	}
	outage.Restore()
	assertHTTPForwarding(t, control)
	if err := control.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestProxyDialContext_ReturnsErrors(t *testing.T) {
	t.Parallel()
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	onlyTCP := func(err error) bool { return err != nil && strings.Contains(err.Error(), "only TCP") }
	for _, tc := range []struct {
		name    string
		network string
		ctx     context.Context
		down    bool
		check   func(error) bool
	}{
		{name: "udp", network: "udp", check: onlyTCP},
		{name: "unix", network: "unix", check: onlyTCP},
		{name: "empty network", network: "", check: onlyTCP},
		{name: "canceled", network: "tcp", ctx: canceled, check: func(err error) bool {
			return errors.Is(err, context.Canceled)
		}},
		{name: "outage", network: "tcp", down: true, check: func(err error) bool { return err != nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			upstream := echoUpstream(t)
			var conn net.Conn
			var err error
			// A failed dial can be the result that the test expects, so
			// DialContext returns the error and does not fail the test.
			failed := dokimetest.Failed(func(nested *testing.T) {
				p := toxiproxy.New(nested, upstream)
				if tc.down {
					p.Down()
				}
				ctx := tc.ctx
				if ctx == nil {
					var cancelTimeout context.CancelFunc
					ctx, cancelTimeout = context.WithTimeout(nested.Context(), 5*time.Second)
					defer cancelTimeout()
				}
				conn, err = p.DialContext(ctx, tc.network, "ignored.invalid:1")
			})
			if conn != nil {
				conn.Close()
				t.Fatal("DialContext returned a connection")
			}
			if failed {
				t.Fatal("DialContext failed the test")
			}
			if !tc.check(err) {
				t.Fatalf("DialContext error = %v", err)
			}
		})
	}
}

func TestProxyScopes_ApplyWhileCallbackRuns(t *testing.T) {
	t.Parallel()
	p := toxiproxy.New(t, echoUpstream(t))
	p.During(func() { assertTruncated(t, dialProxy(t, p.Control())) }, toxiproxy.Latency(0, 0), toxiproxy.LimitData(4))
	assertEcho(t, p.Control())
	p.WhileDown(func() { assertNotListening(t, p.Addr()) })
	assertEcho(t, p.Control())
	// WhileDown keeps an outage that started before it.
	outer := p.Down()
	p.WhileDown(func() { assertNotListening(t, p.Addr()) })
	assertNotListening(t, p.Addr())
	outer.Restore()
	assertEcho(t, p.Control())
	want := []string{
		"add fault-1", "remove fault-1", "down 1", "restore 0", "down 1", "down 2", "restore 1", "restore 0",
	}
	if got := summary(p.Control().History()); !slices.Equal(got, want) {
		t.Fatalf("history = %v, want %v", got, want)
	}
}

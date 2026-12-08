package dokime_test

import (
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/ext"
	"github.com/sollniss/dokime/httpenv"
)

// leakyCaller calls the upstream and never closes the response body, so its
// connection stays open after the test.
func leakyCaller(client *http.Client) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		resp, err := client.Get("https://api.example/x")
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		_ = resp // The handler never closes the body.
	})
}

func okStub() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })
}

// acceptAll accepts the connections of ln until ln closes.
func acceptAll(ln net.Listener) {
	go func() {
		for {
			if _, err := ln.Accept(); err != nil {
				return
			}
		}
	}()
}

// leakingUpstream returns the body of a sub-test. The body sends a request to
// an application that leaks its connection to the upstream.
func leakingUpstream(opts ...dokime.EnvironmentOption) func(t *testing.T) {
	return func(t *testing.T) {
		env, err := httpenv.New(func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			return leakyCaller(httpenv.EgressClientFor(s))
		}, append([]dokime.EnvironmentOption{httpenv.WithUpstream("api.example", okStub())}, opts...)...)
		if err != nil {
			t.Fatal(err)
		}
		env.Run(t, func(s *httpenv.Session) {
			s.App.GET("/").Expect().Status(http.StatusOK)
		})
	}
}

// leakTestClientResponse leaves a response of the test client open.
func leakTestClientResponse(t *testing.T) {
	httpenv.Run(t, okStub(), func(s *httpenv.Session) {
		resp, err := s.App.Client().Get(s.App.BaseURL() + "/")
		if err != nil {
			t.Fatal(err)
		}
		_ = resp // The test does not close the body.
	})
}

// leakEndpointConn leaves a connection to an endpoint of [ext.Network] open,
// as an outside protocol package can do.
func leakEndpointConn(t *testing.T) {
	httpenv.Run(t, nil, func(s *httpenv.Session) {
		n := ext.NetworkFor(s)
		ep, err := n.Listen("bus", "bus.internal:4222")
		if err != nil {
			t.Fatal(err)
		}
		acceptAll(ep)
		if _, err = n.DialContext(s.Context(), "tcp", "bus.internal:4222"); err != nil {
			t.Fatal(err)
		}
	})
}

// leakTrackedDial returns the body of a sub-test that leaves a connection of
// TrackDial to addr open.
func leakTrackedDial(addr string) func(t *testing.T) {
	return func(t *testing.T) {
		httpenv.Run(t, nil, func(s *httpenv.Session) {
			dial := ext.NetworkFor(s).TrackDial(nil)
			if _, err := dial(s.Context(), "tcp", addr); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestTeardown_OpenConnectionFailsTest(t *testing.T) {
	defer dokime.SetTeardownWait(100 * time.Millisecond)()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	acceptAll(ln)

	tests := []struct {
		name string
		run  func(t *testing.T)
		want string
	}{
		{name: "plain upstream", run: leakingUpstream(httpenv.WithoutUpstreamTLS()), want: "api.example:80"},
		{name: "TLS upstream", run: leakingUpstream(httpenv.WithoutUpstreamHTTP2()), want: "api.example:443"},
		{
			name: "deterministic crypto",
			run:  leakingUpstream(httpenv.WithoutUpstreamHTTP2(), dokime.WithDeterministicCrypto()),
			want: "api.example:443",
		},
		{name: "response of the test client", run: leakTestClientResponse, want: "1 connection(s) are still open"},
		{name: "endpoint of ext.Network", run: leakEndpointConn, want: "bus.internal:4222"},
		{name: "TrackDial on real TCP", run: leakTrackedDial(ln.Addr().String()), want: ln.Addr().String()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			failed, output := dokimetest.FailedOutput(tt.run)
			if !failed || !strings.Contains(output, "1 connection(s) are still open") ||
				!strings.Contains(output, tt.want) {
				t.Errorf("expected the open connection to fail the test with %q, output:\n%s", tt.want, output)
			}
		})
	}
}

func TestTeardown_ClosedConnectionsPassTest(t *testing.T) {
	httpenv.Run(t, okStub(), func(s *httpenv.Session) {
		resp, err := s.App.Client().Get(s.App.BaseURL() + "/")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		s.Run("child", func(_ *testing.T, s *httpenv.Session) {
			s.App.GET("/").Expect().Status(http.StatusOK)
		})
	})
}

func TestLeakInBubbleProbe(t *testing.T) {
	// This test leaks a connection in a bubble. The bubble then panics, so
	// TestTeardown_LeakInBubbleIsReportedBeforeDeadlock runs it in a new
	// process.
	if os.Getenv("DOKIME_LEAK_PROBE") == "" {
		t.Skip("only runs in the process of TestTeardown_LeakInBubbleIsReportedBeforeDeadlock")
	}
	env, err := httpenv.New(func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
		return leakyCaller(httpenv.EgressClientFor(s))
	}, httpenv.WithUpstream("api.example", okStub()), httpenv.WithoutUpstreamHTTP2())
	if err != nil {
		t.Fatal(err)
	}
	env.RunInBubble(t, func(s *httpenv.Session) {
		s.App.GET("/").Expect().Status(http.StatusOK)
	})
}

func TestTeardown_LeakInBubbleIsReportedBeforeDeadlock(t *testing.T) {
	// The goroutines of the open connection still wait when the bubble ends,
	// so the bubble panics with a deadlock. The message of dokime must come
	// first. The 5 seconds of the wait pass on the fake clock.
	cmd := exec.Command(os.Args[0], "-test.run=^TestLeakInBubbleProbe$")
	cmd.Env = append(os.Environ(), "DOKIME_LEAK_PROBE=1")
	start := time.Now()
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("the probe passed:\n%s", out)
	}
	msg := strings.Index(string(out), "1 connection(s) are still open 5s after the test: [api.example:443]")
	panicAt := strings.Index(string(out), "deadlock")
	if msg < 0 || panicAt < 0 || msg > panicAt {
		t.Errorf("want the message of dokime before the deadlock panic:\n%s", out)
	}
	if d := time.Since(start); d > 4*time.Second {
		t.Errorf("the probe took %v, want the wait on the fake clock", d)
	}
}

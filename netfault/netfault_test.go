package netfault_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/netfault"
)

// outcome is what the application saw for 1 call to the upstream.
type outcome struct {
	Status  int           `json:"status"`
	Body    string        `json:"body"`
	Err     string        `json:"err"`
	Elapsed time.Duration `json:"elapsed"`
}

// callerApp calls the upstream at the path of each request, with the method
// of the request. The call has a timeout of 1 second.
func callerApp(client *http.Client, base string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), time.Second)
		defer cancel()
		start := time.Now()
		var out outcome
		req, _ := http.NewRequestWithContext(ctx, r.Method, base+r.URL.Path, strings.NewReader(""))
		resp, err := client.Do(req)
		if err == nil {
			var body []byte
			body, err = io.ReadAll(resp.Body)
			resp.Body.Close()
			out.Status, out.Body = resp.StatusCode, string(body)
		}
		if err != nil {
			out.Err = err.Error()
		}
		out.Elapsed = time.Since(start)
		_ = json.NewEncoder(w).Encode(out)
	})
}

// upstream is the fake upstream. /close answers with "Connection: close", so
// each call opens a new connection. /big sends 10 KiB, and /huge 300 KiB.
func upstream() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/ok", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })
	mux.HandleFunc("/close", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Connection", "close")
		_, _ = io.WriteString(w, "ok")
	})
	mux.HandleFunc("/big", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", 10<<10)))
	})
	mux.HandleFunc("/huge", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", 300<<10)))
	})
	return mux
}

// newEnv creates an environment whose application calls the upstream
// "api.example" with faults. The upstream answers plain HTTP/1.1,
// so the offsets count the bytes of the requests.
func newEnv(t *testing.T) *httpenv.Environment {
	t.Helper()
	base := "https://api.example"
	all := []dokime.EnvironmentOption{
		httpenv.WithUpstream("api.example", upstream()),
		netfault.WithFaults("api.example"),
		httpenv.WithoutUpstreamTLS(),
		httpenv.WithoutUpstreamHTTP2(),
	}
	env, err := httpenv.New(func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
		return callerApp(httpenv.EgressClientFor(s), base)
	}, all...)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

// about reports whether d is want plus the few nanoseconds between 2 arrivals
// in a bubble.
func about(d, want time.Duration) bool { return d >= want && d-want < time.Microsecond }

func call(s *httpenv.Session, method, path string) outcome {
	var out outcome
	s.App.WithMethod(method, path).Expect().Status(http.StatusOK).As(&out)
	return out
}

func TestLatency_DelaysEachDirection(t *testing.T) {
	for _, tc := range []struct {
		name   string
		effect netfault.Effect
		want   time.Duration
	}{
		// The request and the response each take 40ms.
		{"both", netfault.Latency(40*time.Millisecond, 0), 80 * time.Millisecond},
		{"downstream", netfault.Latency(40*time.Millisecond, 0).In(netfault.Downstream), 40 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			newEnv(t).RunInBubble(t, func(s *httpenv.Session) {
				netfault.NetworkFor(s, "api.example").Add(tc.effect)
				if out := call(s, http.MethodGet, "/ok"); out.Err != "" || !about(out.Elapsed, tc.want) {
					t.Errorf("call: %+v, want ok after %v", out, tc.want)
				}
			})
		})
	}
}

func TestLatency_RepeatsWithTLSAndHTTP2(t *testing.T) {
	env, err := httpenv.New(func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
		return callerApp(httpenv.EgressClientFor(s), "https://api.example")
	}, httpenv.WithUpstream("api.example", upstream()), netfault.WithFaults("api.example"))
	if err != nil {
		t.Fatal(err)
	}
	var first time.Duration
	for range 2 {
		env.RunInBubble(t, func(s *httpenv.Session) {
			// HTTP/2 can group its frames differently on each run. All bytes
			// of this call fit in the first jitter window of 4 KiB, so each
			// byte gets the same jitter on each run. Each extra write can add
			// 1ns, so the runs can differ by a few nanoseconds.
			netfault.NetworkFor(s, "api.example").Add(netfault.Latency(10*time.Millisecond, 5*time.Millisecond))
			out := call(s, http.MethodGet, "/ok")
			// The TLS handshake needs 1 round trip before the request. The
			// request needs 1 more. Each of the 4 trips takes at least 5ms.
			if out.Err != "" || out.Body != "ok" || out.Elapsed < 20*time.Millisecond {
				t.Errorf("call: %+v, want ok after the round trips", out)
			}
			if first == 0 {
				first = out.Elapsed
			} else if max(out.Elapsed, first)-min(out.Elapsed, first) >= time.Microsecond {
				t.Errorf("second run took %v, first run %v", out.Elapsed, first)
			}
		})
	}
}

func TestLatency_JitterRepeatsOnEachRun(t *testing.T) {
	env := newEnv(t)
	var runs [2][]time.Duration
	for i := range runs {
		env.RunInBubble(t, func(s *httpenv.Session) {
			netfault.NetworkFor(s, "api.example").Add(netfault.Latency(50*time.Millisecond, 50*time.Millisecond))
			for range 5 {
				runs[i] = append(runs[i], call(s, http.MethodGet, "/close").Elapsed)
			}
		})
	}
	if !slices.Equal(runs[0], runs[1]) {
		t.Errorf("the runs differ: %v and %v", runs[0], runs[1])
	}
	if slices.Min(runs[0]) == slices.Max(runs[0]) {
		t.Errorf("all calls took %v, want different jitters", runs[0][0])
	}
	for _, d := range runs[0] {
		if d < 0 || d > 200*time.Millisecond {
			t.Errorf("call took %v, want at most 2 times 100ms", d)
		}
	}
}

func TestResetAfter_ResetsConnection(t *testing.T) {
	newEnv(t).RunInBubble(t, func(s *httpenv.Session) {
		net := netfault.NetworkFor(s, "api.example")
		f := net.Add(netfault.ResetAfter(netfault.Downstream, 0))
		if out := call(s, http.MethodGet, "/ok"); !strings.Contains(out.Err, "connection reset by peer") {
			t.Errorf("call: %+v, want a reset", out)
		}
		f.Remove()
		if out := call(s, http.MethodGet, "/ok"); out.Err != "" || out.Body != "ok" {
			t.Errorf("call after Remove: %+v", out)
		}
		events := net.History()
		if !slices.ContainsFunc(events, func(e netfault.Event) bool {
			return e.What == "reset" && e.Dir == netfault.Downstream && e.Offset == 0
		}) {
			t.Errorf("events have no reset: %v", events)
		}
	})
}

func TestCloseAfter_TruncatesResponse(t *testing.T) {
	newEnv(t).RunInBubble(t, func(s *httpenv.Session) {
		// The headers are less than 1000 bytes, so the close cuts the body.
		netfault.NetworkFor(s, "api.example").Add(netfault.CloseAfter(netfault.Downstream, 1000))
		out := call(s, http.MethodGet, "/big")
		if !strings.Contains(out.Err, "unexpected EOF") {
			t.Errorf("call: err %q, want unexpected EOF", out.Err)
		}
	})
}

func TestBlackholeAfter_StallsUntilTimeout(t *testing.T) {
	newEnv(t).RunInBubble(t, func(s *httpenv.Session) {
		netfault.NetworkFor(s, "api.example").Add(netfault.BlackholeAfter(netfault.Downstream, 0))
		out := call(s, http.MethodGet, "/ok")
		if !strings.Contains(out.Err, "context deadline exceeded") || !about(out.Elapsed, time.Second) {
			t.Errorf("call: %+v, want the timeout after 1s", out)
		}
	})
}

func TestDown_RefusesDials(t *testing.T) {
	newEnv(t).RunInBubble(t, func(s *httpenv.Session) {
		net := netfault.NetworkFor(s, "api.example")
		outage := net.Down()
		if out := call(s, http.MethodGet, "/ok"); !strings.Contains(out.Err, "connect: connection refused") {
			t.Errorf("call during the outage: %+v", out)
		}
		outage.Restore()
		if out := call(s, http.MethodGet, "/ok"); out.Err != "" {
			t.Errorf("call after Restore: %+v", out)
		}
	})
}

func TestDown_ClosesOpenConnections(t *testing.T) {
	newEnv(t).RunInBubble(t, func(s *httpenv.Session) {
		net := netfault.NetworkFor(s, "api.example")
		// The first call leaves an idle connection in the pool.
		if out := call(s, http.MethodGet, "/ok"); out.Err != "" {
			t.Fatalf("first call: %+v", out)
		}
		net.Down()
		// The stopped upstream closed the idle connection, so the client
		// dials again, and the dial is refused.
		if out := call(s, http.MethodGet, "/ok"); !strings.Contains(out.Err, "connection refused") {
			t.Errorf("call during the outage: %+v, want connection refused", out)
		}
	})
}

func TestSelector_PicksConnections(t *testing.T) {
	for _, tc := range []struct {
		name string
		sel  netfault.Selector
		want []int
	}{
		{"Nth", netfault.Nth(2), []int{2}},
		{"Where", netfault.Where(func(c netfault.Conn) bool { return c.Ordinal != 2 }), []int{1, 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			newEnv(t).RunInBubble(t, func(s *httpenv.Session) {
				netfault.NetworkFor(s, "api.example").
					On(tc.sel).Add(netfault.ResetAfter(netfault.Downstream, 0))
				var failed []int
				for i := 1; i <= 3; i++ {
					if out := call(s, http.MethodGet, "/close"); out.Err != "" {
						failed = append(failed, i)
					}
				}
				if !slices.Equal(failed, tc.want) {
					t.Errorf("failed calls %v, want %v", failed, tc.want)
				}
			})
		})
	}
}

func TestFirstBytes_MatchesRequestPrefix(t *testing.T) {
	newEnv(t).RunInBubble(t, func(s *httpenv.Session) {
		netfault.NetworkFor(s, "api.example").
			On(netfault.FirstBytes("POST /close")).Add(netfault.ResetAfter(netfault.Downstream, 0))
		if out := call(s, http.MethodGet, "/close"); out.Err != "" {
			t.Errorf("GET: %+v, want no fault", out)
		}
		if out := call(s, http.MethodPost, "/close"); !strings.Contains(out.Err, "reset") {
			t.Errorf("POST: %+v, want a reset", out)
		}
	})
}

func TestSometimes_RepeatsOnEachRun(t *testing.T) {
	env := newEnv(t)
	var runs [2][]int
	for i := range runs {
		env.RunInBubble(t, func(s *httpenv.Session) {
			netfault.NetworkFor(s, "api.example").
				On(netfault.Sometimes(0.5)).Add(netfault.ResetAfter(netfault.Downstream, 0))
			for c := 1; c <= 20; c++ {
				if out := call(s, http.MethodGet, "/close"); out.Err != "" {
					runs[i] = append(runs[i], c)
				}
			}
		})
	}
	if !slices.Equal(runs[0], runs[1]) {
		t.Errorf("the runs failed different calls: %v and %v", runs[0], runs[1])
	}
	if len(runs[0]) == 0 || len(runs[0]) == 20 {
		t.Errorf("failed calls %v, want some", runs[0])
	}
}

func TestSlicer_DelaysParts(t *testing.T) {
	newEnv(t).RunInBubble(t, func(s *httpenv.Session) {
		netfault.NetworkFor(s, "api.example").
			Add(netfault.Slicer(1024, 0, 10*time.Millisecond).In(netfault.Downstream))
		out := call(s, http.MethodGet, "/big")
		// The response has about 10 KiB plus the headers, so 10 delays.
		if out.Err != "" || len(out.Body) != 10<<10 || !about(out.Elapsed, 100*time.Millisecond) {
			t.Errorf("call: err %q, %d bytes after %v, want 10 KiB after 100ms", out.Err, len(out.Body), out.Elapsed)
		}
	})
}

func TestBandwidth_LimitsRate(t *testing.T) {
	newEnv(t).RunInBubble(t, func(s *httpenv.Session) {
		netfault.NetworkFor(s, "api.example").
			Add(netfault.Bandwidth(20 << 10).In(netfault.Downstream))
		out := call(s, http.MethodGet, "/big")
		// 10 KiB of the body plus the headers at 20 KiB per second.
		if out.Err != "" || out.Elapsed < 500*time.Millisecond || out.Elapsed > 520*time.Millisecond {
			t.Errorf("call: err %q after %v, want about 500ms", out.Err, out.Elapsed)
		}
	})
}

func TestWithFaults_RejectsUnknownUpstream(t *testing.T) {
	_, err := httpenv.New(func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
		httpenv.WithUpstream("api.example", upstream()),
		netfault.WithFaults("nope"),
	)
	if err == nil || !strings.Contains(err.Error(), `"nope"; registered: api.example`) {
		t.Errorf("err = %v, want an error that names the upstream and the registered upstreams", err)
	}
}

func TestNetworkFor_Fails(t *testing.T) {
	for _, tc := range []struct {
		name, lookup string
		opts         []dokime.EnvironmentOption
		want         string
	}{
		{
			name:   "unknown name",
			lookup: "nope",
			opts:   []dokime.EnvironmentOption{netfault.WithFaults("api.example")},
			want:   `"nope"; registered: api.example`,
		},
		{
			name:   "without WithFaults",
			lookup: "api.example",
			want:   `add netfault.WithFaults("api.example")`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failed, output := dokimetest.FailedOutput(func(t *testing.T) {
				opts := append([]dokime.EnvironmentOption{httpenv.WithUpstream("api.example", upstream())}, tc.opts...)
				env, err := httpenv.New(
					func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
					opts...,
				)
				if err != nil {
					t.Fatal(err)
				}
				env.Run(t, func(s *httpenv.Session) { netfault.NetworkFor(s, tc.lookup) })
			})
			if !failed || !strings.Contains(output, tc.want) {
				t.Errorf("failed %v, output:\n%s", failed, output)
			}
		})
	}
}

func TestWithFaults_AcceptsAlias(t *testing.T) {
	env, err := httpenv.New(func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
		return callerApp(httpenv.EgressClientFor(s), "http://api.example")
	},
		httpenv.WithUpstream("api.example", upstream(), dokime.WithName("pay"), dokime.WithAliases("payments")),
		netfault.WithFaults("payments"),
	)
	if err != nil {
		t.Fatal(err)
	}
	env.RunInBubble(t, func(s *httpenv.Session) {
		// All names of the upstream give the same network.
		netfault.NetworkFor(s, "pay").Add(netfault.ResetAfter(netfault.Downstream, 0))
		if got := netfault.NetworkFor(s, "api.example").Name(); got != "pay" {
			t.Errorf("Name() = %q, want pay", got)
		}
		if out := call(s, http.MethodGet, "/ok"); out.Err == "" {
			t.Errorf("call: %+v, want a reset", out)
		}
	})
}

func TestAdd_InvalidEffectFailsTest(t *testing.T) {
	failed, output := dokimetest.FailedOutput(func(t *testing.T) {
		newEnv(t).Run(t, func(s *httpenv.Session) {
			netfault.NetworkFor(s, "api.example").Add(netfault.Latency(time.Millisecond, time.Second))
		})
	})
	if !failed || !strings.Contains(output, "jitter must not be more than delay") {
		t.Errorf("failed %v, output:\n%s", failed, output)
	}
}

func TestNetwork_FailedTestLogsEvents(t *testing.T) {
	failed, output := dokimetest.FailedOutput(func(t *testing.T) {
		newEnv(t).RunInBubble(t, func(s *httpenv.Session) {
			netfault.NetworkFor(s, "api.example").Add(netfault.ResetAfter(netfault.Downstream, 0))
			call(s, http.MethodGet, "/ok")
			s.T().Error("intentional failure")
		})
	})
	if !failed || !strings.Contains(output, "netfault: events of api.example (GOMAXPROCS=") ||
		!strings.Contains(output, "dokime: RNG seed was") ||
		!strings.Contains(output, "conn 1 downstream at byte 0: reset") {
		t.Errorf("failed %v, output:\n%s", failed, output)
	}
}

func TestAdd_FaultEndsWithSubTest(t *testing.T) {
	newEnv(t).Run(t, func(s *httpenv.Session) {
		s.Run("with fault", func(t *testing.T, s *httpenv.Session) {
			netfault.NetworkFor(s, "api.example").Add(netfault.ResetAfter(netfault.Downstream, 0))
			if out := call(s, http.MethodGet, "/close"); out.Err == "" {
				t.Errorf("call in the sub-test: %+v, want a reset", out)
			}
		})
		if out := call(s, http.MethodGet, "/close"); out.Err != "" {
			t.Errorf("call after the sub-test: %+v, want no fault", out)
		}
	})
}

func TestLatency_DelaysOutsideBubble(t *testing.T) {
	newEnv(t).Run(t, func(s *httpenv.Session) {
		netfault.NetworkFor(s, "api.example").Add(netfault.Latency(20*time.Millisecond, 0))
		out := call(s, http.MethodGet, "/ok")
		if out.Err != "" || out.Elapsed < 40*time.Millisecond {
			t.Errorf("call: %+v, want ok after at least 40ms on the real clock", out)
		}
	})
}

// newReplayEnv sets GOMAXPROCS to 1 until the end of the test. The application
// of the environment calls "api.example" over TLS and HTTP/2 with
// [dokime.WithDeterministicCrypto].
func newReplayEnv(t *testing.T) *httpenv.Environment {
	t.Helper()
	if raceEnabled {
		t.Skip("the race detector changes the order of the goroutines on purpose")
	}
	procs := runtime.GOMAXPROCS(1)
	t.Cleanup(func() { runtime.GOMAXPROCS(procs) })
	env, err := httpenv.New(func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
		return callerApp(httpenv.EgressClientFor(s), "https://api.example")
	},
		httpenv.WithUpstream("api.example", upstream()),
		netfault.WithFaults("api.example"),
		dokime.WithDeterministicCrypto(),
	)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestHTTP2_RepeatsBytesWithOneProcessor(t *testing.T) {
	// With a bandwidth limit, the time of each call depends on the number of
	// bytes on the connection. So the times show a change of the bytes.
	env := newReplayEnv(t)
	var first []outcome
	for run := range 30 {
		env.RunInBubble(t, func(s *httpenv.Session) {
			netfault.NetworkFor(s, "api.example").Add(netfault.Bandwidth(1 << 20))
			outs := []outcome{
				call(s, http.MethodGet, "/ok"),
				call(s, http.MethodPost, "/ok"),
				call(s, http.MethodGet, "/huge"),
			}
			if outs[2].Err != "" || len(outs[2].Body) != 300<<10 {
				t.Fatalf("huge call: err %q, %d bytes", outs[2].Err, len(outs[2].Body))
			}
			if run == 0 {
				first = outs
				return
			}
			for i := range outs {
				if outs[i].Elapsed != first[i].Elapsed {
					t.Fatalf("run %d, call %d took %v, first run %v", run, i, outs[i].Elapsed, first[i].Elapsed)
				}
			}
		})
	}
}

func TestHTTP2_RepeatsWritesWithoutFaults(t *testing.T) {
	// In a bubble, each arrival on a network without faults gets its own
	// instant. So with 1 processor, HTTP/2 writes the same frames in the same
	// writes on each run.
	env := newReplayEnv(t)
	var first string
	for run := range 30 {
		env.RunInBubble(t, func(s *httpenv.Session) {
			var log strings.Builder
			netfault.SetWriteLog(netfault.NetworkFor(s, "api.example"), func(conn int, dir netfault.Direction, n int) {
				fmt.Fprintf(&log, "%d %v %d\n", conn, dir, n)
			})
			for _, path := range []string{"/ok", "/huge", "/ok"} {
				if out := call(s, http.MethodGet, path); out.Err != "" {
					t.Fatalf("call %s: %s", path, out.Err)
				}
			}
			if run == 0 {
				first = log.String()
			} else if got := log.String(); got != first {
				t.Fatalf("run %d wrote other bytes:\n%s\nfirst run:\n%s", run, got, first)
			}
		})
	}
}

func TestNetwork_TeardownResetsDelayedConnections(t *testing.T) {
	// In a bubble, time stops when the test body returns. Without the reset
	// at teardown, an HTTP/2 client waits for a delayed frame. Then the bubble
	// panics with a deadlock. The wait depends on the order of the goroutines,
	// so the test runs the case many times.
	stub := http.NewServeMux()
	stub.HandleFunc("POST /v1/charges", func(w http.ResponseWriter, _ *http.Request) {
		// The handler does not read the request body.
		_, _ = io.WriteString(w, `{"id":"ch_1"}`)
	})
	env, err := httpenv.New(func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
		client := httpenv.EgressClientFor(s)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			req, _ := http.NewRequestWithContext(r.Context(), http.MethodPost,
				"https://api.example/v1/charges", strings.NewReader(`{"amount":100}`))
			resp, err := client.Do(req)
			if err != nil {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			// The application closes the body without reading it.
			_ = resp.Body.Close()
			w.WriteHeader(http.StatusAccepted)
		})
	}, httpenv.WithUpstream("api.example", stub), netfault.WithFaults("api.example"))
	if err != nil {
		t.Fatal(err)
	}
	for range 200 {
		env.RunInBubble(t, func(s *httpenv.Session) {
			net := netfault.NetworkFor(s, "api.example")
			reset := net.Add(netfault.ResetAfter(netfault.Downstream, 0))
			s.App.POST("/x").Expect().Status(http.StatusBadGateway)
			reset.Remove()
			net.Add(netfault.Latency(40*time.Millisecond, 10*time.Millisecond))
			s.App.POST("/x").Expect().Status(http.StatusAccepted)
		})
	}
}

type faultSession struct {
	dokime.SessionBase[*faultSession]
	netfault.NetworkMixin

	App httpenv.App
}

func TestNetworkMixin_AppliesToUpstream(t *testing.T) {
	env, err := dokime.NewCustomEnvironment(func(_ *testing.T, s *dokime.FactoryContext) *faultSession {
		return &faultSession{App: httpenv.NewApp(s, callerApp(httpenv.EgressClientFor(s), "https://api.example"))}
	},
		httpenv.WithUpstream("api.example", upstream()),
		netfault.WithFaults("api.example"),
		httpenv.WithoutUpstreamTLS(),
		httpenv.WithoutUpstreamHTTP2(),
	)
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *faultSession) {
		// dokime binds the mixin of each copy. An unbound mixin panics.
		s.Run("child", func(_ *testing.T, s *faultSession) {
			s.Network("api.example").Add(netfault.ResetAfter(netfault.Downstream, 0))
			var out outcome
			s.App.GET("/ok").Expect().Status(http.StatusOK).As(&out)
			if out.Err == "" {
				t.Errorf("the call passed without the reset: %+v", out)
			}
		})
	})
}

// fanOutApp calls GET https://slow.example/ok in the background. 10ms
// later it calls GET https://fast.example/ok and answers with the time of
// that call.
func fanOutApp(client *http.Client) http.Handler {
	get := func(ctx context.Context, url string) error {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.Body.Close()
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		slow := make(chan error, 1)
		go func() { slow <- get(ctx, "https://slow.example/ok") }()
		time.Sleep(10 * time.Millisecond)
		start := time.Now()
		err := get(ctx, "https://fast.example/ok")
		took := time.Since(start)
		if slowErr := <-slow; err == nil {
			err = slowErr
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		_, _ = io.WriteString(w, took.String())
	})
}

func TestLatency_DoesNotDelayOtherUpstreams(t *testing.T) {
	env, err := httpenv.New(func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
		return fanOutApp(httpenv.EgressClientFor(s))
	},
		httpenv.WithUpstream("slow.example", upstream()),
		httpenv.WithUpstream("fast.example", upstream()),
		netfault.WithFaults("slow.example", "fast.example"),
		httpenv.WithoutUpstreamTLS(),
		httpenv.WithoutUpstreamHTTP2(),
	)
	if err != nil {
		t.Fatal(err)
	}
	env.RunInBubble(t, func(s *httpenv.Session) {
		// Only the responses of slow.example take 1s.
		netfault.NetworkFor(s, "slow.example").Add(netfault.Latency(time.Second, 0).In(netfault.Downstream))
		got := s.App.GET("/").Expect().Status(http.StatusOK).String()
		took, parseErr := time.ParseDuration(got)
		if parseErr != nil {
			t.Fatalf("response %q: %v", got, parseErr)
		}
		if took > time.Millisecond {
			t.Errorf("the call to fast.example took %v, want no delay: only slow.example has a latency", took)
		}
	})
}

// headerTimeApp calls GET https://api.example/big and answers with the
// time until the response headers arrived.
func headerTimeApp(client *http.Client) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		start := time.Now()
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.example/big", nil)
		resp, err := client.Do(req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		took := time.Since(start)
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		_, _ = io.WriteString(w, took.String())
	})
}

func TestBandwidth_DeliversEachByteWhenItLeaves(t *testing.T) {
	env, err := httpenv.New(func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
		return headerTimeApp(httpenv.EgressClientFor(s))
	},
		httpenv.WithUpstream("api.example", upstream()),
		netfault.WithFaults("api.example"),
		httpenv.WithoutUpstreamTLS(),
		httpenv.WithoutUpstreamHTTP2(),
	)
	if err != nil {
		t.Fatal(err)
	}
	env.RunInBubble(t, func(s *httpenv.Session) {
		// At 4 KiB per second, the about 150 bytes of the response headers
		// leave after about 40ms. The 10 KiB of the body leave after 2.5s.
		netfault.NetworkFor(s, "api.example").Add(netfault.Bandwidth(4 << 10).In(netfault.Downstream))
		got := s.App.GET("/").Expect().Status(http.StatusOK).String()
		took, parseErr := time.ParseDuration(got)
		if parseErr != nil {
			t.Fatalf("response %q: %v", got, parseErr)
		}
		if took > 100*time.Millisecond {
			t.Errorf("the response headers arrived after %v, want about 40ms at 4 KiB/s", took)
		}
	})
}

package toxiproxy_test

import (
	"encoding/json"
	"errors"
	"io"
	"math"
	"net"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sollniss/dokime/x/toxiproxy"
)

func TestToxic_ConstructorsSetAttributes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		toxic toxiproxy.Toxic
		attrs map[string]any
	}{
		{name: "latency", toxic: toxiproxy.Latency(12*time.Millisecond, 3*time.Millisecond),
			attrs: map[string]any{"latency": int64(12), "jitter": int64(3)}},
		{name: "timeout", toxic: toxiproxy.Timeout(25 * time.Millisecond), attrs: map[string]any{"timeout": int64(25)}},
		{name: "reset_peer", toxic: toxiproxy.ResetPeer(10 * time.Millisecond), attrs: map[string]any{"timeout": int64(10)}},
		{name: "slow_close", toxic: toxiproxy.SlowClose(15 * time.Millisecond), attrs: map[string]any{"delay": int64(15)}},
		{name: "bandwidth", toxic: toxiproxy.Bandwidth(128), attrs: map[string]any{"rate": 128}},
		{name: "limit_data", toxic: toxiproxy.LimitData(4096), attrs: map[string]any{"bytes": int64(4096)}},
		{name: "slicer", toxic: toxiproxy.Slicer(64, 8, 17*time.Microsecond),
			attrs: map[string]any{"average_size": 64, "size_variation": 8, "delay": int64(17)}},
		{name: "custom_type", toxic: toxiproxy.Custom("custom_type", map[string]any{"native": 42}),
			attrs: map[string]any{"native": 42}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.toxic.Type != tc.name || tc.toxic.Stream != toxiproxy.Downstream || tc.toxic.Toxicity != 1 {
				t.Fatalf("constructor defaults = %+v", tc.toxic)
			}
			if !reflect.DeepEqual(tc.toxic.Attributes, tc.attrs) {
				t.Fatalf("attributes = %#v, want %#v", tc.toxic.Attributes, tc.attrs)
			}
		})
	}
}

func TestToxic_String(t *testing.T) {
	t.Parallel()
	got := toxiproxy.Latency(100*time.Millisecond, 0, toxiproxy.WithDirection(toxiproxy.Upstream)).String()
	if want := `latency upstream toxicity=1 {"jitter":0,"latency":100}`; got != want {
		t.Fatalf("String() = %q, want %q", got, want)
	}
}

func TestToxicOption_AppliesToEveryConstructor(t *testing.T) {
	t.Parallel()
	opts := []toxiproxy.ToxicOption{toxiproxy.WithDirection(toxiproxy.Upstream), toxiproxy.WithToxicity(0.25)}
	for _, toxic := range []toxiproxy.Toxic{
		toxiproxy.Latency(0, 0, opts...), toxiproxy.Timeout(0, opts...), toxiproxy.ResetPeer(0, opts...),
		toxiproxy.SlowClose(0, opts...), toxiproxy.Bandwidth(1, opts...), toxiproxy.LimitData(1, opts...),
		toxiproxy.Slicer(1, 0, 0, opts...), toxiproxy.Custom("latency", nil, opts...),
	} {
		t.Run(toxic.Type, func(t *testing.T) {
			t.Parallel()
			if toxic.Stream != toxiproxy.Upstream || toxic.Toxicity != 0.25 {
				t.Fatalf("constructor ignored options: %+v", toxic)
			}
			p := newProxy(t, "127.0.0.1:1")
			fault := addFault(t, p, toxic)
			if err := fault.Remove(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestControlAdd_RejectsInvalidToxic(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		toxic toxiproxy.Toxic
		want  string
	}{
		{name: "zero value", want: "type must not be empty"},
		{name: "nil option", toxic: toxiproxy.Latency(0, 0, nil), want: "nil toxic option"},
		{name: "direction", toxic: toxiproxy.Timeout(0, toxiproxy.WithDirection("sideways")), want: "direction"},
		{name: "negative probability", toxic: toxiproxy.Timeout(0, toxiproxy.WithToxicity(-0.1)), want: "toxicity"},
		{name: "large probability", toxic: toxiproxy.Timeout(0, toxiproxy.WithToxicity(1.1)), want: "toxicity"},
		{name: "NaN", toxic: toxiproxy.Timeout(0, toxiproxy.WithToxicity(float32(math.NaN()))), want: "toxicity"},
		{name: "positive infinity", toxic: toxiproxy.Timeout(0, toxiproxy.WithToxicity(float32(math.Inf(1)))), want: "toxicity"},
		{name: "negative infinity", toxic: toxiproxy.Timeout(0, toxiproxy.WithToxicity(float32(math.Inf(-1)))), want: "toxicity"},
		{name: "negative latency", toxic: toxiproxy.Latency(-time.Millisecond, 0), want: "duration"},
		{name: "latency precision", toxic: toxiproxy.Latency(time.Microsecond, 0), want: "duration"},
		{name: "negative jitter", toxic: toxiproxy.Latency(time.Millisecond, -time.Millisecond), want: "duration"},
		{name: "jitter precision", toxic: toxiproxy.Latency(time.Millisecond, time.Microsecond), want: "duration"},
		{name: "large jitter", toxic: toxiproxy.Latency(time.Millisecond, 2*time.Millisecond), want: "jitter"},
		{name: "negative timeout", toxic: toxiproxy.Timeout(-time.Millisecond), want: "duration"},
		{name: "timeout precision", toxic: toxiproxy.Timeout(time.Millisecond + time.Nanosecond), want: "duration"},
		{name: "negative reset", toxic: toxiproxy.ResetPeer(-time.Millisecond), want: "duration"},
		{name: "reset precision", toxic: toxiproxy.ResetPeer(time.Microsecond), want: "duration"},
		{name: "negative slow close", toxic: toxiproxy.SlowClose(-time.Millisecond), want: "duration"},
		{name: "slow close precision", toxic: toxiproxy.SlowClose(time.Microsecond), want: "duration"},
		{name: "zero bandwidth", toxic: toxiproxy.Bandwidth(0), want: "rate must be positive"},
		{name: "negative bandwidth", toxic: toxiproxy.Bandwidth(-1), want: "rate must be positive"},
		{name: "zero limit", toxic: toxiproxy.LimitData(0), want: "limit must be positive"},
		{name: "negative limit", toxic: toxiproxy.LimitData(-1), want: "limit must be positive"},
		{name: "zero slice", toxic: toxiproxy.Slicer(0, 0, 0), want: "slicer requires"},
		{name: "negative slice", toxic: toxiproxy.Slicer(-1, 0, 0), want: "slicer requires"},
		{name: "negative variation", toxic: toxiproxy.Slicer(1, -1, 0), want: "slicer requires"},
		{name: "equal variation", toxic: toxiproxy.Slicer(1, 1, 0), want: "slicer requires"},
		{name: "large variation", toxic: toxiproxy.Slicer(1, 2, 0), want: "slicer requires"},
		{name: "negative slice delay", toxic: toxiproxy.Slicer(1, 0, -time.Microsecond), want: "duration"},
		{name: "slice precision", toxic: toxiproxy.Slicer(1, 0, time.Nanosecond), want: "duration"},
		{name: "unencodable attributes", toxic: toxiproxy.Custom("latency", map[string]any{"bad": make(chan int)}),
			want: "encode toxic"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := newProxy(t, httpUpstream(t))
			fault, err := p.Add(tc.toxic)
			if fault != nil || !errors.Is(err, toxiproxy.ErrInvalidToxic) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Add = %v, %v; want nil fault and ErrInvalidToxic with %q", fault, err, tc.want)
			}
			if !strings.Contains(err.Error(), p.Name()) || !strings.Contains(err.Error(), p.Upstream()) {
				t.Fatalf("error lacks proxy context: %v", err)
			}
			if len(p.History()) != 0 {
				t.Fatalf("rejected toxic changed history: %v", p.History())
			}
			assertHTTPForwarding(t, p)
		})
	}
	t.Run("no toxics", func(t *testing.T) {
		t.Parallel()
		p := newProxy(t, "127.0.0.1:1")
		if fault, err := p.Add(); fault != nil || !errors.Is(err, toxiproxy.ErrInvalidToxic) {
			t.Fatalf("Add() = %v, %v", fault, err)
		}
	})
}

func TestControlAdd_BackendErrorRollsBack(t *testing.T) {
	t.Parallel()
	for _, mode := range backendModes() {
		for _, tc := range []struct {
			name  string
			toxic toxiproxy.Toxic
		}{
			{name: "unknown type", toxic: toxiproxy.Custom("not-a-toxic", nil)},
			{name: "invalid attribute", toxic: toxiproxy.Custom("latency", map[string]any{"latency": "invalid"})},
		} {
			t.Run(mode.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				p := newProxy(t, httpUpstream(t), mode.options(t)...)
				fault, err := p.Add(tc.toxic)
				if fault != nil || err == nil || errors.Is(err, toxiproxy.ErrInvalidToxic) ||
					!strings.Contains(err.Error(), "add") {
					t.Fatalf("Add = %v, %v; want a backend error", fault, err)
				}
				if want := []string{"add fault-1 !", "remove fault-1"}; !slices.Equal(summary(p.History()), want) {
					t.Fatalf("history = %v, want %v", summary(p.History()), want)
				}
				assertHTTPForwarding(t, p)
			})
		}
	}
}

func TestControlAdd_AppliesGroup(t *testing.T) {
	t.Parallel()
	for _, mode := range backendModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			p := newProxy(t, echoUpstream(t), mode.options(t)...)
			fault := addFault(t, p, toxiproxy.Latency(0, 0), toxiproxy.LimitData(4))
			if fault.Name() != "fault-1" || !slices.Equal(fault.Names(), []string{"fault-1.1", "fault-1.2"}) {
				t.Fatalf("group names = %q %v", fault.Name(), fault.Names())
			}
			assertTruncated(t, dialProxy(t, p))
			if err := fault.Remove(); err != nil {
				t.Fatal(err)
			}
			assertEcho(t, p)

			partial, err := p.Add(toxiproxy.LimitData(4), toxiproxy.Custom("not-a-toxic", nil))
			if partial != nil || err == nil {
				t.Fatalf("partial group = %v, %v", partial, err)
			}
			assertEcho(t, p)
			want := []string{"add fault-1", "remove fault-1", "add fault-2 !", "remove fault-2"}
			if got := summary(p.History()); !slices.Equal(got, want) {
				t.Fatalf("history = %v, want %v", got, want)
			}
			if got := p.History()[0].Toxics; len(got) != 2 || got[0].Type != "latency" || got[1].Type != "limit_data" {
				t.Fatalf("add event toxics = %v", got)
			}
		})
	}
}

func TestToxic_ZeroToxicityPassesTraffic(t *testing.T) {
	t.Parallel()
	p := newProxy(t, echoUpstream(t))
	for _, toxic := range []toxiproxy.Toxic{
		toxiproxy.Timeout(0, toxiproxy.WithToxicity(0)),
		{Type: "timeout", Attributes: map[string]any{"timeout": 0}},
	} {
		fault := addFault(t, p, toxic)
		assertEcho(t, p)
		events := p.History()
		last := events[len(events)-1]
		if applied := last.Toxics[0]; applied.Stream != toxiproxy.Downstream || applied.Toxicity != 0 {
			t.Fatalf("default direction or literal zero probability changed: %s", applied)
		}
		if err := fault.Remove(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestTimeout_ClosesWithoutData(t *testing.T) {
	t.Parallel()
	for _, direction := range []toxiproxy.Direction{toxiproxy.Upstream, toxiproxy.Downstream} {
		t.Run(string(direction), func(t *testing.T) {
			t.Parallel()
			p := newProxy(t, echoUpstream(t))
			assertEcho(t, p)
			fault := addFault(t, p, toxiproxy.Timeout(30*time.Millisecond, toxiproxy.WithDirection(direction)))
			conn := dialProxy(t, p)
			io.WriteString(conn, "must not pass")
			body, err := io.ReadAll(conn)
			// The toxic closes the connection before the read deadline of
			// dialProxy.
			if len(body) != 0 || isTimeout(err) {
				t.Fatalf("read = %q, %v; want no data and a close before the deadline", body, err)
			}
			conn.Close()
			if err = fault.Remove(); err != nil {
				t.Fatal(err)
			}
			assertEcho(t, p)
		})
	}
}

func TestTimeout_ZeroStallsConnection(t *testing.T) {
	t.Parallel()
	p := newProxy(t, echoUpstream(t))
	fault := addFault(t, p, toxiproxy.Timeout(0))
	conn := dialProxy(t, p)
	if _, err := io.WriteString(conn, "blocked response"); err != nil {
		t.Fatal(err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	body := make([]byte, 1)
	if n, err := conn.Read(body); n != 0 || !isTimeout(err) {
		t.Fatalf("zero timeout should stall, not close or forward: n=%d, err=%v", n, err)
	}
	conn.Close()
	if err := fault.Remove(); err != nil {
		t.Fatal(err)
	}
	assertEcho(t, p)
}

func TestLimitData_TruncatesOpenAndNewConnections(t *testing.T) {
	t.Parallel()
	for _, mode := range backendModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			p := newProxy(t, echoUpstream(t), mode.options(t)...)
			conn := readyProxyConnection(t, p)
			fault := addFault(t, p, toxiproxy.LimitData(4))
			assertTruncated(t, conn)
			assertTruncated(t, dialProxy(t, p))
			for range 2 {
				if err := fault.Remove(); err != nil {
					t.Fatal(err)
				}
			}
			assertEcho(t, p)
			if want := []string{"add fault-1", "remove fault-1"}; !slices.Equal(summary(p.History()), want) {
				t.Fatalf("Remove was not idempotent: %v", summary(p.History()))
			}
		})
	}
}

func TestCustom_CopiesAttributes(t *testing.T) {
	t.Parallel()
	p := newProxy(t, echoUpstream(t))
	nested := map[string]any{"labels": []string{"original"}, "integer": int64(9007199254740993)}
	attrs := map[string]any{"bytes": int64(4), "metadata": nested}
	addFault(t, p, toxiproxy.Custom("limit_data", attrs))
	original := p.History()
	before, err := json.Marshal(original[0].Toxics[0])
	if err != nil {
		t.Fatal(err)
	}
	attrs["bytes"] = int64(1000)
	nested["labels"].([]string)[0] = "mutated"
	nested["integer"] = int64(1)
	delete(attrs, "metadata")
	assertTruncated(t, dialProxy(t, p))
	after, err := json.Marshal(p.History()[0].Toxics[0])
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatalf("attribute mutation changed history: %s != %s", before, after)
	}
	var recorded struct {
		Attributes struct {
			Bytes    int64 `json:"bytes"`
			Metadata struct {
				Labels  []string `json:"labels"`
				Integer int64    `json:"integer"`
			} `json:"metadata"`
		} `json:"attributes"`
	}
	if err = json.Unmarshal(after, &recorded); err != nil {
		t.Fatal(err)
	}
	if recorded.Attributes.Bytes != 4 || recorded.Attributes.Metadata.Integer != 9007199254740993 ||
		!slices.Equal(recorded.Attributes.Metadata.Labels, []string{"original"}) {
		t.Fatalf("custom attributes lost ownership or integer precision: %+v", recorded)
	}
	original[0].Fault = "caller-owned history"
	if p.History()[0].Fault == original[0].Fault {
		t.Fatal("History returned its backing slice")
	}
}

func TestBandwidth_RejectsRateAboveLimit(t *testing.T) {
	t.Parallel()
	if strconv.IntSize < 64 {
		t.Skip("a 32-bit int cannot hold the bandwidth limit")
	}
	limit := int64(math.MaxInt64 / 100)
	p := newProxy(t, "127.0.0.1:1")
	// Test only the configuration. Do not send traffic through a Bandwidth
	// toxic with a very high rate.
	for _, tc := range []struct {
		rate    int
		wantErr bool
	}{
		{rate: int(limit - 1)},
		{rate: int(limit)},
		{rate: int(limit + 1), wantErr: true},
		{rate: math.MaxInt, wantErr: true},
	} {
		fault, err := p.Add(toxiproxy.Bandwidth(tc.rate))
		if tc.wantErr {
			if fault != nil || !errors.Is(err, toxiproxy.ErrInvalidToxic) {
				t.Fatalf("Bandwidth(%d) = %v, %v; want ErrInvalidToxic and no fault", tc.rate, fault, err)
			}
			continue
		}
		if err != nil || fault == nil {
			t.Fatalf("Bandwidth(%d) = %v, %v; want an accepted configuration", tc.rate, fault, err)
		}
		if removeErr := fault.Remove(); removeErr != nil {
			t.Fatal(removeErr)
		}
	}
}

func readyProxyConnection(t *testing.T, p *toxiproxy.Control) net.Conn {
	t.Helper()
	conn := dialProxy(t, p)
	// The proxy has 2 connections: 1 from the client and 1 to the upstream.
	// Make sure that both are open before you apply a fault to this connection.
	if _, err := io.WriteString(conn, "ready"); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(conn, make([]byte, len("ready"))); err != nil {
		t.Fatal(err)
	}
	return conn
}

func assertTruncated(t *testing.T, conn net.Conn) {
	t.Helper()
	defer conn.Close()
	if _, err := io.WriteString(conn, "abcdefghijk"); err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(conn)
	if string(body) != "abcd" || isTimeout(err) {
		t.Fatalf("limit_data must truncate to four bytes and close: %q, %v", body, err)
	}
}

package toxiproxy_test

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sollniss/dokime/x/toxiproxy"
)

// recordingBackend implements toxiproxy.Backend without a network, so the
// test can see the exact calls from the control.
type recordingBackend struct {
	mu    sync.Mutex
	calls []string
	fail  string
}

func (b *recordingBackend) Addr() string { return "127.0.0.1:1" }

func (b *recordingBackend) AddToxic(name string, toxic toxiproxy.Toxic) error {
	return b.record("add " + name + " " + toxic.Type)
}

func (b *recordingBackend) RemoveToxic(name string) error { return b.record("remove " + name) }

func (b *recordingBackend) SetEnabled(enabled bool) error {
	if enabled {
		return b.record("enable")
	}
	return b.record("disable")
}

func (b *recordingBackend) Close() error { return b.record("close") }

func (b *recordingBackend) record(call string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls = append(b.calls, call)
	if strings.HasPrefix(call, b.fail) && b.fail != "" {
		return errors.New("injected backend failure")
	}
	return nil
}

func recordingOpener(backend *recordingBackend, opened *[]string, err error) toxiproxy.BackendOpener {
	return func(name, listen, upstream string) (toxiproxy.Backend, error) {
		*opened = append(*opened, name, listen, upstream)
		if err != nil {
			return nil, err
		}
		return backend, nil
	}
}

func TestWithBackend_ReceivesControlCalls(t *testing.T) {
	t.Parallel()
	backend := &recordingBackend{}
	var opened []string
	p := toxiproxy.New(t, "10.0.0.1:5432", toxiproxy.WithBackend(recordingOpener(backend, &opened, nil)),
		toxiproxy.WithNamePrefix("custom"), toxiproxy.WithListen("127.0.0.1:0"))
	if len(opened) != 3 || !strings.HasPrefix(opened[0], "custom-") || opened[1] != "127.0.0.1:0" ||
		opened[2] != "10.0.0.1:5432" {
		t.Fatalf("opener arguments = %q", opened)
	}
	if p.Addr() != backend.Addr() || p.ListenAddr() != backend.Addr() {
		t.Fatalf("addresses = %q %q, want the backend's", p.Addr(), p.ListenAddr())
	}
	fault := p.Add(toxiproxy.Latency(0, 0), toxiproxy.Timeout(0))
	outage := p.Down()
	fault.Remove()
	outage.Restore()
	if err := p.Control().Close(); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"add fault-1.1 latency", "add fault-1.2 timeout", "disable",
		"remove fault-1.1", "remove fault-1.2", "enable", "close",
	}
	if !slices.Equal(backend.calls, want) {
		t.Fatalf("backend calls = %q, want %q", backend.calls, want)
	}
}

func TestWithBackend_OpenErrorFailsNewControl(t *testing.T) {
	t.Parallel()
	var opened []string
	opener := recordingOpener(&recordingBackend{}, &opened, errors.New("injected open failure"))
	p, err := toxiproxy.NewControl(t, "127.0.0.1:1", toxiproxy.WithBackend(opener))
	if p != nil || err == nil || !strings.Contains(err.Error(), "open") ||
		!strings.Contains(err.Error(), "injected open failure") {
		t.Fatalf("failed open = %v, %v", p, err)
	}
}

func TestHistory_RecordsFailedOperation(t *testing.T) {
	t.Parallel()
	backend := &recordingBackend{fail: "remove"}
	var opened []string
	p := newProxy(t, "127.0.0.1:1", toxiproxy.WithBackend(recordingOpener(backend, &opened, nil)))
	fault := addFault(t, p, toxiproxy.Latency(0, 0))
	if err := fault.Remove(); err == nil || !strings.Contains(err.Error(), "injected backend failure") {
		t.Fatalf("failed remove = %v", err)
	}
	backend.fail = ""
	if err := fault.Remove(); err != nil {
		t.Fatal(err)
	}
	want := []string{"add fault-1", "remove fault-1 !", "remove fault-1"}
	if !slices.Equal(summary(p.History()), want) {
		t.Fatalf("history = %v, want %v", summary(p.History()), want)
	}
}

func TestEvent_String(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		event toxiproxy.Event
		want  string
	}{
		{toxiproxy.Event{Kind: toxiproxy.EventAdd, Fault: "fault-1", Toxics: []toxiproxy.Toxic{
			toxiproxy.Latency(100*time.Millisecond, 0),
		}}, `add fault-1 [latency downstream toxicity=1 {"jitter":0,"latency":100}]`},
		{toxiproxy.Event{Kind: toxiproxy.EventRemove, Fault: "fault-1"}, "remove fault-1"},
		{toxiproxy.Event{Kind: toxiproxy.EventDown, Outages: 2}, "down (active outages: 2)"},
		{toxiproxy.Event{Kind: toxiproxy.EventRestore, Outages: 1, Err: errors.New("port taken")},
			"restore (active outages: 1): port taken"},
		{toxiproxy.Event{Kind: toxiproxy.EventClose}, "close"},
	} {
		if got := tc.event.String(); got != tc.want {
			t.Errorf("String() = %q, want %q", got, tc.want)
		}
	}
}

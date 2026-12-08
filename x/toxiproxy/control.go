package toxiproxy

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// The control API wraps these errors. Use [errors.Is] to check for them.
var (
	// ErrClosed is the error for an operation on a closed proxy.
	ErrClosed = errors.New("proxy is closed")
	// ErrInvalidToxic is the error for an invalid toxic. The package returns
	// it before the toxic reaches the backend.
	ErrInvalidToxic = errors.New("invalid toxic")
)

// Control is the handle for 1 proxy. Its methods return errors. Use a Control
// on a goroutine that is not a test goroutine.
type Control struct {
	t     *testing.T
	proxy *sharedProxy
}

// sharedProxy is the state that every handle of a proxy shares. It has 3
// locks. If a request to an external Toxiproxy server does not return, it
// blocks only the operations on the same fault or on the listener.
//
// The sharedProxy.mu lock guards the records. No backend call occurs while a
// goroutine holds this lock. The outageMu lock guards the listener state and
// the outage count. Each FaultControl has its own lock for its toxics.
type sharedProxy struct {
	backend  Backend
	name     string
	upstream string
	listen   string
	address  string

	mu      sync.Mutex
	closed  bool
	nextID  uint64
	history []Event

	outageMu sync.Mutex
	outages  int
}

// NewControl is the same as [New], but it returns a [Control] and an error.
// The proxy still belongs to t, so it closes when t ends. If that Close call
// fails, the cleanup fails t.
func NewControl(t *testing.T, upstream string, opts ...Option) (*Control, error) {
	t.Helper()
	cfg, err := configure(opts)
	if err != nil {
		return nil, err
	}
	return openProxy(t, upstream, cfg)
}

func openProxy(t *testing.T, upstream string, cfg config) (*Control, error) {
	t.Helper()
	// A zero testing.T accepts Cleanup functions but never runs them, so the
	// proxy never closes.
	if t.Context() == nil { //nolint:forbidigo // Only checks that the test runner created t.
		panic("toxiproxy: use a real testing.T")
	}
	if err := validateDialAddress(upstream); err != nil {
		return nil, fmt.Errorf("toxiproxy: upstream address: %w", err)
	}
	// The name contains the clock time, because
	// [dokime.WithDeterministicCrypto] can seed crypto/rand to return the same
	// values on each run. Proxies on a shared Toxiproxy server
	// must have different names.
	name := cfg.namePrefix + "-" + strconv.FormatInt(time.Now().UnixNano(), 36) + "-" + rand.Text()
	b, err := cfg.open(name, cfg.listen, upstream)
	if err != nil {
		return nil, fmt.Errorf("toxiproxy: open %q: %w", name, err)
	}
	sp := &sharedProxy{backend: b, name: name, upstream: upstream, listen: b.Addr(), address: b.Addr()}
	p := &Control{t: t, proxy: sp}
	// Register the cleanup before the address function of the caller runs. If
	// that function panics, the cleanup still closes the listener.
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("toxiproxy: %s (%s -> %s) history:\n%s", name, p.Addr(), upstream, formatHistory(p.History()))
		}
		if closeErr := p.Close(); closeErr != nil {
			t.Errorf("toxiproxy: cleanup: %v", closeErr)
		}
	})
	if cfg.address != nil {
		sp.address = cfg.address(sp.listen)
	}
	if err = validateDialAddress(sp.address); err != nil {
		return nil, errors.Join(fmt.Errorf("toxiproxy: application address: %w", err), p.Close())
	}
	return p, nil
}

// Name returns the unique name of the proxy on the Toxiproxy server, not the
// registry name.
func (p *Control) Name() string { return p.proxy.name }

// Addr returns the address that the application dials. [WithAddress] can
// change this address.
func (p *Control) Addr() string { return p.proxy.address }

// ListenAddr returns the listen address on the network of the Toxiproxy
// server.
func (p *Control) ListenAddr() string { return p.proxy.listen }

// Upstream returns the upstream address on the network of the Toxiproxy
// server.
func (p *Control) Upstream() string { return p.proxy.upstream }

// ForTest returns a handle that uses t for the cleanup of its new faults. The
// proxy still closes when the test that opened it ends.
func (p *Control) ForTest(t *testing.T) *Control {
	return &Control{t: t, proxy: p.proxy}
}

// DialContext ignores the address and always dials the proxy, so use it only
// in a transport for the upstream of the proxy. The request keeps its URL, its
// Host, and its TLS server name. DialContext returns errors and does not
// report them to the test, because a failed dial can be the result that the
// test expects. To route each dial by its address, use a [Dialer].
func (p *Control) DialContext(ctx context.Context, network, _ string) (net.Conn, error) {
	if err := checkNetwork(network); err != nil {
		return nil, err
	}
	if p.proxy.isClosed() {
		return nil, fmt.Errorf("toxiproxy: %w", ErrClosed)
	}
	var dialer net.Dialer
	return dialer.DialContext(ctx, network, p.Addr())
}

// Dial calls DialContext for TCP. Use it with grpc.WithContextDialer.
func (p *Control) Dial(ctx context.Context, address string) (net.Conn, error) {
	return p.DialContext(ctx, "tcp", address)
}

// History returns every control change that the package tried until now, with
// the oldest change first. When the test that opened the proxy fails, the
// package logs the history.
func (p *Control) History() []Event {
	p.proxy.mu.Lock()
	defer p.proxy.mu.Unlock()
	return slices.Clone(p.proxy.history)
}

// Close stops the proxy, or deletes it from an external Toxiproxy server.
// After Close returns nil, later calls to Close do nothing. If Close fails, the
// cleanup calls it again. For the in-process server, Close blocks until the
// server stops. The server can wait for an incomplete dial to the upstream.
func (p *Control) Close() error {
	sp := p.proxy
	sp.outageMu.Lock()
	defer sp.outageMu.Unlock()
	if sp.isClosed() {
		return nil
	}
	err := sp.backend.Close()
	sp.record(Event{Kind: EventClose, Err: err})
	if err != nil {
		return sp.wrap("close", err)
	}
	sp.mu.Lock()
	sp.closed = true
	sp.mu.Unlock()
	return nil
}

func (sp *sharedProxy) isClosed() bool {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.closed
}

func (sp *sharedProxy) record(e Event) {
	e.Time = time.Now()
	sp.mu.Lock()
	sp.history = append(sp.history, e)
	sp.mu.Unlock()
}

func (sp *sharedProxy) wrap(operation string, err error) error {
	return fmt.Errorf("toxiproxy: %s %q (%s -> %s): %w", operation, sp.name, sp.address, sp.upstream, err)
}

func checkNetwork(network string) error {
	if network != "tcp" && network != "tcp4" && network != "tcp6" {
		return fmt.Errorf("toxiproxy: unsupported network %q; only TCP is supported", network)
	}
	return nil
}

func formatHistory(events []Event) string {
	if len(events) == 0 {
		return "  (no changes)"
	}
	lines := make([]string, len(events))
	for i, e := range events {
		lines[i] = "  " + e.Time.Format(time.StampMilli) + " " + e.String()
	}
	return strings.Join(lines, "\n")
}

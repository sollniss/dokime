package memnet

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"sync"
	"sync/atomic"
)

// Listener accepts the connections that its [Listener.Dial] opens.
type Listener struct {
	addr net.Addr
	hook atomic.Pointer[DialHook]

	mu sync.Mutex
	// backlog[head:] holds the connections that Accept did not take yet. It
	// grows only as far as the dials need.
	backlog []pending
	head    int
	closed  bool
	// changed closes when the backlog or closed changes. An Accept or dial
	// that waits then checks the state again. changed is nil while nothing waits.
	changed chan struct{}
}

// pending is a connection in the backlog. raw is the server end below a TLS
// server, so Close can reset it.
type pending struct {
	conn net.Conn
	raw  *Conn
}

// Backlog is the number of connections that a listener holds before Accept
// takes them. A dial completes without Accept as long as the backlog has
// room, as with TCP. Linux uses 4096 since version 5.4.
const Backlog = 4096

// NewListener returns a listener with the given address. The address is the
// address of the server end of each connection.
func NewListener(addr net.Addr) *Listener {
	return &Listener{addr: addr}
}

// DialHook runs for each new connection of a listener, before the listener
// accepts the connection. It can set shapers on the 2 ends. If it returns
// [ErrRefused], the dial fails with ECONNREFUSED. Another error is the error
// of the dial.
type DialHook func(client, server *Conn) error

// SetDialHook sets the dial hook of the listener. A nil hook removes it.
func (l *Listener) SetDialHook(h DialHook) {
	if h == nil {
		l.hook.Store(nil)
		return
	}
	l.hook.Store(&h)
}

// Accept returns the server end of the next connection. After Close, Accept
// fails with [net.ErrClosed].
func (l *Listener) Accept() (net.Conn, error) {
	l.mu.Lock()
	for {
		if l.closed {
			l.mu.Unlock()
			return nil, l.closedError()
		}
		if l.head < len(l.backlog) {
			p := l.backlog[l.head]
			l.backlog[l.head] = pending{}
			l.head++
			if l.head == len(l.backlog) {
				l.backlog, l.head = l.backlog[:0], 0
			}
			// A dial that waits for room can go on.
			l.notifyLocked()
			l.mu.Unlock()
			return p.conn, nil
		}
		changed := l.waitChanLocked()
		l.mu.Unlock()
		<-changed
		l.mu.Lock()
	}
}

// Close stops the listener. After Close, Accept fails with [net.ErrClosed]
// and Dial with ECONNREFUSED, as with TCP. The connections that the backlog
// holds get a reset, as on Linux. A second Close fails with [net.ErrClosed].
func (l *Listener) Close() error {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return &net.OpError{Op: "close", Net: tcpNetwork, Addr: l.addr, Err: net.ErrClosed}
	}
	l.closed = true
	backlog := l.backlog[l.head:]
	l.backlog, l.head = nil, 0
	l.notifyLocked()
	l.mu.Unlock()
	for _, p := range backlog {
		p.raw.Reset()
		_ = p.raw.Close()
	}
	return nil
}

func (l *Listener) Addr() net.Addr { return l.addr }

// Dial opens a connection to the listener and returns the client end. The
// network and the address have no effect, so a client that dials each host
// reaches the listener. Each client end gets a new address from
// [NextClientAddr].
func (l *Listener) Dial(ctx context.Context, network, address string) (net.Conn, error) {
	return l.dial(ctx, network, address, nil)
}

// DialTLS opens a connection as [Listener.Dial] does, but [Listener.Accept]
// returns the server end as a TLS server with the given config. The client
// end has no TLS. The caller starts TLS on it, for example with [tls.Client].
func (l *Listener) DialTLS(ctx context.Context, network, address string, config *tls.Config) (net.Conn, error) {
	return l.dial(ctx, network, address, config)
}

// dial opens a connection. If config is not nil, the server end is a TLS
// server with that config. The network and the address appear only in the
// error of a refused dial.
func (l *Listener) dial(ctx context.Context, network, address string, config *tls.Config) (net.Conn, error) {
	// A dial with a context that already ended fails, as with net.Dialer. The
	// check comes before the hook, so the dial does not count for the faults
	// of netfault and does not use a client address.
	if err := ctx.Err(); err != nil {
		return nil, dialError(network, address, err)
	}
	l.mu.Lock()
	closed := l.closed
	l.mu.Unlock()
	if closed {
		return nil, refusedError(network, address)
	}
	client, server := NewConnPair(NextClientAddr(), l.addr)
	if h := l.hook.Load(); h != nil {
		if err := (*h)(client, server); err != nil {
			if errors.Is(err, ErrRefused) {
				err = refusedError(network, address)
			}
			return nil, err
		}
	}
	var accepted net.Conn = server
	if config != nil {
		accepted = tls.Server(server, config)
	}
	l.mu.Lock()
	for {
		// Check under the backlog lock, both after the hook and after each
		// wakeup. Once we commit to enqueueing, the connection is dialed.
		if err := ctx.Err(); err != nil {
			l.mu.Unlock()
			_, _ = client.Close(), server.Close()
			return nil, dialError(network, address, err)
		}
		if l.closed {
			l.mu.Unlock()
			_, _ = client.Close(), server.Close()
			return nil, refusedError(network, address)
		}
		if len(l.backlog)-l.head < Backlog {
			l.enqueueLocked(pending{conn: accepted, raw: server})
			l.mu.Unlock()
			return client, nil
		}
		// The backlog is full. Wait for room or cancellation.
		changed := l.waitChanLocked()
		l.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
		}
		l.mu.Lock()
	}
}

func (l *Listener) enqueueLocked(p pending) {
	if l.head > 0 && len(l.backlog) == cap(l.backlog) {
		// Reuse the slots that Accept cleared before growing the backlog.
		n := copy(l.backlog, l.backlog[l.head:])
		clear(l.backlog[n:])
		l.backlog, l.head = l.backlog[:n], 0
	}
	l.backlog = append(l.backlog, p)
	l.notifyLocked()
}

// closedError returns the error of Accept after Close.
func (l *Listener) closedError() error {
	return &net.OpError{Op: "accept", Net: tcpNetwork, Addr: l.addr, Err: net.ErrClosed}
}

func (l *Listener) waitChanLocked() chan struct{} {
	if l.changed == nil {
		l.changed = make(chan struct{})
	}
	return l.changed
}

func (l *Listener) notifyLocked() {
	if l.changed != nil {
		close(l.changed)
		l.changed = nil
	}
}

// dialError returns the error of a dial whose context ended, as
// [net.Dialer] returns it. The error wraps the error of the context.
func dialError(network, address string, err error) error {
	if network == "" {
		network = tcpNetwork
	}
	return &net.OpError{Op: "dial", Net: network, Addr: Addr(address), Err: err}
}

// tcpNetwork is the network name of each [Addr].
const tcpNetwork = "tcp"

// Addr is an address of the in-process network.
type Addr string

func (a Addr) Network() string { return tcpNetwork }
func (a Addr) String() string  { return string(a) }

// clientSeq numbers the client ends of all connections of the process.
var clientSeq atomic.Uint64 //nolint:gochecknoglobals // One counter per process, so each client address is unique.

// NextClientAddr returns a new client address. An address repeats only after
// about 16,000,000 connections of the process, so r.RemoteAddr identifies 1
// connection, also across servers. The addresses come from the documentation
// range 192.0.2.0/24, as the addresses of [net/http/httptest] do.
func NextClientAddr() net.Addr {
	n := clientSeq.Add(1)
	const ports = 64512 // the ports 1024 to 65535
	host := 1 + (n/ports)%254
	port := 1024 + n%ports
	return &net.TCPAddr{IP: net.IPv4(192, 0, 2, byte(host)), Port: int(port)}
}

// The types of this package implement these interfaces. The compiler checks
// this list.
var (
	_ net.Listener = (*Listener)(nil)
	_ net.Conn     = (*Conn)(nil)
	_ net.Addr     = Addr("")
)

// This file contains the teardown of the connections that a test dials. These
// connections are the connections of the test client to the app and of the
// egress to the fake upstreams. A connection that stays open after the test is a leak, most often
// a response body that the test did not close.
//
// The teardown also makes dokime.WithDeterministicCrypto safe. A TLS connection
// reads crypto/rand.Reader also for the close_notify alert. An HTTP/2 client
// connection closes on its own goroutine, so without the teardown it can race
// with the cleanup of [testing/cryptotest.SetGlobalRandom].

package engine

import (
	"context"
	"net"
	"sync"
	"testing"
	"time"
)

// teardownWait is a variable, so tests can set a short wait with
// [SetTeardownWait].
//
//nolint:gochecknoglobals // A test hook.
var teardownWait = 5 * time.Second

// ConnTracker tracks the client connections of the fake upstreams and of the
// app for 1 top-level test.
type ConnTracker struct {
	mu         sync.Mutex
	open       map[*trackedConn]struct{}
	transports []interface{ CloseIdleConnections() }
	// changed is the channel that a connection closes when the connection
	// closes. It is nil while no goroutine waits.
	changed chan struct{}
}

// StartConnTracker creates the tracker of a top-level test. It must run before
// the servers and the stores start, so the teardown runs after the cleanups of
// the servers and the stores. In a bubble, t is the T of the bubble, so the cleanup runs on the fake clock.
func StartConnTracker(t testing.TB) *ConnTracker {
	ct := &ConnTracker{open: map[*trackedConn]struct{}{}}
	t.Cleanup(func() { ct.closeAndWait(t) })
	return ct
}

// WrapDial returns a dial function that tracks the connections of dial.
func (ct *ConnTracker) WrapDial(
	dial func(ctx context.Context, network, address string) (net.Conn, error),
) func(ctx context.Context, network, address string) (net.Conn, error) {
	if ct == nil {
		return dial
	}
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		c, err := dial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return ct.Track(c, address), nil
	}
}

// Track counts the connection as open until it closes. The address appears in
// the failure message of a connection that stays open. A nil tracker returns
// c.
func (ct *ConnTracker) Track(c net.Conn, address string) net.Conn {
	if ct == nil {
		return c
	}
	tc := &trackedConn{Conn: c, tracker: ct, address: address}
	ct.mu.Lock()
	ct.open[tc] = struct{}{}
	ct.mu.Unlock()
	if cw, ok := c.(closeWriter); ok {
		// A TCP connection can close its writing side. The wrapper keeps
		// that method for code on top that half-closes the connection. An
		// example is a reverse proxy that copies an upgraded connection.
		return &trackedHalfCloser{trackedConn: tc, cw: cw}
	}
	return tc
}

// closeWriter is a connection that can close its writing side, as
// [net.TCPConn] can.
type closeWriter interface{ CloseWrite() error }

// AddTransport registers a transport whose idle connections the teardown
// closes.
func (ct *ConnTracker) AddTransport(t interface{ CloseIdleConnections() }) {
	if ct == nil {
		return
	}
	ct.mu.Lock()
	ct.transports = append(ct.transports, t)
	ct.mu.Unlock()
}

// closeAndWait closes the idle connections of the transports and waits until
// all tracked connections close. A connection that is still open after
// teardownWait fails the test.
func (ct *ConnTracker) closeAndWait(t testing.TB) {
	deadline := time.Now().Add(teardownWait)
	for {
		ct.mu.Lock()
		transports := ct.transports
		n := len(ct.open)
		var changed chan struct{}
		if n > 0 {
			if ct.changed == nil {
				ct.changed = make(chan struct{})
			}
			changed = ct.changed
		}
		ct.mu.Unlock()
		// A connection can become idle while the teardown waits, so close the
		// idle connections again on each round.
		for _, tr := range transports {
			tr.CloseIdleConnections()
		}
		if n == 0 {
			return
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			t.Errorf("dokime: %d connection(s) are still open %v after the test: %v\n\t"+
				"Something keeps the connection open after the test, most often a response body, a stream, "+
				"or a WebSocket connection that the test did not close. Close it before the test ends.",
				n, teardownWait, ct.openAddresses())
			return
		}
		timer := time.NewTimer(remaining)
		select {
		case <-changed:
		case <-timer.C:
		}
		timer.Stop()
	}
}

func (ct *ConnTracker) openAddresses() []string {
	ct.mu.Lock()
	defer ct.mu.Unlock()
	addrs := make([]string, 0, len(ct.open))
	for c := range ct.open {
		addrs = append(addrs, c.address)
	}
	return addrs
}

func (ct *ConnTracker) closed(c *trackedConn) {
	ct.mu.Lock()
	defer ct.mu.Unlock()
	delete(ct.open, c)
	if ct.changed != nil {
		close(ct.changed)
		ct.changed = nil
	}
}

// trackedConn is a connection that a [ConnTracker] counts as open until its
// Close method returns. A TLS connection on top of it writes its close_notify
// alert before it closes the connection below.
type trackedConn struct {
	net.Conn

	tracker *ConnTracker
	address string
	once    sync.Once
}

func (c *trackedConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(func() { c.tracker.closed(c) })
	return err
}

// trackedHalfCloser is a [trackedConn] of a connection with CloseWrite.
type trackedHalfCloser struct {
	*trackedConn

	cw closeWriter
}

func (c *trackedHalfCloser) CloseWrite() error { return c.cw.CloseWrite() }

// SetTeardownWait sets the longest wait of the teardown and returns a
// function that restores the old value. Only tests call it.
func SetTeardownWait(d time.Duration) (restore func()) {
	old := teardownWait
	teardownWait = d
	return func() { teardownWait = old }
}

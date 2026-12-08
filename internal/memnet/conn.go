package memnet

import (
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// BufferSize is the most bytes that 1 direction of an in-process
// connection holds before a write waits. The buffer grows only as far as the
// unread data needs.
const BufferSize = 256 << 10

// Conn is 1 end of an in-process connection.
type Conn struct {
	pair          *pipePair
	in, out       *pipeBuffer
	local, remote net.Addr

	readDeadline, writeDeadline *pipeDeadline
	// closed is true after Close. Then each method fails as on a closed
	// [net.TCPConn].
	closed atomic.Bool
	// resetSeen is true after a read or a write reported a reset. Linux
	// reports a reset once. After that, a read returns [io.EOF] and a write
	// fails with EPIPE.
	resetSeen atomic.Bool
}

// NewConnPair returns the 2 ends of a new in-process connection.
func NewConnPair(clientAddr, serverAddr net.Addr) (client, server *Conn) {
	p := new(pipePair)
	client = &Conn{pair: p, in: &p.toClient, out: &p.toServer, local: clientAddr, remote: serverAddr}
	server = &Conn{pair: p, in: &p.toServer, out: &p.toClient, local: serverAddr, remote: clientAddr}
	client.readDeadline, client.writeDeadline = newPipeDeadline(), newPipeDeadline()
	server.readDeadline, server.writeDeadline = newPipeDeadline(), newPipeDeadline()
	return client, server
}

// Read reads the bytes that the other end wrote. If no bytes wait, Read waits
// until the other end writes, closes its end, or the read deadline passes.
// After the other end closed, Read returns the unread bytes and then [io.EOF].
// After a reset, Read returns the bytes that arrived, then ECONNRESET once
// (unless a write reported it or the stream had ended), then [io.EOF]. A read
// of 0 bytes returns at once without an error, as on a [net.TCPConn].
func (c *Conn) Read(p []byte) (int, error) {
	b := c.in
	for {
		if c.closed.Load() {
			return 0, c.opError("read", net.ErrClosed)
		}
		if len(p) == 0 {
			return 0, nil
		}
		if isClosedChan(c.readDeadline.wait()) {
			return 0, c.opError("read", os.ErrDeadlineExceeded)
		}
		b.mu.Lock()
		avail, next := b.available()
		switch {
		case avail > 0:
			n := b.read(p[:min(len(p), avail)])
			b.mu.Unlock()
			return n, nil
		case b.reset:
			eof := b.resetAfterFIN || c.resetSeen.Swap(true)
			b.mu.Unlock()
			if eof {
				return 0, io.EOF
			}
			return 0, c.resetError("read")
		case b.readerClosed:
			b.mu.Unlock()
			return 0, c.opError("read", net.ErrClosed)
		case b.ended():
			b.mu.Unlock()
			return 0, io.EOF
		}
		changed := b.waitChan()
		b.mu.Unlock()
		if next.IsZero() {
			select {
			case <-changed:
			case <-c.readDeadline.wait():
			}
			continue
		}
		// The next bytes arrive at a known time.
		timer := time.NewTimer(time.Until(next))
		select {
		case <-changed:
		case <-timer.C:
		case <-c.readDeadline.wait():
		}
		timer.Stop()
	}
}

// Write writes p for the other end. If the buffer is full, Write waits until
// the other end reads, closes its end, or the write deadline passes.
//
// After the other end closed, the first write succeeds, as on TCP: the bytes
// go out, and the other end answers with a reset. Later writes fail with
// EPIPE. A write of 0 bytes sends nothing, so the other end does not answer
// it.
func (c *Conn) Write(p []byte) (int, error) {
	b := c.out
	total := 0
	for {
		if c.closed.Load() {
			return total, c.opError("write", net.ErrClosed)
		}
		if isClosedChan(c.writeDeadline.wait()) {
			return total, c.opError("write", os.ErrDeadlineExceeded)
		}
		b.mu.Lock()
		// A reset after the end of the stream of the other end gives EPIPE,
		// as on Linux.
		if b.reset && !b.writerHadFIN && !c.resetSeen.Swap(true) {
			b.mu.Unlock()
			return total, c.resetError("write")
		}
		if b.reset || b.writerClosed || b.peerReset {
			b.mu.Unlock()
			return total, c.opError("write", os.NewSyscallError("write", syscall.EPIPE))
		}
		if len(p) == 0 {
			b.mu.Unlock()
			return total, nil
		}
		if b.readerClosed {
			// The other end closed. Its reset arrives after this write.
			b.peerReset = true
			b.mu.Unlock()
			return total + len(p), nil
		}
		if n := b.write(p); n > 0 {
			b.mu.Unlock()
			p = p[n:]
			total += n
			continue
		}
		changed := b.waitChan()
		b.mu.Unlock()
		select {
		case <-changed:
		case <-c.writeDeadline.wait():
		}
	}
}

// Close closes this end. The other end reads the bytes that this end wrote,
// and then [io.EOF]. If unread bytes of the other end arrived, Close resets
// the connection instead, as TCP does: the other end reads the bytes that
// arrived, and then gets ECONNRESET unless its incoming stream had already
// ended or a write reported the reset. A second Close fails as on a closed
// [net.TCPConn].
func (c *Conn) Close() error {
	c.pair.lock()
	defer c.pair.unlock()
	if c.closed.Swap(true) {
		return c.opError("close", net.ErrClosed)
	}
	inFIN, outFIN := c.in.finArrived(), c.out.finArrived()
	if c.in.closeReader(outFIN) {
		c.out.setReset(outFIN, inFIN)
		return nil
	}
	c.out.closeWriter()
	return nil
}

// CloseWrite shuts down the writing side of the connection, as
// [net.TCPConn.CloseWrite] does. The other end reads the bytes that this end
// wrote, and then [io.EOF]. This end can still read.
func (c *Conn) CloseWrite() error {
	c.out.mu.Lock()
	defer c.out.mu.Unlock()
	if c.closed.Load() {
		return c.opError("close", net.ErrClosed)
	}
	c.out.closeWriter()
	return nil
}

func (c *Conn) LocalAddr() net.Addr  { return c.local }
func (c *Conn) RemoteAddr() net.Addr { return c.remote }

func (c *Conn) SetDeadline(t time.Time) error {
	if c.closed.Load() {
		return c.setError()
	}
	c.readDeadline.set(t)
	c.writeDeadline.set(t)
	return nil
}

func (c *Conn) SetReadDeadline(t time.Time) error {
	if c.closed.Load() {
		return c.setError()
	}
	c.readDeadline.set(t)
	return nil
}

func (c *Conn) SetWriteDeadline(t time.Time) error {
	if c.closed.Load() {
		return c.setError()
	}
	c.writeDeadline.set(t)
	return nil
}

// setError returns the error of a deadline method after Close, as [net]
// returns it for a TCP connection.
func (c *Conn) setError() error {
	return &net.OpError{Op: "set", Net: tcpNetwork, Addr: c.local, Err: net.ErrClosed}
}

// opError returns err as [net] returns it for an operation on a TCP
// connection.
func (c *Conn) opError(op string, err error) error {
	return &net.OpError{Op: op, Net: tcpNetwork, Source: c.local, Addr: c.remote, Err: err}
}

// Close and Reset lock both directions in the same order on either end.
// This keeps the FIN checks and the changes they govern in one transition.
// Ordinary reads, writes and half-closes lock only their own direction.
type pipePair struct {
	toClient, toServer pipeBuffer
}

func (p *pipePair) lock() {
	p.toClient.mu.Lock()
	p.toServer.mu.Lock()
}

func (p *pipePair) unlock() {
	p.toServer.mu.Unlock()
	p.toClient.mu.Unlock()
}

// pipeBuffer holds the unread bytes buf[off:] of 1 direction of a connection.
// The caller of each method holds its mutex.
type pipeBuffer struct {
	mu  sync.Mutex
	buf []byte
	off int
	// changed closes when the state changes: a read, a write, or a close. An
	// end that waits then checks the state again. changed is nil while no end
	// waits, so a read or a write without a wait creates no channel.
	changed      chan struct{}
	readerClosed bool
	writerClosed bool
	// reset is true after [Conn.Reset]. The reader still reads the bytes that
	// arrived before.
	reset bool
	// resetAfterFIN is true if the end of the stream of this direction
	// arrived before the reset. The reader then gets io.EOF, not
	// ECONNRESET. writerHadFIN is true if the end of the stream of the other
	// direction arrived at the writer before the reset. The writer then gets
	// EPIPE, not ECONNRESET. Linux behaves so for a reset in the state
	// CLOSE_WAIT.
	resetAfterFIN, writerHadFIN bool
	// peerReset is true after bytes reached the reader after its close: a
	// write after the close, or bytes on the way at the close. The reset
	// that answers them fails the next write with EPIPE.
	peerReset bool

	// shaped holds the state of a [Shaper]. It is nil for a direction without
	// a shaper, which delivers each byte at once.
	shaped *shapedState
}

func (b *pipeBuffer) len() int { return len(b.buf) - b.off }

func (b *pipeBuffer) read(p []byte) int {
	n := copy(p, b.buf[b.off:])
	b.off += n
	if b.shaped != nil {
		b.shaped.rpos += int64(n)
	}
	if b.off == len(b.buf) {
		b.buf, b.off = b.buf[:0], 0
	}
	b.notify()
	return n
}

// write appends as many bytes of p as the buffer has room for and returns
// their number. A byte that the shaper discards counts as written.
func (b *pipeBuffer) write(p []byte) int {
	n := min(len(p), BufferSize-b.len())
	if n == 0 {
		return 0
	}
	if b.shaped != nil {
		keep := b.shaped.shape(time.Now(), p[:n])
		b.store(p[:keep])
		b.notify()
		return n
	}
	b.store(p[:n])
	b.notify()
	return n
}

func (b *pipeBuffer) store(p []byte) {
	n := len(p)
	if n == 0 {
		return
	}
	if b.off > 0 && len(b.buf)+n > cap(b.buf) {
		// Move the unread bytes to the start before the buffer grows.
		b.buf = b.buf[:copy(b.buf, b.buf[b.off:])]
		b.off = 0
	}
	b.buf = append(b.buf, p...)
}

// available returns the number of unread bytes that a read can take
// now. With a shaper, only the bytes that arrived count, and next is the
// arrival time of the next bytes, or the zero time.
func (b *pipeBuffer) available() (n int, next time.Time) {
	if b.shaped == nil {
		return b.len(), time.Time{}
	}
	return b.shaped.arrived(time.Now(), b.len())
}

// ended reports whether the direction has no more bytes for the reader. If
// no unread bytes wait, the direction ended when the writer closed its end
// or when the shaper ended the direction.
func (b *pipeBuffer) ended() bool {
	if b.len() > 0 {
		return false
	}
	if b.shaped != nil {
		return b.shaped.ended(b.writerClosed)
	}
	return b.writerClosed
}

// finArrived reports whether the end of the stream arrived at the reader,
// also if unread bytes wait before it.
func (b *pipeBuffer) finArrived() bool {
	if b.shaped == nil {
		return b.writerClosed
	}
	b.shaped.arrived(time.Now(), b.len())
	return b.shaped.ended(b.writerClosed)
}

// closeReader closes the reading side and discards the unread bytes. If
// unread bytes arrived, the reader resets the connection. closeReader then
// resets this direction in the same step. So a write that waits never sees
// the closed reader without the reset. writerHadFIN is as in setReset.
// closeReader reports whether it reset the direction.
//
// Bytes on the way reach the closed reader after the close. The answer to
// them is a reset, so the next write fails with EPIPE.
func (b *pipeBuffer) closeReader(writerHadFIN bool) (reset bool) {
	b.readerClosed = true
	arrived, _ := b.available()
	if b.len() > arrived {
		b.peerReset = true
	}
	b.buf, b.off = nil, 0
	if b.shaped != nil {
		b.shaped.discard()
	}
	if arrived > 0 && !b.reset {
		b.reset = true
		b.writerHadFIN = writerHadFIN
	}
	b.notify()
	return arrived > 0
}

// setReset resets the direction. The bytes that arrived stay for the reader.
// The bytes on the way are lost. fin reports whether the end of the stream
// of this direction arrived before the reset. writerHadFIN reports whether
// the end of the stream of the other direction arrived before the reset. A
// second reset changes nothing.
func (b *pipeBuffer) setReset(fin, writerHadFIN bool) {
	if b.reset {
		return
	}
	b.reset = true
	b.resetAfterFIN, b.writerHadFIN = fin, writerHadFIN
	if b.shaped != nil {
		n, _ := b.shaped.arrived(time.Now(), b.len())
		b.buf = b.buf[:b.off+n]
		b.shaped.keepArrived()
	}
	b.notify()
}

func (b *pipeBuffer) closeWriter() {
	b.writerClosed = true
	b.notify()
}

func (b *pipeBuffer) waitChan() chan struct{} {
	if b.changed == nil {
		b.changed = make(chan struct{})
	}
	return b.changed
}

func (b *pipeBuffer) notify() {
	if b.changed != nil {
		close(b.changed)
		b.changed = nil
	}
}

// pipeDeadline is a deadline of 1 end. The timer closes cancel when the
// deadline passes.
type pipeDeadline struct {
	mu     sync.Mutex
	timer  *time.Timer
	cancel chan struct{}
}

func newPipeDeadline() *pipeDeadline { return &pipeDeadline{cancel: make(chan struct{})} }

// set sets the deadline. The zero time removes the deadline. A past time
// closes the channel at once.
func (d *pipeDeadline) set(t time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.timer != nil && !d.timer.Stop() {
		// The timer already ran or runs now. Wait for its close.
		<-d.cancel
	}
	d.timer = nil
	closed := isClosedChan(d.cancel)
	if t.IsZero() {
		if closed {
			d.cancel = make(chan struct{})
		}
		return
	}
	if dur := time.Until(t); dur > 0 {
		if closed {
			d.cancel = make(chan struct{})
		}
		cancel := d.cancel
		d.timer = time.AfterFunc(dur, func() { close(cancel) })
		return
	}
	if !closed {
		close(d.cancel)
	}
}

func (d *pipeDeadline) wait() chan struct{} {
	d.mu.Lock()
	cancel := d.cancel
	d.mu.Unlock()
	return cancel
}

func isClosedChan(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

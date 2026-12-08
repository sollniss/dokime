package memnet

import (
	"errors"
	"net"
	"os"
	"syscall"
	"time"
)

// Arrival says that the bytes of a direction up to the offset End arrive at
// the reader at the time At. The zero At means that the bytes never arrive.
type Arrival struct {
	End int64
	At  time.Time
}

// Cut says what the reader of a direction gets after the bytes that a shaper
// keeps.
type Cut uint8

const (
	// NoCut means that later bytes can follow.
	NoCut Cut = iota
	// CutEOF means that the reader gets [io.EOF] after the kept bytes.
	CutEOF
	// CutHold means that the reader gets nothing after the kept bytes, not
	// even [io.EOF] when the writer closes its end. The shaper resets the
	// connection later, as a TCP reset that is still on the way.
	CutHold
)

// Shaper decides when the bytes of 1 direction of a connection arrive at the
// reader. A shaper can also discard bytes. memnet calls Shape for each write,
// with the lock of the direction held, so Shape must not call a method of the
// connection.
type Shaper interface {
	// Shape gets the bytes p of a write at the offset off and the time now.
	// Shape must not change or keep p. Shape appends the arrivals of the kept
	// bytes to the arrival slice and returns the slice, the number of kept
	// bytes, and the cut.
	//
	// If Shape discards a byte or returns a cut other than NoCut, the network
	// loses the rest of p and all later writes. The End values must grow and
	// end at off plus the number of kept bytes. The At values must not
	// decrease.
	Shape(now time.Time, off int64, p []byte, arr []Arrival) (_ []Arrival, keep int, cut Cut)
}

// ErrRefused is the error of a dial hook that refuses a connection. The dial
// then returns an error with ECONNREFUSED, as a dial to a closed port does.
var ErrRefused = errors.New("memnet: connection refused")

// SetShaper sets the shaper of the direction that this end writes. Bytes that
// this end wrote before keep their arrival.
func (c *Conn) SetShaper(s Shaper) {
	b := c.out
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.shaped == nil {
		// The bytes in the buffer arrived already.
		b.shaped = &shapedState{rpos: 0, wpos: int64(b.len()), arrivedEnd: int64(b.len())}
	}
	b.shaped.shaper = s
}

// Reset resets the connection, as a TCP reset does. Each end still reads the
// bytes that arrived before the reset, as on Linux. The bytes on the way are
// lost. Each end reports ECONNRESET once, on a read or a write. If the end
// of its incoming stream arrived first, it does not report a reset: after
// the arrived bytes, reads still return [io.EOF], and writes fail with EPIPE.
func (c *Conn) Reset() {
	c.pair.lock()
	defer c.pair.unlock()
	inFIN, outFIN := c.in.finArrived(), c.out.finArrived()
	c.in.setReset(inFIN, outFIN)
	c.out.setReset(outFIN, inFIN)
}

// resetError returns the error after [Conn.Reset], as [net] returns it for a
// TCP connection.
func (c *Conn) resetError(op string) error {
	return &net.OpError{
		Op:     op,
		Net:    tcpNetwork,
		Source: c.local,
		Addr:   c.remote,
		Err:    os.NewSyscallError(op, syscall.ECONNRESET),
	}
}

func refusedError(network, address string) error {
	if network == "" {
		network = tcpNetwork
	}
	return &net.OpError{
		Op:   "dial",
		Net:  network,
		Addr: Addr(address),
		Err:  os.NewSyscallError("connect", syscall.ECONNREFUSED),
	}
}

// shapedState holds the state of a direction with a shaper. The lock of the
// direction guards it.
type shapedState struct {
	shaper Shaper
	// rpos is the offset of the first unread byte. wpos is the offset of
	// the next byte that a write gives, also if the network loses it.
	rpos, wpos int64
	// arrivedEnd is the end of the bytes that arrived. pending holds the
	// arrivals that did not happen yet, from pending[first] on.
	arrivedEnd int64
	pending    []Arrival
	first      int
	// dropping is true after the shaper discarded a byte. The network then
	// loses all later bytes.
	dropping bool
	cut      Cut
}

func (s *shapedState) shape(now time.Time, p []byte) int {
	n := len(p)
	off := s.wpos
	s.wpos += int64(n)
	if s.dropping || s.shaper == nil {
		if s.dropping {
			return 0
		}
		s.pending = append(s.pending, Arrival{End: s.wpos, At: now})
		return n
	}
	var keep int
	var cut Cut
	s.pending, keep, cut = s.shaper.Shape(now, off, p, s.pending)
	if keep < n || cut != NoCut {
		s.dropping = true
		if s.cut == NoCut {
			s.cut = cut
		}
	}
	return keep
}

// arrived moves the arrivals up to now and returns the number of unread bytes
// that arrived, and the time of the next arrival.
func (s *shapedState) arrived(now time.Time, unread int) (int, time.Time) {
	for s.first < len(s.pending) {
		a := s.pending[s.first]
		if a.At.IsZero() || now.Before(a.At) {
			break
		}
		s.arrivedEnd = a.End
		s.first++
	}
	if s.first == len(s.pending) {
		s.pending, s.first = s.pending[:0], 0
	}
	n := int(min(s.arrivedEnd-s.rpos, int64(unread)))
	var next time.Time
	if s.first < len(s.pending) {
		next = s.pending[s.first].At
	}
	return n, next
}

// ended reports whether the reader gets [io.EOF] now. The buffer is empty.
func (s *shapedState) ended(writerClosed bool) bool {
	if s.cut == CutHold {
		return false
	}
	return (writerClosed || s.cut == CutEOF) && s.first == len(s.pending)
}

// keepArrived forgets the arrivals that did not happen yet. The bytes that
// arrived stay unread. The caller cut the buffer to them.
func (s *shapedState) keepArrived() {
	s.pending, s.first = nil, 0
	s.wpos = s.arrivedEnd
	s.dropping = true
}

// discard forgets the arrivals that did not happen yet.
func (s *shapedState) discard() {
	s.pending, s.first = nil, 0
	s.arrivedEnd = s.wpos
	s.rpos = s.wpos
}

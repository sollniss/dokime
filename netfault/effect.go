package netfault

import (
	"errors"
	"fmt"
	"net"
	"strconv"
	"time"
)

// Direction is a direction of the bytes on a connection.
type Direction uint8

const (
	// Upstream is the direction from the application to the upstream: the
	// bytes of the requests.
	Upstream Direction = 1 << iota
	// Downstream is the direction from the upstream to the application: the
	// bytes of the responses.
	Downstream
	// Both is both directions.
	Both = Upstream | Downstream
)

func (d Direction) String() string {
	switch d {
	case Upstream:
		return "upstream"
	case Downstream:
		return "downstream"
	case Both:
		return "both"
	default:
		return "Direction(" + strconv.Itoa(int(d)) + ")"
	}
}

// index returns 0 for Upstream and 1 for Downstream.
func (d Direction) index() int {
	if d == Downstream {
		return 1
	}
	return 0
}

type effectKind uint8

const (
	kindLatency effectKind = iota + 1
	kindBandwidth
	kindSlicer
	kindReset
	kindClose
	kindBlackhole
)

// Effect is 1 change of the network that a fault applies. The zero value is
// not valid.
type Effect struct {
	kind  effectKind
	dir   Direction
	delay time.Duration
	// jitter is the jitter of a latency. rate is the bytes per second of a
	// bandwidth. size and variation are the sizes of the parts of a slicer.
	// after is the offset of a reset, a close, or a blackhole.
	jitter          time.Duration
	rate            int64
	size, variation int64
	after           int64
	err             error
}

// jitterWindow is the size of the parts of a stream that get their own
// jitter. The jitter of a byte depends only on its offset, not on how the
// writes split the stream.
const jitterWindow = 4 << 10

// Latency delays each byte in both directions by delay, plus or minus a random
// time of at most jitter. Each part of 4 KiB of a stream gets its own jitter
// from the seed of the test. Bytes never overtake each other, as on a TCP
// connection. The jitter must not be more than delay. Use [Effect.In] for 1
// direction.
func Latency(delay, jitter time.Duration) Effect {
	e := Effect{kind: kindLatency, dir: Both, delay: delay, jitter: jitter}
	switch {
	case delay < 0 || jitter < 0:
		e.err = errors.New("netfault: Latency: delay and jitter must not be negative")
	case jitter > delay:
		e.err = errors.New("netfault: Latency: jitter must not be more than delay")
	}
	return e
}

// Bandwidth limits each direction to bytesPerSecond. A byte leaves when the
// bytes before it left. Use [Effect.In] for 1 direction.
func Bandwidth(bytesPerSecond int64) Effect {
	e := Effect{kind: kindBandwidth, dir: Both, rate: bytesPerSecond}
	if bytesPerSecond <= 0 {
		e.err = errors.New("netfault: Bandwidth: the rate must be more than 0")
	}
	return e
}

// Slicer delivers each direction in parts of size bytes, plus or minus a
// random number of at most variation bytes, with delay between 2 parts. The
// sizes of the parts come from the seed of the test, not from the writes. The
// variation must be less than size. Use [Effect.In] for 1 direction.
func Slicer(size, variation int64, delay time.Duration) Effect {
	e := Effect{kind: kindSlicer, dir: Both, size: size, variation: variation, delay: delay}
	switch {
	case size <= 0:
		e.err = errors.New("netfault: Slicer: size must be more than 0")
	case variation < 0 || variation >= size:
		e.err = errors.New("netfault: Slicer: variation must be at least 0 and less than size")
	case delay < 0:
		e.err = errors.New("netfault: Slicer: delay must not be negative")
	}
	return e
}

// ResetAfter resets the connection after n more bytes in the direction, as a
// TCP reset does. The network discards the unread bytes of both sides. The
// reads and the writes of both sides then fail with ECONNRESET. The reset
// arrives after the n bytes, so it has their latency.
func ResetAfter(dir Direction, n int64) Effect {
	return cutEffect(kindReset, "ResetAfter", dir, n)
}

// CloseAfter ends the direction after n more bytes. The reader of the
// direction gets the n bytes and then [io.EOF]. The network loses all later bytes
// of the direction. The other direction stays open.
func CloseAfter(dir Direction, n int64) Effect {
	return cutEffect(kindClose, "CloseAfter", dir, n)
}

// BlackholeAfter stops the direction after n more bytes. The later bytes never
// arrive. The reader waits until its deadline. The writer can write until the
// buffer of the connection is full, as with a TCP window.
func BlackholeAfter(dir Direction, n int64) Effect {
	return cutEffect(kindBlackhole, "BlackholeAfter", dir, n)
}

func cutEffect(kind effectKind, name string, dir Direction, n int64) Effect {
	e := Effect{kind: kind, dir: dir, after: n}
	switch {
	case dir != Upstream && dir != Downstream:
		e.err = fmt.Errorf("netfault: %s: the direction must be Upstream or Downstream", name)
	case n < 0:
		e.err = fmt.Errorf("netfault: %s: n must not be negative", name)
	}
	return e
}

// In returns the effect for the given directions only. It is for [Latency],
// [Bandwidth], and [Slicer].
func (e Effect) In(dir Direction) Effect {
	switch {
	case e.kind != kindLatency && e.kind != kindBandwidth && e.kind != kindSlicer:
		e.err = errors.New("netfault: In is only for Latency, Bandwidth, and Slicer")
	case dir == 0 || dir&^Both != 0:
		e.err = errors.New("netfault: In: the direction must be Upstream, Downstream, or Both")
	default:
		e.dir = dir
	}
	return e
}

func (e Effect) String() string {
	switch e.kind {
	case kindLatency:
		return fmt.Sprintf("latency %v±%v %v", e.delay, e.jitter, e.dir)
	case kindBandwidth:
		return fmt.Sprintf("bandwidth %d B/s %v", e.rate, e.dir)
	case kindSlicer:
		return fmt.Sprintf("slicer %d±%d B every %v %v", e.size, e.variation, e.delay, e.dir)
	case kindReset:
		return fmt.Sprintf("reset after %d B %v", e.after, e.dir)
	case kindClose:
		return fmt.Sprintf("close after %d B %v", e.after, e.dir)
	case kindBlackhole:
		return fmt.Sprintf("blackhole after %d B %v", e.after, e.dir)
	default:
		return "invalid effect"
	}
}

func (e Effect) validate() error {
	if e.err != nil {
		return e.err
	}
	if e.kind == 0 {
		return errors.New("netfault: the zero Effect is not valid")
	}
	return nil
}

// Conn describes a connection for [Where].
type Conn struct {
	// Ordinal is the number of the connection in the order of the dials,
	// from 1, for each fake upstream and top-level test.
	Ordinal int
	// ClientAddr is the address of the client end.
	ClientAddr net.Addr
}

type selectorKind uint8

const (
	selNth selectorKind = iota + 1
	selFirstBytes
	selSometimes
	selWhere
)

// Selector selects the connections that a fault applies to.
type Selector struct {
	kind   selectorKind
	n      int
	prefix string
	p      float64
	fn     func(Conn) bool
	err    error
}

// Nth selects connection n, in the order of the dials, from 1. If the
// connections open one after another, the order is deterministic.
func Nth(n int) Selector {
	s := Selector{kind: selNth, n: n}
	if n < 1 {
		s.err = errors.New("netfault: Nth: n must be at least 1")
	}
	return s
}

// FirstBytes selects the connections whose first write of the application
// starts with prefix, for example "POST /v1/charges". The selection happens at
// that write, so it does not depend on the order of the dials. With TLS, the
// first bytes are the TLS handshake. Use
// [github.com/sollniss/dokime/httpenv.WithoutUpstreamTLS] to select by the
// content of a request.
func FirstBytes(prefix string) Selector {
	s := Selector{kind: selFirstBytes, prefix: prefix}
	if prefix == "" {
		s.err = errors.New("netfault: FirstBytes: the prefix must not be empty")
	}
	return s
}

// Sometimes selects a connection with the probability p. The selection comes
// from the seed of the test, the fault, and the number of the connection, so
// it is the same on each run.
func Sometimes(p float64) Selector {
	s := Selector{kind: selSometimes, p: p}
	if p < 0 || p > 1 {
		s.err = errors.New("netfault: Sometimes: p must be from 0 to 1")
	}
	return s
}

// Where selects the connections for which fn returns true. fn runs with a
// lock held, so fn must not use the network.
func Where(fn func(Conn) bool) Selector {
	s := Selector{kind: selWhere, fn: fn}
	if fn == nil {
		s.err = errors.New("netfault: Where: fn must not be nil")
	}
	return s
}

// bandwidthChunk returns the size of the parts of a stream that a bandwidth
// limit of rate bytes per second delivers. A part takes about 1ms, so each
// byte arrives at most about 1ms after the byte leaves. The parts start at
// fixed offsets of the stream, so they do not depend on how the writes split
// the stream.
func bandwidthChunk(rate int64) int64 { return max(1, rate/1000) }

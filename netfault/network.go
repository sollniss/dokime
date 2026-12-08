package netfault

import (
	"crypto/sha256"
	"encoding/binary"
	"math"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/ext"
	"github.com/sollniss/dokime/internal/engine"
	"github.com/sollniss/dokime/internal/memnet"
)

// newFaultNetwork creates the fault state of the upstream with the name for
// the network of the engine. root is the core of the top-level test.
func newFaultNetwork(root *dokime.Core, name string) engine.FaultNetwork {
	return newNetwork(root, name)
}

// network is the fault state of 1 fake upstream in 1 top-level test. Sub-sessions
// and workers share it.
type network struct {
	name string
	seed uint64
	// start is the time from which the events count.
	start time.Time
	// clock gives each arrival its own instant in a bubble. It is nil
	// outside a bubble.
	clock *deliveryClock
	// writeLog gets the length of each write, for the tests of the package.
	writeLog func(conn int, dir Direction, n int)

	mu        sync.Mutex
	conns     []*conn
	faults    []*Fault
	nextFault int
	down      int
	events    []Event
}

func newNetwork(root *dokime.Core, name string) *network {
	n := &network{
		name:  name,
		seed:  root.DeriveSeed("netfault/" + name),
		start: time.Now(),
	}
	if root.InBubble() {
		n.clock = clockFor(root)
	}
	// In a bubble, time stops when the test body returns. Without the reset,
	// a goroutine that still waits for unread bytes or a delayed reset waits
	// forever.
	t := root.T()
	t.Cleanup(func() {
		n.resetAll()
		if !t.Failed() {
			return
		}
		if events := n.history(); len(events) > 0 {
			var b strings.Builder
			b.WriteString("netfault: events of ")
			b.WriteString(name)
			b.WriteString(" (GOMAXPROCS=")
			b.WriteString(strconv.Itoa(runtime.GOMAXPROCS(0)))
			b.WriteString("):")
			for _, e := range events {
				b.WriteString("\n\t")
				b.WriteString(e.String())
			}
			t.Log(b.String())
		}
	})
	return n
}

// Attach implements engine.FaultNetwork.
func (n *network) Attach(ln *memnet.Listener) { ln.SetDialHook(n.dial) }

func (n *network) resetAll() {
	n.mu.Lock()
	conns := slices.Clone(n.conns)
	n.mu.Unlock()
	for _, c := range conns {
		c.client.Reset()
	}
}

// closeServers closes the upstream end of each open connection, as the
// operating system does when the upstream process stops: the client reads
// the rest and then [io.EOF], or gets a reset if the upstream had unread
// bytes.
func (n *network) closeServers() {
	n.mu.Lock()
	conns := slices.Clone(n.conns)
	n.mu.Unlock()
	for _, c := range conns {
		_ = c.server.Close()
	}
}

func (n *network) dial(client, server *memnet.Conn) error {
	n.mu.Lock()
	if n.down > 0 {
		n.recordLocked(Event{Conn: len(n.conns) + 1, What: "dial refused"})
		n.mu.Unlock()
		return memnet.ErrRefused
	}
	c := &conn{net: n, ordinal: len(n.conns) + 1, client: client, server: server}
	c.dirs[0] = dirState{c: c, dir: Upstream}
	c.dirs[1] = dirState{c: c, dir: Downstream}
	n.conns = append(n.conns, c)
	for _, f := range n.faults {
		c.consider(f)
	}
	n.mu.Unlock()
	// Without a fault, the shapers deliver each byte at once. They must
	// exist from the start, so a later fault knows the offsets.
	client.SetShaper(&c.dirs[0])
	server.SetShaper(&c.dirs[1])
	return nil
}

func (n *network) recordLocked(e Event) {
	if e.At == 0 {
		e.At = time.Since(n.start)
	}
	n.events = append(n.events, e)
}

func (n *network) history() []Event {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.events)
}

// deliveryClock gives each arrival on the networks of a top-level test its
// own instant. So in a bubble, 2 arrivals never wake at the same instant. An
// arrival thus cannot race with another arrival. Without this clock, HTTP/2
// writes its control frames in an order that changes on each run. The clock
// moves an arrival only if another arrival already has the same instant. So a
// delay on 1 connection does not delay the arrivals of other connections.
type deliveryClock struct {
	mu sync.Mutex
	// used holds the instants of the arrivals, in Unix nanoseconds.
	// [deliveryClock.prune] removes the instants before the current time when
	// used has pruneAt entries.
	used    map[int64]struct{}
	pruneAt int
}

// clockFor returns the clock of the top-level test of root. All networks of
// the test share it.
func clockFor(root *dokime.Core) *deliveryClock {
	return ext.TreeValue(root, func(*dokime.Core) *deliveryClock { return &deliveryClock{} })
}

// serialize returns the instant of an arrival for the time at: at, or the
// first free instant after at. Outside a bubble, the clock is nil. The
// arrival then keeps its time.
func (c *deliveryClock) serialize(at time.Time) time.Time {
	if c == nil {
		return at
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.used == nil {
		c.used = make(map[int64]struct{})
	}
	if len(c.used) >= c.pruneAt {
		c.prune(time.Now().UnixNano())
	}
	ns := at.UnixNano()
	shift := 0
	for {
		if _, taken := c.used[ns+int64(shift)]; !taken {
			break
		}
		shift++
	}
	c.used[ns+int64(shift)] = struct{}{}
	return at.Add(time.Duration(shift))
}

// prune removes the instants before now. The arrivals at these instants
// already happened, so a later arrival at the same instant races with none of
// them.
func (c *deliveryClock) prune(now int64) {
	for ns := range c.used {
		if ns < now {
			delete(c.used, ns)
		}
	}
	c.pruneAt = max(64, 2*len(c.used))
}

type conn struct {
	net     *network
	ordinal int
	client  *memnet.Conn
	// server is the end of the upstream. [Network.Down] closes it.
	server *memnet.Conn
	dirs   [2]dirState
	// first holds the start of the first write of the application. decided
	// is true after that write.
	first    string
	decided  bool
	attached []*attachment
	// pending holds the faults with a FirstBytes selector that wait for the
	// first write.
	pending []*Fault
}

// attachment is a fault on a connection. base holds the offset of each
// direction when the fault started on the connection. The offsets of the
// effects count from there.
type attachment struct {
	f    *Fault
	base [2]int64
	// slices holds the state of the slicers, for each effect and direction.
	slices map[sliceKey]*sliceState
}

type sliceKey struct{ effect, dir int }

// sliceState holds the boundaries of the parts of a slicer around the
// current position.
type sliceState struct {
	prev, next int64
	index      uint64
}

// consider attaches the fault to the connection if its selectors select the
// connection. The caller holds n.mu.
func (c *conn) consider(f *Fault) {
	match, wait := c.selects(f)
	switch {
	case wait:
		c.pending = append(c.pending, f)
	case match:
		c.attach(f)
	}
}

// selects reports whether the selectors of the fault select the connection.
// If a FirstBytes selector needs the first write, wait is true.
func (c *conn) selects(f *Fault) (match, wait bool) {
	info := Conn{Ordinal: c.ordinal, ClientAddr: c.client.LocalAddr()}
	for _, s := range f.selectors {
		switch s.kind {
		case selNth:
			if c.ordinal != s.n {
				return false, false
			}
		case selFirstBytes:
			if !c.decided {
				wait = true
			} else if !strings.HasPrefix(c.first, s.prefix) {
				return false, false
			}
		case selSometimes:
			if unit(hash(c.net.seed, bits(f.id), bits(c.ordinal), 's')) >= s.p {
				return false, false
			}
		case selWhere:
			if !s.fn(info) {
				return false, false
			}
		}
	}
	return !wait, wait
}

func (c *conn) attach(f *Fault) {
	a := &attachment{f: f, base: [2]int64{c.dirs[0].pos, c.dirs[1].pos}}
	c.attached = append(c.attached, a)
	c.net.recordLocked(Event{Conn: c.ordinal, What: "fault " + f.label() + " starts"})
}

// decide runs the pending FirstBytes selectors at the first write of the
// application.
func (c *conn) decide(p []byte) {
	c.decided = true
	const keep = 256
	c.first = string(p[:min(len(p), keep)])
	pending := c.pending
	c.pending = nil
	for _, f := range pending {
		if f.removed {
			continue
		}
		if match, _ := c.selects(f); match {
			c.attach(f)
		}
	}
}

// dirState is the shaper of 1 direction of a connection.
type dirState struct {
	c   *conn
	dir Direction
	// pos is the offset of the next byte.
	pos int64
	// last is the arrival of the last byte. busy is the time until which a
	// bandwidth limit sends earlier bytes.
	last, busy time.Time
	// cut is true after a reset or a close. never is true after a blackhole.
	cut, never bool
}

// Shape implements memnet.Shaper. The arrival of each byte depends only on the
// time of its write, its offset, the seed, and the faults. The arrival must not
// depend on how the writes and the reads split the stream.
func (d *dirState) Shape(now time.Time, off int64, p []byte, arr []memnet.Arrival) ([]memnet.Arrival, int, memnet.Cut) {
	c := d.c
	n := c.net
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.writeLog != nil {
		n.writeLog(c.ordinal, d.dir, len(p))
	}
	if d.dir == Upstream && !c.decided && len(p) > 0 {
		c.decide(p)
	}
	end := off + int64(len(p))
	d.pos = end
	if d.cut {
		return arr, 0, memnet.NoCut
	}
	w := writeEffects{cutAt: -1, blackholeAt: noBlackhole}
	if len(c.attached) > 0 {
		d.effectsOn(&w, end)
	}
	keepEnd := end
	if w.cut != nil {
		keepEnd = max(w.cutAt, off)
	}

	// The bandwidth sends the kept bytes after the earlier bytes.
	sendStart := now
	if w.rate > 0 && d.busy.After(now) {
		sendStart = d.busy
	}
	for pos := off; pos < keepEnd; {
		partEnd := min(keepEnd, d.nextBoundary(pos))
		if w.blackholeAt > pos && w.blackholeAt < partEnd {
			partEnd = w.blackholeAt
		}
		if d.never || pos >= w.blackholeAt {
			arr = append(arr, memnet.Arrival{End: partEnd})
			d.blackhole(pos)
			pos = partEnd
			continue
		}
		depart := now
		if w.rate > 0 {
			depart = sendStart.Add(time.Duration((partEnd - off) * int64(time.Second) / w.rate))
			d.busy = depart
		}
		at := depart.Add(w.latency + d.jitter(pos))
		if gap, ok := d.sliceGap(pos); ok {
			at = laterOf(at, d.last.Add(gap))
		}
		at = n.clock.serialize(laterOf(at, d.last))
		d.last = at
		arr = append(arr, memnet.Arrival{End: partEnd, At: at})
		pos = partEnd
	}
	if w.cut == nil {
		return arr, int(keepEnd - off), memnet.NoCut
	}
	return arr, int(keepEnd - off), d.cutAfter(now, &w)
}

// writeEffects holds the effects of the faults of a connection on 1 write in
// 1 direction.
type writeEffects struct {
	// cut is the earliest reset or close in the write, or nil. cutAt is its
	// offset.
	cut   *Effect
	cutAt int64
	// blackholeAt is the offset of the earliest blackhole, or noBlackhole.
	blackholeAt int64
	// latency is the sum of the latencies.
	latency time.Duration
	// rate is the lowest bandwidth, or 0 without a bandwidth.
	rate int64
}

// noBlackhole is the offset of a blackhole that no write reaches.
const noBlackhole = math.MaxInt64

// effectsOn adds to w the effects of the attached faults on a write that ends
// at the offset end. The caller holds the lock of the network.
func (d *dirState) effectsOn(w *writeEffects, end int64) {
	idx := d.dir.index()
	for _, a := range d.c.attached {
		if a.f.removed {
			continue
		}
		for i := range a.f.effects {
			if e := &a.f.effects[i]; e.dir&d.dir != 0 {
				w.add(e, a.base[idx], end)
			}
		}
	}
}

// add adds 1 effect of a fault to w. base is the offset at which the fault
// started on the connection.
func (w *writeEffects) add(e *Effect, base, end int64) {
	switch e.kind {
	case kindLatency:
		w.latency += e.delay
	case kindBandwidth:
		if w.rate == 0 || e.rate < w.rate {
			w.rate = e.rate
		}
	case kindReset, kindClose:
		if at := base + e.after; at <= end && (w.cutAt < 0 || at < w.cutAt) {
			w.cutAt, w.cut = at, e
		}
	case kindBlackhole:
		if at := base + e.after; at < w.blackholeAt {
			w.blackholeAt = at
		}
	case kindSlicer:
		// A slicer changes only the boundaries of the parts.
	}
}

// blackhole marks the direction as a blackhole from the offset pos. Only the
// first call has an effect. The caller holds the lock of the network.
func (d *dirState) blackhole(pos int64) {
	if d.never {
		return
	}
	d.never = true
	d.c.net.recordLocked(Event{Conn: d.c.ordinal, Dir: d.dir, Offset: pos, What: "blackhole"})
}

// cutAfter cuts the direction after the kept bytes of a write with a reset or
// a close. It returns how the connection ends. The caller holds the lock of
// the network.
func (d *dirState) cutAfter(now time.Time, w *writeEffects) memnet.Cut {
	c := d.c
	n := c.net
	// The reset or the close arrives after the kept bytes. After a
	// blackhole, it never arrives.
	d.cut = true
	if d.never {
		return memnet.CutHold
	}
	fire := n.clock.serialize(laterOf(d.last, now.Add(w.latency)))
	what := "reset"
	if w.cut.kind == kindClose {
		what = "close"
	}
	n.recordLocked(Event{At: fire.Sub(n.start), Conn: c.ordinal, Dir: d.dir, Offset: w.cutAt, What: what})
	if w.cut.kind == kindClose {
		return memnet.CutEOF
	}
	// The reader gets no io.EOF before the reset arrives, also if the
	// writer closes its end, as a TCP reset on the way.
	time.AfterFunc(fire.Sub(now), c.client.Reset)
	return memnet.CutHold
}

// nextBoundary returns the end of the part of the stream from pos. The end is
// the next boundary of a jitter window, of a slicer part, or of a bandwidth
// chunk.
func (d *dirState) nextBoundary(pos int64) int64 {
	next := int64(-1)
	for _, a := range d.c.attached {
		if a.f.removed {
			continue
		}
		for i := range a.f.effects {
			e := &a.f.effects[i]
			if e.dir&d.dir == 0 {
				continue
			}
			var b int64
			switch e.kind {
			case kindLatency:
				if e.jitter == 0 {
					continue
				}
				b = (pos/jitterWindow + 1) * jitterWindow
			case kindBandwidth:
				chunk := bandwidthChunk(e.rate)
				b = (pos/chunk + 1) * chunk
			case kindSlicer:
				b = d.slice(a, i, e, pos).next
			case kindReset, kindClose, kindBlackhole:
				fallthrough
			default:
				continue
			}
			if next < 0 || b < next {
				next = b
			}
		}
	}
	if next < 0 {
		return 1<<63 - 1
	}
	return next
}

// slice advances the slicer state of an effect to the part that contains pos
// and returns the state.
func (d *dirState) slice(a *attachment, i int, e *Effect, pos int64) *sliceState {
	key := sliceKey{effect: i, dir: d.dir.index()}
	s := a.slices[key]
	if s == nil {
		if a.slices == nil {
			a.slices = map[sliceKey]*sliceState{}
		}
		s = &sliceState{prev: a.base[key.dir], next: a.base[key.dir]}
		a.slices[key] = s
	}
	for s.next <= pos {
		s.prev = s.next
		size := e.size
		if e.variation > 0 {
			v := hash(d.c.net.seed, bits(a.f.id), bits(d.c.ordinal), uint64(d.dir), bits(i), s.index)
			size += spread(v, e.variation)
		}
		s.next += size
		s.index++
	}
	return s
}

// sliceGap returns the delay of a slicer before the part at pos. A slicer
// waits only between 2 of its parts, so ok is false unless pos is the start
// of a part after the first.
func (d *dirState) sliceGap(pos int64) (gap time.Duration, ok bool) {
	for _, a := range d.c.attached {
		if a.f.removed {
			continue
		}
		for i := range a.f.effects {
			e := &a.f.effects[i]
			if e.kind != kindSlicer || e.dir&d.dir == 0 {
				continue
			}
			s := d.slice(a, i, e, pos)
			if pos == s.prev && pos != a.base[d.dir.index()] {
				ok = true
				gap = max(gap, e.delay)
			}
		}
	}
	return gap, ok
}

// jitter returns the sum of the jitters of the latencies for the window of
// pos.
func (d *dirState) jitter(pos int64) time.Duration {
	var sum time.Duration
	for _, a := range d.c.attached {
		if a.f.removed {
			continue
		}
		for i := range a.f.effects {
			e := &a.f.effects[i]
			if e.kind != kindLatency || e.jitter == 0 || e.dir&d.dir == 0 {
				continue
			}
			v := hash(d.c.net.seed, bits(a.f.id), bits(d.c.ordinal), uint64(d.dir), bits(i), bits(pos/jitterWindow))
			sum += time.Duration(spread(v, int64(e.jitter)))
		}
	}
	return sum
}

func laterOf(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// hash mixes the values into 1 random number. The same values give the same
// number on each run and on each computer. SHA-256 spreads a change in any
// bit of the values over all bits of the result, also the high bits that
// [unit] reads.
func hash(values ...uint64) uint64 {
	// The callers give at most 6 values, so the bytes stay on the stack.
	var buf [64]byte
	b := buf[:0]
	for _, v := range values {
		b = binary.LittleEndian.AppendUint64(b, v)
	}
	sum := sha256.Sum256(b)
	return binary.LittleEndian.Uint64(sum[:8])
}

// unit returns a number from 0 to 1 for a random number.
func unit(v uint64) float64 { return float64(v>>11) / (1 << 53) }

// bits returns the value of a counter or of an offset as an input for [hash].
// The conversion keeps all bits of the value, so a negative value also gives a
// stable hash.
func bits[T int | int64](n T) uint64 { return uint64(n) }

// spread maps the random number v to a number from -w to w. w is not
// negative.
func spread(v uint64, w int64) int64 {
	return int64(v%uint64(2*w+1)) - w //nolint:gosec // The result is in the range from -w to w.
}

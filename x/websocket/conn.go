package websocket

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
)

// inboxSize is the number of unread data messages that the reader goroutine
// keeps. On a full queue, the reader goroutine waits and answers no ping.
const inboxSize = 1024

// maxMessageSize limits the payload of 1 data message over all of its frames.
// A message of many frames thus cannot use all memory of the test.
const maxMessageSize = 32 << 20

// ConnOf is a WebSocket connection of the test. M is the type of the
// messages that [ConnOf.Expect] and [ConnOf.Messages] return. [Conn] is the
// connection with the message type [*DefaultMessage].
//
// The methods that fail the test also stop it, so call them on the test
// goroutine or in a [dokime.SessionBase.Concurrent] worker. The test can send
// on 1 such goroutine and read on another.
type ConnOf[M MessageMixin] struct {
	connSide

	t   dokime.TestingT
	cfg config

	// wmu guards the writes and sentClose. The reader goroutine also writes.
	wmu       sync.Mutex
	sentClose bool
	// rng and readRNG are the generators of the test and of the reader
	// goroutine. A ping of the peer thus does not change the mask keys of the
	// test. Both are nil on a server connection, because a server does not
	// mask.
	rng     *rand.Rand
	readRNG *rand.Rand

	// inbox closes when the reader goroutine ends.
	inbox chan received
	// done closes when the reader goroutine ends. Then peerClose or readErr
	// holds the reason of the end.
	done      chan struct{}
	peerClose *closeInfo
	readErr   error
	// stop closes when the test closes the connection, so a reader goroutine
	// that waits on a full queue ends.
	stop     chan struct{}
	stopOnce sync.Once

	logMu sync.Mutex
	// log holds the last logKeep lines of the exchange. logDropped is the
	// number of the lines before them.
	log        []string
	logDropped int
	// received is only for the reader goroutine.
	received int
}

// Conn is the connection with the message type [*DefaultMessage].
type Conn = ConnOf[*DefaultMessage]

// connSide holds the parts of a connection that differ between the client
// side and the server side.
type connSide struct {
	rw io.ReadWriteCloser
	// closeFn closes the connection below the protocol.
	closeFn func()
	// up is nil for a connection from [Upstream.Accept].
	up *httpenv.Upgraded
	// server is true for a connection from [Upstream.Accept]. A server does
	// not mask its frames.
	server      bool
	subprotocol string
}

// closeInfo holds the close frame of the peer.
type closeInfo struct {
	code   StatusCode
	reason string
}

// newConn creates the connection and starts the reader goroutine.
func newConn[M MessageMixin](t dokime.TestingT, cfg config, rng, readRNG *rand.Rand, side connSide) *ConnOf[M] {
	c := &ConnOf[M]{
		connSide: side,
		t:        t,
		cfg:      cfg,
		rng:      rng,
		readRNG:  readRNG,
		inbox:    make(chan received, inboxSize),
		done:     make(chan struct{}),
		stop:     make(chan struct{}),
	}
	go c.readLoop()
	return c
}

// shutdown closes the connection below the protocol and ends the reader
// goroutine. You can call shutdown more than once.
func (c *ConnOf[M]) shutdown() {
	c.stopOnce.Do(func() { close(c.stop) })
	c.closeFn()
}

// Subprotocol returns the subprotocol that the server selected, or "" if
// the server selected none.
func (c *ConnOf[M]) Subprotocol() string { return c.subprotocol }

// Upgraded returns the response of the handshake of a connection from
// [Dial]. For a connection from [Upstream.Accept], Upgraded returns nil.
func (c *ConnOf[M]) Upgraded() *httpenv.Upgraded { return c.up }

// Send sends a text message.
func (c *ConnOf[M]) Send(text string) *ConnOf[M] {
	c.t.Helper()
	c.sendData(MessageText, []byte(text))
	return c
}

// SendBytes sends a binary message.
func (c *ConnOf[M]) SendBytes(p []byte) *ConnOf[M] {
	c.t.Helper()
	c.sendData(MessageBinary, p)
	return c
}

// SendJSON encodes v as JSON and sends it as a text message. If SendJSON
// cannot encode v, it fails the test and stops it.
func (c *ConnOf[M]) SendJSON(v any) *ConnOf[M] {
	c.t.Helper()
	p, err := json.Marshal(v)
	if err != nil {
		c.t.Fatalf("websocket: SendJSON: encode %T: %s", v, err.Error())
	}
	c.sendData(MessageText, p)
	return c
}

func (c *ConnOf[M]) sendData(typ MessageType, p []byte) {
	c.t.Helper()
	c.logf(">>", "%s %s", typ, describePayload(typ, p))
	c.write(frame{fin: true, opcode: typ.opcode(), payload: p})
}

// RawFrame sends 1 frame exactly as given. Use it for a frame that a
// correct peer never sends, for example a reserved opcode. On a connection
// from [Dial], RawFrame masks the frame.
//
// After a close frame from RawFrame, the connection sends no close frame of
// its own. A later [ConnOf.Close] only waits for the answer of the peer.
func (c *ConnOf[M]) RawFrame(fin bool, opcode Opcode, payload []byte) *ConnOf[M] {
	c.t.Helper()
	c.logf(">>", "raw frame %s fin=%t %s", opcode, fin, describePayload(MessageBinary, payload))
	c.write(frame{fin: fin, opcode: opcode, payload: payload})
	return c
}

// write fails the test and stops it if the write fails, because the test
// cannot continue without the connection.
func (c *ConnOf[M]) write(f frame) {
	c.t.Helper()
	c.wmu.Lock()
	if f.opcode&0x0F == OpcodeClose {
		c.sentClose = true
	}
	err := writeFrame(c.rw, c.rng, f, !c.server)
	c.wmu.Unlock()
	if err != nil {
		c.fatalf("write "+f.opcode.String()+" frame", "%s", err.Error())
	}
}

// writeControl returns the error, because the reader goroutine cannot fail the
// test.
func (c *ConnOf[M]) writeControl(opcode Opcode, payload []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	return writeFrame(c.rw, c.readRNG, frame{fin: true, opcode: opcode, payload: payload}, !c.server)
}

// Expect returns the next data message from the peer. If no message
// arrives before the timeout, or if the connection ends first, Expect fails
// the test and stops it. A [Timeout] option of the call replaces the timeout
// of the connection. Inside a bubble, the timeout uses the fake clock.
func (c *ConnOf[M]) Expect(opts ...Option) M {
	c.t.Helper()
	cfg := c.cfg
	cfg.apply(opts)
	timer := time.NewTimer(cfg.timeout)
	defer timer.Stop()
	select {
	case m, ok := <-c.inbox:
		return c.expected(m, ok)
	case <-timer.C:
		// A message in the queue wins over the timer, so a timeout of 0
		// does not hide a message that already arrived.
		select {
		case m, ok := <-c.inbox:
			return c.expected(m, ok)
		default:
			c.fatalf("Expect", "no message within %s", cfg.timeout)
		}
	}
	var zero M
	return zero
}

func (c *ConnOf[M]) expected(m received, ok bool) M {
	c.t.Helper()
	if !ok {
		c.fatalf("Expect", "%s", c.endReason())
	}
	return bindMessage(c, m)
}

// Messages returns an iterator over the data messages from the peer. The
// iterator waits for each message and stops when the connection ends. If the
// range stops early, a later call continues with the next message. If the
// connection ends with an error of the peer, the iterator fails the test.
//
// Messages has no timeout. Inside a bubble, Go reports a range that waits
// forever as a deadlock.
func (c *ConnOf[M]) Messages() iter.Seq[M] {
	return func(yield func(M) bool) {
		for m := range c.inbox {
			if !yield(bindMessage(c, m)) {
				return
			}
		}
		c.reportReadErr("Messages")
	}
}

// Close sends a close frame with the given status code and reason, then
// waits for the close frame of the peer. If the peer answers nothing before
// the timeout, or answers with another status code, Close fails the test. If
// the peer closes with its own status code, use [ConnOf.ExpectClose].
//
// The status code must be valid in a close frame. The reason must have at most
// 123 bytes of UTF-8. For another close frame, Close fails the test and stops
// it. Use [ConnOf.RawFrame] to send such a frame.
func (c *ConnOf[M]) Close(code StatusCode, reason string, opts ...Option) {
	c.t.Helper()
	cfg := c.cfg
	cfg.apply(opts)
	if problem := checkClose(code, reason); problem != "" {
		c.fatalf("Close", "%s", problem)
	}
	select {
	case <-c.stop:
		return
	default:
	}
	defer c.shutdown()
	select {
	case <-c.done:
		c.reportReadErr("Close")
		return
	default:
	}
	// After a close frame from RawFrame, Close checks no status code, because
	// that frame can hold any code.
	sent := c.sendClose(code, reason)
	timer := time.NewTimer(cfg.timeout)
	defer timer.Stop()
	for {
		select {
		case <-c.done:
			c.reportCloseAnswer(code, sent)
			return
		case _, ok := <-c.inbox:
			// Discard the message, so the reader goroutine can continue to the
			// close frame. The reader goroutine closes the queue just before
			// it closes done.
			if !ok {
				<-c.done
				c.reportCloseAnswer(code, sent)
				return
			}
		case <-timer.C:
			// The end of the connection wins over the timer, so a timeout of
			// 0 does not hide a close frame that already arrived.
			select {
			case <-c.done:
				c.reportCloseAnswer(code, sent)
			default:
				c.errorf("Close", "no close frame from the peer within %s", cfg.timeout)
			}
			return
		}
	}
}

// reportCloseAnswer checks the end of the connection after Close. The caller
// waits for done first.
func (c *ConnOf[M]) reportCloseAnswer(code StatusCode, sent bool) {
	c.t.Helper()
	c.reportReadErr("Close")
	if sent && c.peerClose != nil && c.peerClose.code != code {
		c.errorf("Close", "the peer answered with %d %q, want %d",
			c.peerClose.code, c.peerClose.reason, code)
	}
}

// reportReadErr fails the test if the connection ended with an error. The
// reader goroutine cannot fail the test, so the test goroutine reports the
// error.
func (c *ConnOf[M]) reportReadErr(op string) {
	c.t.Helper()
	if c.readErr != nil {
		c.errorf(op, "%s", c.endReason())
	}
}

// CloseNow closes the connection without a close frame. The peer then sees
// the same result as when the other side disconnects.
func (c *ConnOf[M]) CloseNow() {
	c.shutdown()
}

// inboxFull describes a full queue for a failure message. On a full queue, the
// reader goroutine reads no close frame.
func (c *ConnOf[M]) inboxFull() string {
	if len(c.inbox) < cap(c.inbox) {
		return ""
	}
	return fmt.Sprintf(" (the queue holds %d unread messages, so the reader goroutine "+
		"cannot read the close frame; read the messages first, or call Close)", cap(c.inbox))
}

// ExpectClose waits for the peer to close the connection. It fails the test
// and stops it if the peer sends no close frame before the timeout. It
// fails the test if the status code of the close frame is not the given
// code. ExpectClose returns the reason of the close frame.
func (c *ConnOf[M]) ExpectClose(code StatusCode, opts ...Option) string {
	c.t.Helper()
	cfg := c.cfg
	cfg.apply(opts)
	timer := time.NewTimer(cfg.timeout)
	defer timer.Stop()
	select {
	case <-c.done:
	case <-timer.C:
		// The end of the connection wins over the timer, so a timeout of 0
		// does not hide a close frame that already arrived.
		select {
		case <-c.done:
		default:
			full := c.inboxFull()
			c.shutdown()
			c.fatalf("ExpectClose", "no close frame from the peer within %s%s", cfg.timeout, full)
		}
	}
	c.shutdown()
	if c.peerClose == nil {
		c.fatalf("ExpectClose", "%s", c.endReason())
	}
	if c.peerClose.code != code {
		c.errorf("ExpectClose", "the peer closed with %d %q, want %d",
			c.peerClose.code, c.peerClose.reason, code)
	}
	return c.peerClose.reason
}

// sendClose returns false and sends nothing if the connection already sent a
// close frame.
func (c *ConnOf[M]) sendClose(code StatusCode, reason string) bool {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if c.sentClose {
		return false
	}
	c.sentClose = true
	c.logClose(code, reason)
	// A write error means that the peer already closed the connection. The
	// reader goroutine reports that end.
	_ = writeFrame(c.rw, c.rng, frame{fin: true, opcode: OpcodeClose, payload: closePayload(code, reason)}, !c.server)
	return true
}

// logClose records a close frame. A close frame with the code 1005 has no
// status code on the wire.
func (c *ConnOf[M]) logClose(code StatusCode, reason string) {
	if code == StatusNoStatusReceived {
		c.logf(">>", "close (no status code)")
		return
	}
	c.logf(">>", "close %d %q", code, reason)
}

// endReason describes why the connection ended, for a failure message.
func (c *ConnOf[M]) endReason() string {
	if c.peerClose != nil {
		return fmt.Sprintf("the peer closed the connection with %d %q", c.peerClose.code, c.peerClose.reason)
	}
	if c.readErr != nil {
		return "the connection ended: " + c.readErr.Error()
	}
	return "the connection ended"
}

// readLoop is the reader goroutine. It cannot fail the test, so it records the
// reason of the end. The next call of the test reports that reason.
func (c *ConnOf[M]) readLoop() {
	defer close(c.done)
	defer close(c.inbox)
	var (
		br  = bufio.NewReader(c.rw)
		msg fragments
	)
	for {
		f, err := readFrame(br, c.server)
		if err != nil {
			c.readErr = err
			return
		}
		switch f.opcode {
		case OpcodeClose:
			c.handleClose(f.payload)
			return
		case OpcodePing:
			err = c.answerPing(f.payload)
		case OpcodePong:
			c.logf("<<", "pong %s", describePayload(MessageBinary, f.payload))
		case OpcodeText, OpcodeBinary, OpcodeContinuation:
			err = c.readData(&msg, f)
		default:
			err = fmt.Errorf("the peer sent a frame with the reserved %s", f.opcode)
		}
		if err != nil {
			c.readErr = err
			return
		}
	}
}

// answerPing writes the pong for a ping of the peer.
func (c *ConnOf[M]) answerPing(payload []byte) error {
	desc := describePayload(MessageBinary, payload)
	c.logf("<<", "ping %s", desc)
	c.logf(">>", "pong %s", desc)
	if err := c.writeControl(OpcodePong, payload); err != nil {
		return fmt.Errorf("write pong: %w", err)
	}
	return nil
}

// readData adds a data frame to the message msg. If the frame ends the
// message, readData delivers the message to the test.
func (c *ConnOf[M]) readData(msg *fragments, f frame) error {
	if err := msg.add(f); err != nil {
		return err
	}
	typ, data, ok := msg.take(f)
	switch {
	case !ok:
		return nil
	case typ == MessageText && !utf8.Valid(data):
		return errors.New("the peer sent a text message that is not UTF-8")
	case !c.deliver(typ, data):
		return errors.New("the test closed the connection")
	}
	return nil
}

// fragments collects the frames of a data message.
type fragments struct {
	data []byte
	typ  MessageType
	open bool // a message of more than 1 frame is open
}

// add puts the payload of a data frame into the message. The message keeps the
// payload of the first frame without a copy, because readFrame allocates a new
// payload for each frame.
func (m *fragments) add(f frame) error {
	if f.opcode == OpcodeContinuation {
		if !m.open {
			return errors.New("the peer sent a continuation frame without a message")
		}
		if len(m.data)+len(f.payload) > maxMessageSize {
			return fmt.Errorf("the peer sent a message of more than %d bytes", maxMessageSize)
		}
		m.data = append(m.data, f.payload...)
		return nil
	}
	if m.open {
		return fmt.Errorf("the peer sent a %s frame inside a fragmented message", f.opcode)
	}
	m.typ, m.open, m.data = MessageText, true, f.payload
	if f.opcode == OpcodeBinary {
		m.typ = MessageBinary
	}
	return nil
}

// take returns the complete message if f is its last frame.
func (m *fragments) take(f frame) (MessageType, []byte, bool) {
	if !m.open || !f.fin {
		return 0, nil, false
	}
	data := m.data
	m.open, m.data = false, nil
	return m.typ, data, true
}

// handleClose records the close frame of the peer and answers it, if the
// test did not send a close frame already.
func (c *ConnOf[M]) handleClose(payload []byte) {
	code, reason, err := decodeClose(payload)
	if err != nil {
		c.readErr = err
		return
	}
	c.peerClose = &closeInfo{code: code, reason: reason}
	c.logf("<<", "close %d %q", code, reason)
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if c.sentClose {
		return
	}
	c.sentClose = true
	// The answer repeats the status code of the peer, also if there is none.
	c.logClose(code, "")
	_ = writeFrame(c.rw, c.readRNG, frame{fin: true, opcode: OpcodeClose, payload: closePayload(code, "")}, !c.server)
}

// deliver puts a data message into the queue. It returns false if the test
// closed the connection.
func (c *ConnOf[M]) deliver(typ MessageType, data []byte) bool {
	c.received++
	c.logf("<<", "%s %s", typ, describePayload(typ, data))
	select {
	case c.inbox <- received{typ: typ, data: data, seq: c.received}:
		return true
	case <-c.stop:
		return false
	}
}

// logKeep is the number of lines of the exchange that a failure message
// shows.
const logKeep = 20

// logf adds 1 line to the record of the exchange. dir is ">>" for a sent frame
// and "<<" for a received frame.
func (c *ConnOf[M]) logf(dir, format string, args ...any) {
	line := dir + " " + fmt.Sprintf(format, args...)
	c.logMu.Lock()
	defer c.logMu.Unlock()
	if len(c.log) == logKeep {
		c.logDropped++
		c.log = slices.Delete(c.log, 0, 1)
	}
	c.log = append(c.log, line)
}

// errorf fails the test with a message for the operation op. The record of the
// exchange follows the message.
func (c *ConnOf[M]) errorf(op, format string, args ...any) {
	c.t.Helper()
	c.t.Errorf("websocket: %s: %s%s", op, fmt.Sprintf(format, args...), c.renderLog())
}

// fatalf fails the test as [ConnOf.errorf] does and also stops the test.
func (c *ConnOf[M]) fatalf(op, format string, args ...any) {
	c.t.Helper()
	c.errorf(op, format, args...)
	c.t.FailNow()
}

func (c *ConnOf[M]) renderLog() string {
	c.logMu.Lock()
	defer c.logMu.Unlock()
	var sb strings.Builder
	sb.WriteString("\n--- websocket exchange ---\n")
	if c.logDropped > 0 {
		sb.WriteString("... (")
		sb.WriteString(strconv.Itoa(c.logDropped))
		sb.WriteString(" earlier lines)\n")
	}
	if len(c.log) == 0 {
		sb.WriteString("(no frames)\n")
	}
	for _, line := range c.log {
		sb.WriteString(line)
		sb.WriteByte('\n')
	}
	return sb.String()
}

// maxDescribe is the number of bytes of a payload that a log line shows.
const maxDescribe = 200

func describePayload(typ MessageType, p []byte) string {
	if typ == MessageText {
		if len(p) > maxDescribe {
			return fmt.Sprintf("%q... (%d bytes)", p[:maxDescribe], len(p))
		}
		return fmt.Sprintf("%q", p)
	}
	if len(p) > maxDescribe {
		return fmt.Sprintf("%x... (%d bytes)", p[:maxDescribe], len(p))
	}
	return fmt.Sprintf("(%d bytes) %x", len(p), p)
}

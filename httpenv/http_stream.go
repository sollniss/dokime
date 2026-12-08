// This file contains the stream response, the stream form of Response.

package httpenv

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"iter"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sollniss/dokime/assertion"
)

// StreamResponse is the stream response that [RequestBase.Stream] returns. It
// gives the body to the test while the handler writes it. Events, Lines, and
// Read share the same position in the body. A range that stops early leaves
// the rest of the body in the stream.
//
// Read a stream from only 1 goroutine at a time. If the test calls neither
// Collect nor Close, a cleanup of the test closes the body at the end of the
// test.
type StreamResponse[R ResponseMixin] struct {
	// resp holds the head in Raw and the bytes that arrived so far in Body.
	resp  *Response
	chain *assertion.Chain
	// src is the open body. All read methods share the buffer of r, so a line
	// that arrived only in part stays in the buffer.
	src  io.ReadCloser
	r    *bufio.Reader
	rec  streamRecorder
	done bool // the body reached its end or failed
	// failed is true if a read failed before the end of the body. The body
	// is then not complete.
	failed bool
	// closed is true after Close. Close can run in another goroutine than a
	// read.
	closed atomic.Bool
	// next is the parser of NextEvent. It keeps the last event ID between
	// the calls.
	next sseParser
	// finish runs the response interceptors and the [WithAfterRequest] hooks of
	// the send.
	finish func(*Response)
}

// streamRecorder appends every byte that the stream reads to resp.Body.
type streamRecorder struct {
	resp *Response
	buf  bytes.Buffer
	// mu guards detached and the writes to resp.Body, because a read whose
	// timeout expired can still write in its goroutine.
	mu sync.Mutex
	// detached is true after a timeout of NextLine. Then the recorder discards
	// the bytes, so resp.Body does not change after the failure.
	detached bool
}

func (w *streamRecorder) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.detached {
		return len(p), nil
	}
	n, err := w.buf.Write(p)
	w.resp.Body = w.buf.Bytes()
	return n, err
}

// detach stops the recorder.
func (w *streamRecorder) detach() {
	w.mu.Lock()
	w.detached = true
	w.mu.Unlock()
}

func newStreamResponse[R ResponseMixin](resp *Response, names []string) *StreamResponse[R] {
	s := &StreamResponse[R]{
		resp:  resp,
		chain: assertion.NewChain(resp.T, names...).WithDetail(detailOf(resp)),
		src:   resp.Raw.Body,
		rec:   streamRecorder{resp: resp},
	}
	s.r = bufio.NewReader(io.TeeReader(s.src, &s.rec))
	return s
}

// Status fails the test if the response does not have the given HTTP status
// code.
func (s *StreamResponse[R]) Status(want int) *StreamResponse[R] {
	s.resp.T.Helper()
	checkStatus(s.chain, s.resp, want)
	return s
}

// Header fails the test if the response header does not have the given
// value.
func (s *StreamResponse[R]) Header(key, want string) *StreamResponse[R] {
	s.resp.T.Helper()
	checkHeader(s.chain, s.resp, key, want)
	return s
}

// ContentType fails the test if the Content-Type header does not have the
// given media type. See [ResponseBase.ContentType].
func (s *StreamResponse[R]) ContentType(mediaType string) *StreamResponse[R] {
	s.resp.T.Helper()
	checkContentType(s.chain, s.resp, mediaType)
	return s
}

// Raw returns the [http.Response] below the stream response. Do not read its
// Body directly, because the failure output then misses the bytes.
func (s *StreamResponse[R]) Raw() *http.Response { return s.resp.Raw }

// Received returns the body that arrived so far. Do not change the slice,
// because the failure output reads from the same underlying array.
func (s *StreamResponse[R]) Received() []byte { return s.resp.Body }

// Read reads from the body as it arrives. Read returns [io.EOF] at the end of
// the body and after [StreamResponse.Close].
func (s *StreamResponse[R]) Read(p []byte) (int, error) {
	if s.closed.Load() || s.done {
		return 0, io.EOF
	}
	n, err := s.r.Read(p)
	if err != nil {
		s.done = true
		s.failed = !errors.Is(err, io.EOF) && !s.closed.Load()
		if s.closed.Load() {
			err = io.EOF
		}
	}
	return n, err
}

// Lines returns an iterator over the lines of the body as the lines arrive. A
// line does not end with "\n" or "\r\n". If Lines cannot read the body, it
// fails the test.
func (s *StreamResponse[R]) Lines() iter.Seq[string] {
	return func(yield func(string) bool) {
		s.resp.T.Helper()
		for {
			line, err := s.readLine("Lines")
			if line != "" || err == nil {
				if !yield(line) {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}
}

// readLine reads the next line without the "\n" or "\r\n" at its end. At the
// end of the body, readLine returns [io.EOF] and the last line without "\n".
// A [StreamResponse.Close] during the read also ends the body. For any other
// error, readLine fails the test through the chain.
func (s *StreamResponse[R]) readLine(op string) (string, error) {
	s.resp.T.Helper()
	if s.closed.Load() || s.done {
		return "", io.EOF
	}
	line, err := s.r.ReadString('\n')
	return s.endLine(op, line, err)
}

// endLine handles the result of a read of 1 line, as readLine describes.
func (s *StreamResponse[R]) endLine(op, line string, err error) (string, error) {
	s.resp.T.Helper()
	if err != nil {
		s.done = true
		if s.closed.Load() {
			err = io.EOF
		}
		s.failed = !errors.Is(err, io.EOF)
		if s.failed {
			s.chain.Derive(op).Failf("read", "%s", err.Error())
		}
	}
	line = strings.TrimSuffix(line, "\n")
	return strings.TrimSuffix(line, "\r"), err
}

// DefaultStreamTimeout is the time that [StreamResponse.NextLine] and
// [StreamResponse.NextEvent] wait without a timeout argument.
const DefaultStreamTimeout = 5 * time.Second

// NextLine returns the next line of the body, without the "\n" or "\r\n" at
// its end. If no line arrives before the timeout, or if the body ends first,
// NextLine fails the test and stops it. Without a timeout argument, the timeout
// is [DefaultStreamTimeout]. Inside a bubble, the timeout uses the fake clock.
// After a timeout, NextLine closes the stream.
func (s *StreamResponse[R]) NextLine(timeout ...time.Duration) string {
	s.resp.T.Helper()
	line, ok := s.nextLine("NextLine", time.Now(), streamTimeout(timeout))
	if !ok {
		s.resp.T.FailNow()
	}
	return line
}

// NextEvent returns the next server-sent event of the body, as
// [StreamResponse.NextLine] does for a line. The ID of the event is the last
// ID of the earlier calls of NextEvent, as in 1 range over
// [StreamResponse.Events].
func (s *StreamResponse[R]) NextEvent(timeout ...time.Duration) ServerSentEvent {
	s.resp.T.Helper()
	start, d := time.Now(), streamTimeout(timeout)
	for {
		line, read := s.nextLine("NextEvent", start, d)
		if !read {
			s.resp.T.FailNow()
		}
		if ev, ok := s.next.line(line); ok {
			return ev
		}
	}
}

func streamTimeout(timeout []time.Duration) time.Duration {
	if len(timeout) > 0 {
		return timeout[0]
	}
	return DefaultStreamTimeout
}

// lineRead is the result of a read of 1 line in a goroutine.
type lineRead struct {
	line string
	err  error
}

// nextLine reads the next line until the timeout d after start. The read runs
// in a goroutine, so that the timer can stop the wait. At a timeout, nextLine
// closes the body and stops the recorder of the body. If no line arrives,
// nextLine fails the chain and returns false.
func (s *StreamResponse[R]) nextLine(op string, start time.Time, d time.Duration) (string, bool) {
	s.resp.T.Helper()
	if s.closed.Load() || s.done {
		s.chain.Derive(op).Failf("read", "the stream ended before the next line")
		return "", false
	}
	done := make(chan lineRead, 1)
	go func() {
		line, err := s.r.ReadString('\n')
		done <- lineRead{line, err}
	}()
	timer := time.NewTimer(time.Until(start.Add(d)))
	defer timer.Stop()
	var res lineRead
	select {
	case res = <-done:
	case <-timer.C:
		// A line that arrived together with the timer wins.
		select {
		case res = <-done:
		default:
			// The read goroutine ends when the body or the connection closes.
			// The test does not wait for it. In a bubble, the transport can
			// wait for a lock of the goroutine. Then a wait of the test
			// stops the clock.
			s.rec.detach()
			s.Close()
			s.done = true
			s.chain.Derive(op).Failf("read", "no line within %s%s", d, s.received())
			return "", false
		}
	}
	line, err := s.endLine(op, res.line, res.err)
	switch {
	case err == nil:
		return line, true
	case s.failed:
		return "", false
	case line != "":
		// The last line of the body has no "\n".
		return line, true
	default:
		s.chain.Derive(op).Failf("read", "the stream ended before the next line%s", s.received())
		return "", false
	}
}

// received renders the bytes of the body that arrived so far, for a failure
// message. The result starts with "\n".
func (s *StreamResponse[R]) received() string {
	if len(s.resp.Body) == 0 {
		return "\nreceived: (nothing)"
	}
	return "\nreceived:\n" + string(s.resp.Body)
}

// ServerSentEvent is an event of a text/event-stream body.
type ServerSentEvent struct {
	// ID is the last event ID that the stream sent, from the id field of this
	// event or of an earlier event. If the stream sent no ID, ID is "".
	ID string
	// Type is the event field. If the event has no event field, Type is "".
	// The protocol gives such events the type "message".
	Type string
	// Data contains the data fields of the event, with "\n" between them.
	Data string
	// Retry is the time from the retry field. If the event has no retry field,
	// Retry is 0.
	Retry time.Duration
}

// Events returns an iterator over the server-sent events of the body as the
// events arrive. Each range starts with an empty last event ID, so after an
// earlier range, [ServerSentEvent.ID] is "" until a block has an id field. If
// Events cannot read the body, it fails the test.
func (s *StreamResponse[R]) Events() iter.Seq[ServerSentEvent] {
	return func(yield func(ServerSentEvent) bool) {
		s.resp.T.Helper()
		var p sseParser
		for {
			line, err := s.readLine("Events")
			if err != nil {
				return
			}
			if ev, ok := p.line(line); ok && !yield(ev) {
				return
			}
		}
	}
}

// sseParser keeps the fields of the current block of a server-sent event.
type sseParser struct {
	lastID  string
	ev      ServerSentEvent
	data    []string
	hasData bool
}

// line gives the next line of the stream to the parser. If the line completes
// an event, line returns the event and true.
func (p *sseParser) line(line string) (ServerSentEvent, bool) {
	if line == "" {
		return p.dispatch()
	}
	if strings.HasPrefix(line, ":") {
		return ServerSentEvent{}, false
	}
	field, value, _ := strings.Cut(line, ":")
	value = strings.TrimPrefix(value, " ")
	switch field {
	case "event":
		p.ev.Type = value
	case "data":
		p.data = append(p.data, value)
		p.hasData = true
	case "id":
		if !strings.ContainsRune(value, 0) {
			p.lastID = value
		}
	case "retry":
		if ms, err := strconv.Atoi(value); err == nil && ms >= 0 {
			p.ev.Retry = time.Duration(ms) * time.Millisecond
		}
	}
	return ServerSentEvent{}, false
}

// dispatch ends the current block. A block without a data field is not an
// event, but the parser keeps the id of that block, as the protocol defines.
func (p *sseParser) dispatch() (ServerSentEvent, bool) {
	ev, ok := p.ev, p.hasData
	if ok {
		ev.ID = p.lastID
		ev.Data = strings.Join(p.data, "\n")
	}
	clear(p.data)
	p.ev, p.data, p.hasData = ServerSentEvent{}, p.data[:0], false
	return ev, ok
}

// Close closes the body. You can call Close more than once. If the handler
// still writes the stream, Close cancels the request context of the handler,
// as a client that disconnects does.
func (s *StreamResponse[R]) Close() {
	if s.closed.Swap(true) {
		return
	}
	if err := s.src.Close(); err != nil {
		s.resp.T.Logf("httpenv: close response body: %s", err.Error())
	}
}

// Collect reads the rest of the body, closes the body, and binds the complete
// response into an R value. The first call runs the response interceptors and
// the [WithAfterRequest] hooks of the send, but only if the body is complete.
// If Collect cannot read the body, it fails the test and stops it.
func (s *StreamResponse[R]) Collect() R {
	s.resp.T.Helper()
	if !s.closed.Load() && !s.done {
		_, err := s.r.WriteTo(io.Discard)
		s.done = true
		if err != nil {
			s.chain.Derive("Collect").Failf("read", "%s", err.Error())
			s.resp.T.FailNow()
		}
	}
	complete := s.done && !s.failed
	s.Close()
	s.resp.setStreaming(false)
	if complete && s.finish != nil {
		finish := s.finish
		s.finish = nil
		finish(s.resp)
	}
	return bindResponseChain[R](s.resp, s.chain)
}

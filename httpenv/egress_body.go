// This file contains the body recorders of the egress. A recorder copies a
// body while a reader reads it, so a body streams through the egress and the
// call still has its bytes.

package httpenv

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
)

// recordedBody copies a response body while the application reads the body
// from its source. A reader from [recordedBody.observer] reads the copy from
// the start.
type recordedBody struct {
	// mu guards the copy. No goroutine holds mu while it reads from the source,
	// so a goroutine that reads the copy never waits on a stream.
	mu   sync.Mutex
	buf  bytes.Buffer
	done bool  // the source is at its end, or the source returned an error
	err  error // the error of the source, except io.EOF
	// readMu lets only 1 reader at a time read the source.
	readMu sync.Mutex
	// src is nil after close, so a recorded call does not keep the connection
	// state of the source until the end of the test. The mutex guards src.
	src io.ReadCloser
	// length is the length of the body, or -1 if it is not known.
	length int64
	// cut tells why the source closed before its end, or is cutNone. Then
	// the copy ends where the client hung up. The mutex guards cut.
	cut cutReason
	// changed closes when the copy grows or ends. A reader that waits for the
	// copy creates it. The mutex guards changed.
	changed chan struct{}
	// closed does not need the mutex. So a Close call from another goroutine
	// releases a goroutine that waits on the source.
	closed atomic.Bool
	// closeOnce closes the source once. A second call of close waits until
	// the source is closed.
	closeOnce sync.Once
	closeErr  error
	// appErr is the error for reads after cancellation: the source's read
	// error, or the context cause if the recorder hung up. The mutex guards it.
	appErr error
	// ctx is the context of the request, or nil. stopCtx ends its watch. The
	// mutex guards stopCtx, because the watch can close the body before
	// newResponseBody sets stopCtx.
	ctx     context.Context //nolint:containedctx // The end of the context ends the body.
	stopCtx func() bool
	// closedErr is the error of a read after Close. Its text depends on the
	// protocol, as with net/http.
	closedErr error
}

// cutReason tells why the source of a body closed before its end.
type cutReason uint8

const (
	cutNone    cutReason = iota
	cutClosed            // the application closed the body
	cutContext           // the context of the request ended
	cutError             // the source failed, for example after a reset
)

// newRecordedBody creates the recorder of a body with the given length, or -1
// for an unknown length.
func newRecordedBody(src io.ReadCloser, length int64) *recordedBody {
	b := &recordedBody{src: src, length: length}
	if length > 0 && length <= maxPresize {
		b.buf.Grow(int(length))
	}
	return b
}

// newResponseBody creates the recorder of a response body with the given
// length, or -1 for an unknown length. protoMajor is the major version of the
// protocol of the response. If the context of the request ends before the
// body, the client hangs up, as a real transport does.
func newResponseBody(ctx context.Context, src io.ReadCloser, length int64, protoMajor int) *recordedBody {
	b := newRecordedBody(src, length)
	b.closedErr = errReadOnClosedBody
	if protoMajor == 2 { //nolint:mnd // HTTP/2
		b.closedErr = errReadOnClosedHTTP2Body
	}
	if ctx.Done() != nil {
		b.ctx = ctx
		b.mu.Lock()
		b.stopCtx = context.AfterFunc(ctx, b.checkContext)
		b.mu.Unlock()
	}
	return b
}

// observer returns a new reader of a response body, from the start, for the
// test. The test watches the exchange from outside, so an observer never
// reads from the source. It waits until the application read the bytes, as
// a capture of the traffic shows only what reached the client.
func (b *recordedBody) observer() io.ReadCloser {
	return &recordedReader{b: b, observer: true}
}

// reader returns the reader of the body for the application.
func (b *recordedBody) reader() io.ReadCloser {
	return &recordedReader{b: b}
}

// readAt fills a byte slice from a position in the body. If the position is at
// the end of the copy, readAt reads from the source and appends the bytes to
// the copy. The position of a reader is never after the end of the copy, so
// the new bytes are always at that position.
func (b *recordedBody) readAt(p []byte, off int) (int, error) {
	// A source can return 0 bytes and no error for an empty slice at once.
	// Without this check, the loop below does not end.
	if len(p) == 0 {
		return 0, nil
	}
	for {
		if n, ok, err := b.readRecorded(p, off); ok {
			return n, err
		}
		b.readMu.Lock()
		// Another reader can read beyond the position while this reader waits
		// for readMu.
		if n, ok, err := b.readRecorded(p, off); ok {
			b.readMu.Unlock()
			return n, err
		}
		src := b.source()
		if src == nil {
			// close released the source after the check above. The next
			// check reads from the copy.
			b.readMu.Unlock()
			continue
		}
		n, err := src.Read(p)
		err = b.record(p[:n], err)
		b.readMu.Unlock()
		if n > 0 || err != nil {
			return n, err
		}
	}
}

// record appends the result of a read from the source to the copy and
// returns the error for the reader.
func (b *recordedBody) record(p []byte, err error) error {
	b.mu.Lock()
	b.buf.Write(p)
	if len(p) > 0 || err != nil {
		b.notifyLocked()
	}
	if err == nil {
		b.mu.Unlock()
		return nil
	}
	if !errors.Is(err, io.EOF) {
		err = b.failLocked(err)
	}
	b.done = true
	b.mu.Unlock()
	return err
}

// failLocked records the error of the source and returns the error for the
// reader. The caller holds the mutex.
func (b *recordedBody) failLocked(err error) error {
	if b.ctx != nil && b.ctx.Err() != nil {
		// A recorder-initiated Close can turn cancellation into a closed-body
		// error. If the transport reported cancellation itself, keep its error.
		if b.appErr != nil && !errors.Is(err, b.ctx.Err()) && !errors.Is(err, b.appErr) {
			err = b.appErr
		}
		b.appErr = err
	}
	b.err = err
	if b.cut != cutNone || b.wholeLocked() {
		return err
	}
	b.cut = cutError
	if b.appErr != nil {
		b.cut = cutContext
	}
	return err
}

// readRecorded reads only from the copy. If the reader must read from the
// source, ok is false.
func (b *recordedBody) readRecorded(p []byte, off int) (n int, ok bool, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if off < b.buf.Len() {
		return copy(p, b.buf.Bytes()[off:]), true, nil
	}
	if b.done {
		return 0, true, b.eof()
	}
	if b.closed.Load() {
		return 0, true, io.EOF
	}
	return 0, false, nil
}

// observeAt works as readAt for an observer. See [recordedBody.observer].
func (b *recordedBody) observeAt(p []byte, off int) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	settled := false
	for {
		b.checkContext()
		b.mu.Lock()
		switch {
		case off < b.buf.Len():
			n := copy(p, b.buf.Bytes()[off:])
			b.mu.Unlock()
			return n, nil
		case b.done:
			err := b.eof()
			b.mu.Unlock()
			return 0, err
		case b.closed.Load():
			b.mu.Unlock()
			if settled {
				return 0, io.EOF
			}
			// A read of the application that runs during close can still
			// give the application bytes. The observer sees them before
			// io.EOF.
			b.settle()
			settled = true
			continue
		}
		// The check above and the wait use 1 lock, so a byte that arrives
		// after the check ends the wait.
		changed := b.changedLocked()
		b.mu.Unlock()
		<-changed
	}
}

// awaitEnd waits until the body ended for the application.
func (b *recordedBody) awaitEnd() {
	for b.checkContext(); !b.finished(); b.checkContext() {
		b.wait()
	}
}

// wait waits until the body ends for the application. wait checks the end
// under the mutex, and readAt and close notify under the mutex, so an end
// after the check of the caller ends the wait at once.
func (b *recordedBody) wait() {
	b.mu.Lock()
	if b.done || b.closed.Load() {
		b.mu.Unlock()
		return
	}
	changed := b.changedLocked()
	b.mu.Unlock()
	<-changed
}

// changedLocked returns the channel that closes when the copy grows or ends.
// The caller holds the mutex.
func (b *recordedBody) changedLocked() chan struct{} {
	if b.changed == nil {
		b.changed = make(chan struct{})
	}
	return b.changed
}

// notifyLocked wakes the goroutines in wait. The caller holds the mutex.
func (b *recordedBody) notifyLocked() {
	if b.changed != nil {
		close(b.changed)
		b.changed = nil
	}
}

// checkContext hangs up if the context of the request ended. The watch of
// the context runs in its own goroutine, so each read checks the context
// too. The result then does not depend on the order of the goroutines.
func (b *recordedBody) checkContext() {
	if b.ctx != nil && b.ctx.Err() != nil {
		b.hangUp(context.Cause(b.ctx))
	}
}

// hangUp ends a response body before its end because the context of the
// request ended, as a real transport does.
func (b *recordedBody) hangUp(err error) {
	b.mu.Lock()
	if b.done || b.closed.Load() {
		b.mu.Unlock()
		return
	}
	if b.appErr != nil {
		b.mu.Unlock()
		return
	}
	b.appErr = err
	if !b.wholeLocked() {
		b.cut = cutContext
	}
	b.mu.Unlock()
	_ = b.close()
}

// contextError returns the error that the next read of the application gets
// after the end of the context of the request, or nil.
func (b *recordedBody) contextError() error {
	b.checkContext()
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.appErr
}

func (b *recordedBody) eof() error {
	if b.err != nil {
		return b.err
	}
	return io.EOF
}

func (b *recordedBody) source() io.ReadCloser {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.src
}

// close closes the source. A reader can still read the bytes that are in the
// copy. If another goroutine closes the source at the same time, close waits
// until the source is closed.
func (b *recordedBody) close() error {
	b.closed.Store(true)
	b.closeOnce.Do(func() {
		b.mu.Lock()
		if b.stopCtx != nil {
			b.stopCtx()
		}
		if !b.wholeLocked() && b.cut == cutNone {
			b.cut = cutClosed
		}
		b.notifyLocked()
		src := b.src
		b.mu.Unlock()
		b.closeErr = src.Close()
		b.mu.Lock()
		b.src = nil
		b.mu.Unlock()
	})
	return b.closeErr
}

// complete waits until the body ended for the application, closes the source,
// and returns a copy of the record that the caller owns. It never reads the
// body itself. See [recordedBody.observer].
func (b *recordedBody) complete() []byte {
	b.awaitEnd()
	_ = b.close()
	b.settle()
	return bytes.Clone(b.bytes())
}

// settle waits until a read from the source that still runs has put its bytes
// into the copy. Call settle after close, which ends such a read. close itself
// does not wait, as the close of a body by a real transport does not wait.
func (b *recordedBody) settle() {
	b.readMu.Lock()
	b.readMu.Unlock() //nolint:staticcheck // The empty critical section waits for the reader.
}

// bytes returns the record so far. The record only grows, so the bytes of the
// slice never change. The caller must not change them.
func (b *recordedBody) bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Bytes()
}

// wholeLocked reports whether the copy holds the whole body: the source
// ended, or the copy has the length of the body. A reader that got all bytes
// of a body of a known length can close it before it reads [io.EOF]. The
// caller holds the mutex.
func (b *recordedBody) wholeLocked() bool {
	return b.done || (b.length >= 0 && int64(b.buf.Len()) == b.length)
}

// cutBy tells why the source closed before its end. For cutError, err is
// the error of the source.
func (b *recordedBody) cutBy() (reason cutReason, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.cut, b.err
}

// finished reports whether the copy holds the full body: the source is at its
// end, or the application closed the body.
func (b *recordedBody) finished() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.done || b.closed.Load()
}

// duplexBody is the body of a 101 Switching Protocols response from a fake
// upstream. duplexBody records both directions of the connection into a
// transcript for [HTTPCall.Transcript].
type duplexBody struct {
	rw io.ReadWriteCloser
	tr transcript
}

func (d *duplexBody) Read(p []byte) (int, error) {
	n, err := d.rw.Read(p)
	d.tr.record("<<", p[:n])
	return n, err
}

func (d *duplexBody) Write(p []byte) (int, error) {
	n, err := d.rw.Write(p)
	d.tr.record(">>", p[:n])
	return n, err
}

func (d *duplexBody) Close() error { return d.rw.Close() }

// recordedReader is a reader of a [recordedBody] with its own position.
type recordedReader struct {
	b   *recordedBody
	off int
	// observer is true for a reader of [recordedBody.observer]. Else the
	// reader is the reader of the application.
	observer bool
	// closed is true after the application closed its reader.
	closed atomic.Bool
}

// The errors of a read after Close have the texts of net/http.
var (
	errReadOnClosedBody      = errors.New("http: read on closed response body")
	errReadOnClosedHTTP2Body = errors.New("http2: response body closed")
)

func (r *recordedReader) Read(p []byte) (int, error) {
	var n int
	var err error
	switch {
	case r.observer:
		n, err = r.b.observeAt(p, r.off)
	case r.closed.Load():
		return 0, r.b.closedErr
	case r.b.contextError() != nil:
		return 0, r.b.contextError()
	default:
		n, err = r.b.readAt(p, r.off)
	}
	r.off += n
	return n, err
}

// Close closes the body for the application. If the body did not end yet,
// Close closes the source, so the upstream sees the hang-up of the client:
// net/http closes the connection of HTTP/1.1 and resets the stream of HTTP/2.
// The copy keeps the bytes that the application read.
func (r *recordedReader) Close() error {
	if r.observer || r.closed.Swap(true) {
		return nil
	}
	r.b.checkContext()
	return r.b.close()
}

// sentBody is the record of the request body of an outbound request. It holds
// the body of the application as it was read, as a RoundTripper that logs
// around the client of the application sees it. Any layer can read the body:
// an egress rule, the transport to a fake upstream, or the egress fallback.
// The bodies from the GetBody of the application have the same bytes, so the
// record is the longest part of the body that a reader read from the start.
//
// The record is complete at EOF, or once RoundTrip has returned and all
// bodies have been closed or failed. The response has no bearing on it.
type sentBody struct {
	mu  sync.Mutex
	buf bytes.Buffer
	// pending counts bodies that have not ended and reads in progress. Close
	// may race with a Read that still has bytes to add to the record.
	pending  int
	returned bool
	complete bool
	// done closes when the record is complete.
	done chan struct{}
}

// newSentBody creates the record of a request body with the given length, or
// -1 for an unknown length.
func newSentBody(length int64) *sentBody {
	s := &sentBody{done: make(chan struct{})}
	if length > 0 && length <= maxPresize {
		s.buf.Grow(int(length))
	}
	return s
}

// layerRequest returns the copy of req that the layers of the egress get. Its
// body and the bodies of its GetBody go into the record. The request of the
// application stays as it is, as with a real transport.
func (s *sentBody) layerRequest(req *http.Request) *http.Request {
	r := req.WithContext(req.Context())
	r.Body = s.tee(req.Body)
	if getBody := req.GetBody; getBody != nil {
		r.GetBody = func() (io.ReadCloser, error) {
			body, err := getBody()
			if err != nil || body == nil || body == http.NoBody {
				return body, err
			}
			return s.tee(body), nil
		}
	}
	return r
}

// tee returns a body that copies what a reader reads from body into the
// record.
func (s *sentBody) tee(body io.ReadCloser) io.ReadCloser {
	s.mu.Lock()
	s.pending++
	s.mu.Unlock()
	return &teeBody{rc: body, s: s}
}

// roundTripReturned completes the record if no body is open.
func (s *sentBody) roundTripReturned() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.returned = true
	s.checkLocked(false)
}

func (s *sentBody) checkLocked(eof bool) {
	if !s.complete && (eof || (s.returned && s.pending == 0)) {
		s.complete = true
		close(s.done)
	}
}

// wait returns a copy of the full record that the caller owns. It blocks
// until the record is complete.
func (s *sentBody) wait() []byte {
	<-s.done
	s.mu.Lock()
	defer s.mu.Unlock()
	return bytes.Clone(s.buf.Bytes())
}

// soFar returns the record that the egress has now. The second result reports
// whether the record is complete. soFar never blocks. The record only grows,
// so the bytes of the slice never change. The caller must not change them.
func (s *sentBody) soFar() ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Bytes(), s.complete
}

// teeBody is a body of [sentBody.tee].
type teeBody struct {
	rc io.ReadCloser
	s  *sentBody
	// The mutex of s guards the fields below. pos is the number of bytes
	// that the reader read. ended is true after io.EOF, an error, or Close.
	pos   int
	ended bool
}

func (t *teeBody) Read(p []byte) (int, error) {
	s := t.s
	s.mu.Lock()
	s.pending++
	s.mu.Unlock()
	n, err := t.rc.Read(p)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pending--
	// The record stays as it is when it is complete. Before that, no reader
	// is beyond the end of the record.
	if !s.complete && t.pos+n > s.buf.Len() {
		s.buf.Write(p[s.buf.Len()-t.pos : n])
	}
	t.pos += n
	if err != nil {
		t.endLocked()
	}
	s.checkLocked(errors.Is(err, io.EOF))
	return n, err
}

func (t *teeBody) Close() error {
	err := t.rc.Close()
	t.s.mu.Lock()
	t.endLocked()
	t.s.checkLocked(false)
	t.s.mu.Unlock()
	return err
}

func (t *teeBody) endLocked() {
	if !t.ended {
		t.ended = true
		t.s.pending--
	}
}

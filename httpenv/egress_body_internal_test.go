package httpenv

import (
	"context"
	"errors"
	"io"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSentBody_Completes(t *testing.T) {
	for _, tc := range []struct {
		name string
		// run reads the bodies of s. app is the body of the application.
		run  func(s *sentBody, app io.ReadCloser)
		want string
		// complete tells whether the record is complete before the call
		// ends.
		complete bool
	}{
		{
			name: "a copy for a log, then the body",
			run: func(s *sentBody, app io.ReadCloser) {
				logged := s.tee(io.NopCloser(strings.NewReader("payload")))
				_, _ = io.ReadFull(logged, make([]byte, 3))
				_ = logged.Close()
				_, _ = io.ReadAll(app)
			},
			want: "payload", complete: true,
		},
		{
			name: "a retry with a copy after RoundTrip returned",
			run: func(s *sentBody, app io.ReadCloser) {
				_, _ = io.ReadFull(app, make([]byte, 3))
				_ = app.Close()
				retry := s.tee(io.NopCloser(strings.NewReader("payload")))
				s.roundTripReturned()
				_, _ = io.ReadAll(retry)
				_ = retry.Close()
			},
			want: "payload", complete: true,
		},
		{
			name: "a part, closed after RoundTrip returned",
			run: func(s *sentBody, app io.ReadCloser) {
				_, _ = io.ReadFull(app, make([]byte, 3))
				s.roundTripReturned()
				_ = app.Close()
			},
			want: "pay", complete: true,
		},
		{
			name: "a part of an open body",
			run: func(s *sentBody, app io.ReadCloser) {
				_, _ = io.ReadFull(app, make([]byte, 3))
				s.roundTripReturned()
			},
			want: "pay",
		},
		{
			name: "a body that no reader reads",
			run: func(s *sentBody, _ io.ReadCloser) {
				s.roundTripReturned()
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := &scriptedSource{size: 7}
			s := newSentBody(7)
			req, _ := http.NewRequest(http.MethodPost, "https://example.com", src)
			lr := s.layerRequest(req)
			tc.run(s, lr.Body)
			if _, complete := s.soFar(); complete != tc.complete {
				t.Errorf("complete = %v before the end of the call, want %v", complete, tc.complete)
			}
			_ = lr.Body.Close()
			s.roundTripReturned()
			if got := s.wait(); string(got) != tc.want {
				t.Errorf("record %q, want %q", got, tc.want)
			}
			if _, closed := src.state(); !closed {
				t.Error("the body of the application is open after the call")
			}
			if req.Body != src {
				t.Error("the request of the application changed")
			}
		})
	}
}

// scriptedSource is a body source that never blocks. Byte i of its data is
// "payload"[i % 7]. Each Read returns the next chunk size of the script. The
// source ends after size bytes with [io.EOF] or fail.
//
// A real source allows Close during Read, so the mutex guards the state.
type scriptedSource struct {
	size   int
	fail   error
	chunks []byte

	mu     sync.Mutex
	pos    int
	reads  int
	closed bool
}

func (s *scriptedSource) Read(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return 0, errors.New("read after close")
	}
	n := min(len(p), s.size-s.pos)
	if len(s.chunks) > 0 {
		n = min(n, int(s.chunks[s.reads%len(s.chunks)])%64+1)
	}
	s.reads++
	for i := range n {
		p[i] = sourceByte(s.pos + i)
	}
	s.pos += n
	if s.pos == s.size {
		if s.fail != nil {
			return n, s.fail
		}
		return n, io.EOF
	}
	return n, nil
}

func (s *scriptedSource) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	return nil
}

// state returns the position and whether the source is closed.
func (s *scriptedSource) state() (pos int, closed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pos, s.closed
}

func sourceByte(i int) byte { return "payload"[i%7] }

// The operations of FuzzSentBody. Each operation has 2 argument bytes a and
// b.
const (
	opCopy     = iota // the GetBody of the application makes a copy
	opRead            // b+1 bytes from body a
	opClose           // body a
	opReturned        // RoundTrip returns
	opCount
)

// FuzzSentBody runs a sequence of operations on the bodies of a record and
// checks after each operation:
//
//   - The record is a prefix of the data, as long as the longest read.
//   - The record does not change after it is complete.
//   - The record is complete after the read of a whole body, after the end
//     of each body once RoundTrip returned.
func FuzzSentBody(f *testing.F) {
	f.Add([]byte{20, 0, 7, opCopy, 0, 0, opRead, 1, 3, opClose, 1, 0, opRead, 0, 255})
	f.Add([]byte{20, 1, 3, opRead, 0, 3, opClose, 0, 0, opCopy, 0, 0, opReturned, 0, 0, opRead, 1, 255})
	f.Add([]byte{9, 0, 0, opRead, 0, 2, opReturned, 0, 0, opClose, 0, 0, opRead, 0, 9})
	f.Fuzz(func(t *testing.T, script []byte) {
		if len(script) < 3 {
			return
		}
		// The header: the size, the mode, and the length of the chunk script.
		fz := &sentFuzz{size: int(script[0]), fail: script[1]%2 == 1}
		rest := script[3:]
		nChunks := min(int(script[2])%8, len(rest))
		fz.chunks, rest = rest[:nChunks], rest[nChunks:]
		fz.run(t, rest)
	})
}

// sentFuzz is the state of 1 input of FuzzSentBody.
type sentFuzz struct {
	size   int
	fail   bool
	chunks []byte

	s       *sentBody
	srcs    []*scriptedSource
	bodies  []io.ReadCloser
	ended   []bool
	whole   bool
	final   []byte
	maxRead int
}

func (fz *sentFuzz) source() *scriptedSource {
	src := &scriptedSource{size: fz.size, chunks: fz.chunks}
	if fz.fail {
		src.fail = errors.New("source failed")
	}
	fz.srcs = append(fz.srcs, src)
	fz.ended = append(fz.ended, false)
	return src
}

func (fz *sentFuzz) run(t *testing.T, ops []byte) {
	t.Helper()
	fz.s = newSentBody(-1)
	req, _ := http.NewRequest(http.MethodPost, "https://example.com", fz.source())
	req.GetBody = func() (io.ReadCloser, error) { return fz.source(), nil }
	lr := fz.s.layerRequest(req)
	fz.bodies = append(fz.bodies, lr.Body)
	returned := false
	for ; len(ops) >= 3; ops = ops[3:] {
		a, n := int(ops[1]), int(ops[2])+1
		switch ops[0] % opCount {
		case opCopy:
			body, _ := lr.GetBody()
			fz.bodies = append(fz.bodies, body)
		case opRead:
			fz.read(t, a%len(fz.bodies), n)
		case opClose:
			i := a % len(fz.bodies)
			_ = fz.bodies[i].Close()
			fz.ended[i] = true
		case opReturned:
			returned = true
			fz.s.roundTripReturned()
		}
		fz.check(t, returned)
	}
	for i, body := range fz.bodies {
		_ = body.Close()
		fz.ended[i] = true
	}
	fz.s.roundTripReturned()
	fz.check(t, true)
	for i, src := range fz.srcs {
		if _, closed := src.state(); !closed {
			t.Errorf("source %d is open after the end of the call", i)
		}
	}
}

// read reads up to n bytes from body i and checks them.
func (fz *sentFuzz) read(t *testing.T, i, n int) {
	t.Helper()
	pos, _ := fz.srcs[i].state()
	buf := make([]byte, n)
	got, err := fz.bodies[i].Read(buf)
	for j := range got {
		if buf[j] != sourceByte(pos+j) {
			t.Fatalf("body %d byte %d is %q, want %q", i, pos+j, buf[j], sourceByte(pos+j))
		}
	}
	if fz.final == nil {
		fz.maxRead = max(fz.maxRead, pos+got)
	}
	if err != nil {
		fz.ended[i] = true
		if errors.Is(err, io.EOF) {
			fz.whole = true
		}
	}
}

// check checks the record after an operation.
func (fz *sentFuzz) check(t *testing.T, returned bool) {
	t.Helper()
	got, complete := fz.s.soFar()
	if fz.final != nil {
		if string(got) != string(fz.final) {
			t.Fatalf("the complete record changed from %q to %q", fz.final, got)
		}
		return
	}
	if len(got) != fz.maxRead {
		t.Fatalf("record has %d bytes, the longest read %d", len(got), fz.maxRead)
	}
	for j, c := range got {
		if c != sourceByte(j) {
			t.Fatalf("record byte %d is %q, want %q", j, c, sourceByte(j))
		}
	}
	allEnded := !slices.Contains(fz.ended, false)
	if (fz.whole || (returned && allEnded)) && !complete {
		t.Fatal("the record is not complete")
	}
	if complete {
		fz.final = slices.Clone(got)
		if fz.final == nil {
			fz.final = []byte{}
		}
	}
}

func TestResponseBody_CanceledContextHangsUp(t *testing.T) {
	// The watch of an ended context can close the body while
	// newResponseBody still runs. The race detector checks that.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for range 100 {
		b := newResponseBody(ctx, io.NopCloser(strings.NewReader("abc")), 3, 1)
		// Let the watch close the body, not the read below.
		for !b.closed.Load() {
			runtime.Gosched()
		}
		if _, err := b.reader().Read(make([]byte, 3)); !errors.Is(err, context.Canceled) {
			t.Fatalf("read error = %v, want %v", err, context.Canceled)
		}
	}
}

// cancelingReader returns the transport's cancellation error from an in-flight read.
type cancelingReader func()

func (cancel cancelingReader) Read([]byte) (int, error) {
	cancel()
	return 0, context.Canceled
}

func TestRecordedBody_PreservesSourceCancellation(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	src := cancelingReader(func() { cancel(errors.New("caller stopped")) })
	body := newResponseBody(ctx, io.NopCloser(src), -1, 2).reader()
	defer body.Close()
	for range 2 { // The in-flight read and the next read see the same error.
		if _, err := body.Read(make([]byte, 1)); !errors.Is(err, context.Canceled) {
			t.Fatalf("Read = %v, want the source's %v", err, context.Canceled)
		}
	}
}

// gatedSource gives 1 byte for each value on next. Its Close does not end a
// Read that runs, as a source can return the bytes it already had.
type gatedSource struct {
	next chan struct{}
}

func (s gatedSource) Read(p []byte) (int, error) {
	if _, ok := <-s.next; !ok {
		return 0, io.EOF
	}
	p[0] = 'x'
	return 1, nil
}

func (gatedSource) Close() error { return nil }

func TestRecordedBody_ObserverWakesForEachByte(t *testing.T) {
	// The application reads 1 byte at a time and the observer waits for each
	// byte. A byte that arrives between the check of the observer and its
	// wait must still wake it.
	src := gatedSource{next: make(chan struct{})}
	b := newResponseBody(t.Context(), src, -1, 1)
	app, obs := b.reader(), b.observer()
	defer app.Close()
	buf := make([]byte, 1)
	for i := range 100_000 {
		got := make(chan error, 1)
		go func() {
			_, err := io.ReadFull(obs, make([]byte, 1))
			got <- err
		}()
		go func() { src.next <- struct{}{} }()
		if _, err := app.Read(buf); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-got:
			if err != nil {
				t.Fatalf("observer read %d: %v", i, err)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("observer read %d still waits with the byte in the copy", i)
		}
	}
}

func TestRecordedBody_ObserverWaitsForReadDuringClose(t *testing.T) {
	// The application closes the body while its read from the source runs.
	// The read still gives the application a byte, so the observer must see
	// it before io.EOF.
	src := gatedSource{next: make(chan struct{})}
	b := newResponseBody(t.Context(), src, -1, 1)
	app := b.reader()
	read := make(chan int, 1)
	go func() {
		n, _ := app.Read(make([]byte, 1))
		read <- n
	}()
	// Wait until the read of the application holds the source.
	for b.readMu.TryLock() {
		b.readMu.Unlock()
		time.Sleep(time.Millisecond)
	}
	_ = b.close()
	time.AfterFunc(50*time.Millisecond, func() { src.next <- struct{}{} })
	got, _ := io.ReadAll(b.observer())
	if n := <-read; n != 1 {
		t.Fatalf("the application read %d bytes, want 1", n)
	}
	if string(got) != "x" {
		t.Errorf("observer read %q, want %q", got, "x")
	}
}

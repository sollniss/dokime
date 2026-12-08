package memnet //nolint:testpackage // The test checks the unexported deadline state of a connection.

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"runtime"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

func TestConn_BothEndsWriteBeforeRead(t *testing.T) {
	// Each direction has its own buffer, as with a socket.
	a, b := NewConnPair(Addr("client"), Addr("server"))
	msg := bytes.Repeat([]byte("x"), 10<<10)
	done := make(chan error, 2)
	go func() { _, err := a.Write(msg); done <- err }()
	go func() { _, err := b.Write(msg); done <- err }()
	for range 2 {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("a write without a read of the other end blocks")
		}
	}
	for _, c := range []*Conn{a, b} {
		got := make([]byte, len(msg))
		if _, err := io.ReadFull(c, got); err != nil || !bytes.Equal(got, msg) {
			t.Fatalf("read %d bytes, %v", len(got), err)
		}
	}
}

func TestConn_FullBufferBlocksWriteUntilDeadline(t *testing.T) {
	a, _ := NewConnPair(Addr("client"), Addr("server"))
	if err := a.SetWriteDeadline(time.Now().Add(50 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	n, err := a.Write(make([]byte, BufferSize+1))
	if !errors.Is(err, os.ErrDeadlineExceeded) || n != BufferSize {
		t.Fatalf("wrote %d bytes with %v, want %d bytes and a deadline error", n, err, BufferSize)
	}
}

func TestConn_CloseDeliversRestThenEOF(t *testing.T) {
	a, b := NewConnPair(Addr("client"), Addr("server"))
	if _, err := a.Write([]byte("last")); err != nil {
		t.Fatal(err)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(b)
	if err != nil || string(got) != "last" {
		t.Fatalf("read %q, %v; want the rest of the data, then io.EOF", got, err)
	}
	// As on TCP, the first write after the close of the other end returns no
	// error.
	// The reset that answers it fails the next write with EPIPE.
	if _, err = b.Write([]byte("x")); err != nil {
		t.Errorf("first write to a closed end: %v, want nil", err)
	}
	if _, err = b.Write([]byte("x")); !errors.Is(err, syscall.EPIPE) {
		t.Errorf("second write to a closed end: %v, want EPIPE", err)
	}
	if _, err = a.Read(make([]byte, 1)); !errors.Is(err, net.ErrClosed) {
		t.Errorf("read on the closed end: %v, want net.ErrClosed", err)
	}
}

func TestConn_CloseWithUnreadBytesFailsWaitingWrite(t *testing.T) {
	// A write that waits for room gets the reset of a Close with unread
	// bytes. It reports only the bytes that went into the buffer as written.
	// The loop gives the write many chances to wake during the Close.
	msg := make([]byte, 2*BufferSize)
	type result struct {
		n   int
		err error
	}
	for range 1000 {
		a, b := NewConnPair(Addr("client"), Addr("server"))
		done := make(chan result, 1)
		go func() {
			n, err := a.Write(msg)
			done <- result{n, err}
		}()
		for {
			a.out.mu.Lock()
			waiting := a.out.len() == BufferSize && a.out.changed != nil
			a.out.mu.Unlock()
			if waiting {
				break
			}
			runtime.Gosched()
		}
		_ = b.Close()
		if r := <-done; r.n != BufferSize || !errors.Is(r.err, syscall.ECONNRESET) {
			t.Fatalf("write: %d bytes, %v; want %d bytes and ECONNRESET", r.n, r.err, BufferSize)
		}
	}
}

func TestConn_ResetAfterEndOfStreamGivesEOFAndEPIPE(t *testing.T) {
	// b closes its writing side, and then closes with unread bytes. As on
	// Linux in the state CLOSE_WAIT, a reads io.EOF and its writes fail with
	// EPIPE.
	a, b := NewConnPair(Addr("client"), Addr("server"))
	if _, err := a.Write([]byte("request")); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Write([]byte("answer")); err != nil {
		t.Fatal(err)
	}
	if err := b.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(a)
	if err != nil || string(got) != "answer" {
		t.Fatalf("read %q, %v; want the answer, then io.EOF", got, err)
	}
	for i := range 2 {
		if _, err = a.Write([]byte("more")); !errors.Is(err, syscall.EPIPE) {
			t.Errorf("write %d: %v, want EPIPE", i+1, err)
		}
	}
	if _, err = a.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Errorf("read after the writes: %v, want io.EOF", err)
	}
}

func TestConn_CloseWriteRacingResetKeepsEOF(t *testing.T) {
	for _, tc := range []struct {
		name string
		stop func(writer, reader *Conn)
	}{
		{"writer reset", func(w, _ *Conn) { w.Reset() }},
		{"reader reset", func(_, r *Conn) { r.Reset() }},
		{"writer close with unread data", func(w, _ *Conn) { _ = w.Close() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for range 500 {
				checkCloseWriteRace(t, tc.stop)
			}
		})
	}
}

func checkCloseWriteRace(t *testing.T, stop func(writer, reader *Conn)) {
	t.Helper()
	writer, reader := NewConnPair(Addr("client"), Addr("server"))
	if _, err := reader.Write([]byte("unread")); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() { <-start; _ = writer.CloseWrite() })
	wg.Go(func() { <-start; stop(writer, reader) })
	close(start)

	// Either the FIN or the reset can win. Once the reader sees
	// the end, no later operation should report a fresh reset.
	var buf [1]byte
	_, first := reader.Read(buf[:])
	wg.Wait()
	if !errors.Is(first, io.EOF) && !errors.Is(first, syscall.ECONNRESET) {
		t.Fatalf("first read: %v, want EOF or ECONNRESET", first)
	}
	if _, err := reader.Read(buf[:]); !errors.Is(err, io.EOF) {
		t.Fatalf("read after %v: %v, want EOF", first, err)
	}
	if _, err := reader.Write(buf[:]); !errors.Is(err, syscall.EPIPE) {
		t.Fatalf("write after end: %v, want EPIPE", err)
	}
}

func TestConn_ZeroLengthReadAndWrite(t *testing.T) {
	// As on a net.TCPConn, a read of 0 bytes returns at once without an
	// error, also after a reset or with a past deadline. It keeps the report
	// of the reset for the next read.
	a, b := NewConnPair(Addr("client"), Addr("server"))
	if err := a.SetReadDeadline(time.Unix(1, 0)); err != nil {
		t.Fatal(err)
	}
	if n, err := a.Read(nil); n != 0 || err != nil {
		t.Errorf("read of 0 bytes with a past deadline: %d, %v; want 0, nil", n, err)
	}
	if err := a.SetReadDeadline(time.Time{}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Write([]byte("request")); err != nil {
		t.Fatal(err)
	}
	_ = b.Close()
	if n, err := a.Read(nil); n != 0 || err != nil {
		t.Errorf("read of 0 bytes after a reset: %d, %v; want 0, nil", n, err)
	}
	if _, err := a.Read(make([]byte, 1)); !errors.Is(err, syscall.ECONNRESET) {
		t.Errorf("read after the read of 0 bytes: %v, want ECONNRESET", err)
	}
	_ = a.Close()
	if _, err := a.Read(nil); !errors.Is(err, net.ErrClosed) {
		t.Errorf("read of 0 bytes after Close: %v, want net.ErrClosed", err)
	}

	// A write of 0 bytes to a closed end sends nothing. So the next write
	// still returns no error, and the reset that answers it fails the write
	// after.
	a, b = NewConnPair(Addr("client"), Addr("server"))
	_ = b.Close()
	if n, err := a.Write(nil); n != 0 || err != nil {
		t.Errorf("write of 0 bytes to a closed end: %d, %v; want 0, nil", n, err)
	}
	if n, err := a.Write([]byte("a")); n != 1 || err != nil {
		t.Errorf("first write to a closed end: %d, %v; want 1, nil", n, err)
	}
	if _, err := a.Write([]byte("a")); !errors.Is(err, syscall.EPIPE) {
		t.Errorf("second write to a closed end: %v, want EPIPE", err)
	}
}

func TestConn_MethodsAfterCloseFail(t *testing.T) {
	a, _ := NewConnPair(Addr("client"), Addr("server"))
	_ = a.Close()
	for name, set := range map[string]func(time.Time) error{
		"SetDeadline":      a.SetDeadline,
		"SetReadDeadline":  a.SetReadDeadline,
		"SetWriteDeadline": a.SetWriteDeadline,
	} {
		err := set(time.Now())
		if opErr, ok := errors.AsType[*net.OpError](err); !ok || opErr.Op != "set" || !errors.Is(err, net.ErrClosed) {
			t.Errorf("%s after Close: %v, want an OpError of set with net.ErrClosed", name, err)
		}
	}
	l := NewListener(Addr("server"))
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	err := l.Close()
	if opErr, ok := errors.AsType[*net.OpError](err); !ok || opErr.Op != "close" || !errors.Is(err, net.ErrClosed) {
		t.Errorf("second Close of a listener: %v, want an OpError of close with net.ErrClosed", err)
	}
}

func TestConn_PastDeadlineStopsRead(t *testing.T) {
	// http.Server uses a past deadline to stop the read of a connection.
	synctest.Test(t, func(t *testing.T) {
		a, _ := NewConnPair(Addr("client"), Addr("server"))
		done := make(chan error, 1)
		go func() { _, err := a.Read(make([]byte, 1)); done <- err }()
		// The read waits for bytes.
		synctest.Wait()
		select {
		case err := <-done:
			t.Fatalf("read returned %v before the deadline", err)
		default:
		}
		if err := a.SetReadDeadline(time.Unix(1, 0)); err != nil {
			t.Fatal(err)
		}
		if err := <-done; !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("read: %v, want a deadline error", err)
		}
		// The zero time removes the deadline again.
		if err := a.SetReadDeadline(time.Time{}); err != nil {
			t.Fatal(err)
		}
		if isClosedChan(a.readDeadline.wait()) {
			t.Error("the deadline is still active after it was removed")
		}
	})
}

func TestListener_DialReachesAcceptUntilClose(t *testing.T) {
	l := NewListener(Addr("server"))
	accepted := make(chan net.Conn, 2)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				close(accepted)
				return
			}
			accepted <- c
		}
	}()
	ctx := t.Context()
	c1, err := l.Dial(ctx, "tcp", "a:1")
	if err != nil {
		t.Fatal(err)
	}
	c2, err := l.Dial(ctx, "tcp", "b:2")
	if err != nil {
		t.Fatal(err)
	}
	s1, s2 := <-accepted, <-accepted
	if c1.LocalAddr().String() == c2.LocalAddr().String() {
		t.Errorf("2 client ends share the address %s", c1.LocalAddr())
	}
	for i, pair := range [][2]net.Conn{{c1, s1}, {c2, s2}} {
		c, s := pair[0], pair[1]
		if s.RemoteAddr().String() != c.LocalAddr().String() || s.LocalAddr() != l.Addr() {
			t.Errorf("server end %d has addresses %s -> %s", i+1, s.LocalAddr(), s.RemoteAddr())
		}
	}
	if err = l.Close(); err != nil {
		t.Fatal(err)
	}
	if _, ok := <-accepted; ok {
		t.Error("Accept returned a connection after Close")
	}
	if _, err = l.Dial(ctx, "tcp", "c:3"); !errors.Is(err, syscall.ECONNREFUSED) {
		t.Errorf("Dial after Close: %v, want ECONNREFUSED", err)
	}
}

func TestListener_CloseResetsBacklog(t *testing.T) {
	l := NewListener(Addr("server"))
	c, err := l.Dial(t.Context(), "tcp", "a:1")
	if err != nil {
		t.Fatal(err)
	}
	if err = l.Close(); err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadDeadline(time.Now().Add(time.Second))
	if _, err = c.Read(make([]byte, 1)); !errors.Is(err, syscall.ECONNRESET) {
		t.Errorf("read of a connection in the backlog of a closed listener: %v, want ECONNRESET", err)
	}
}

func TestListener_FullBacklogHoldsDialUntilAccept(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := NewListener(Addr("server"))
		defer l.Close()
		clients := fillBacklog(t, l)
		dialed := make(chan net.Conn)
		go func() {
			c, err := l.Dial(t.Context(), "tcp", "a:1")
			if err != nil {
				t.Error(err)
			}
			dialed <- c
		}()
		synctest.Wait()
		select {
		case <-dialed:
			t.Fatal("a dial to a full backlog completed without Accept")
		default:
		}
		// Accept takes the connections in the order of the dials, and the
		// first Accept frees space for the dial that waits.
		for i := range Backlog + 1 {
			s, err := l.Accept()
			if err != nil {
				t.Fatal(err)
			}
			if i == 0 {
				clients = append(clients, <-dialed)
			}
			if got, want := s.RemoteAddr().String(), clients[i].LocalAddr().String(); got != want {
				t.Fatalf("Accept %d returned the connection of %s, want %s", i+1, got, want)
			}
		}
	})
}

func TestListener_CloseRefusesDialThatWaitsForRoom(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := NewListener(Addr("server"))
		fillBacklog(t, l)
		refused := make(chan error)
		go func() {
			_, err := l.Dial(t.Context(), "tcp", "a:1")
			refused <- err
		}()
		synctest.Wait()
		_ = l.Close()
		if err := <-refused; !errors.Is(err, syscall.ECONNREFUSED) {
			t.Errorf("waiting dial after Close: %v, want ECONNREFUSED", err)
		}
	})
}

// fillBacklog dials until the next dial of l waits for Accept. It returns the
// client ends.
func fillBacklog(t *testing.T, l *Listener) []net.Conn {
	t.Helper()
	clients := make([]net.Conn, 0, Backlog+1)
	for range Backlog {
		c, err := l.Dial(t.Context(), "tcp", "a:1")
		if err != nil {
			t.Fatal(err)
		}
		clients = append(clients, c)
	}
	return clients
}

func TestListener_BacklogStaysSmallWhileAcceptKeepsUp(t *testing.T) {
	// Accept is always 1 connection behind the dials, so 1 connection always
	// waits for Accept.
	l := NewListener(Addr("server"))
	defer l.Close()
	if _, err := l.Dial(t.Context(), "tcp", "a:1"); err != nil {
		t.Fatal(err)
	}
	for range 10000 {
		if _, err := l.Dial(t.Context(), "tcp", "a:1"); err != nil {
			t.Fatal(err)
		}
		if _, err := l.Accept(); err != nil {
			t.Fatal(err)
		}
	}
	l.mu.Lock()
	size := cap(l.backlog)
	l.mu.Unlock()
	if size > 8 {
		t.Errorf("the backlog has room for %d connections, want at most 8", size)
	}
}

func TestListener_DialDuringCloseIsNotStranded(t *testing.T) {
	for range 50 {
		l := NewListener(Addr("server"))
		// The hook runs after the dial checked the listener and before the
		// dial adds the connection for Accept.
		l.SetDialHook(func(*Conn, *Conn) error { return l.Close() })
		c, err := l.Dial(t.Context(), "tcp", "a:1")
		if errors.Is(err, syscall.ECONNREFUSED) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		_ = c.SetReadDeadline(time.Now().Add(time.Second))
		if _, err = c.Read(make([]byte, 1)); !errors.Is(err, syscall.ECONNRESET) {
			t.Fatalf("read of a connection that a dial added during Close: %v, want ECONNRESET", err)
		}
	}
}

func TestListener_AcceptAfterCloseFails(t *testing.T) {
	for range 20 {
		for _, err := range acceptDuringDials(t, 20) {
			if !errors.Is(err, net.ErrClosed) {
				t.Fatalf("Accept after Close: %v, want net.ErrClosed", err)
			}
		}
	}
}

// acceptDuringDials holds n dials in the dial hook, closes the listener, and
// then runs n Accept calls while the dials go on. It returns the errors of
// the Accept calls.
func acceptDuringDials(t *testing.T, n int) []error {
	t.Helper()
	l := NewListener(Addr("server"))
	inHook, release := make(chan struct{}, n), make(chan struct{})
	l.SetDialHook(func(*Conn, *Conn) error {
		inHook <- struct{}{}
		<-release
		return nil
	})
	var dials sync.WaitGroup
	defer dials.Wait()
	for range n {
		dials.Go(func() {
			if c, err := l.Dial(t.Context(), "tcp", "a:1"); err == nil {
				_ = c.Close()
			}
		})
	}
	for range n {
		<-inHook
	}
	if err := l.Close(); err != nil {
		t.Error(err)
	}
	close(release)
	accepted := make(chan error, n)
	for range n {
		go func() {
			c, err := l.Accept()
			if c != nil {
				_ = c.Close()
			}
			accepted <- err
		}()
	}
	errs := make([]error, n)
	for i := range errs {
		errs[i] = <-accepted
	}
	return errs
}

func TestListener_DialHookRejectsDial(t *testing.T) {
	ln := NewListener(Addr("server"))
	defer ln.Close()
	ln.SetDialHook(func(_, _ *Conn) error { return ErrRefused })
	ctx := t.Context()
	_, err := ln.Dial(ctx, "tcp", "api.example:443")
	if !errors.Is(err, syscall.ECONNREFUSED) {
		t.Fatalf("err = %v, want ECONNREFUSED", err)
	}
	if want := "dial tcp api.example:443: connect: connection refused"; err.Error() != want {
		t.Errorf("error text %q, want %q", err, want)
	}

	other := errors.New("other")
	ln.SetDialHook(func(_, _ *Conn) error { return other })
	if _, err = ln.Dial(ctx, "tcp", "x"); !errors.Is(err, other) {
		t.Errorf("err = %v, want the error of the hook", err)
	}

	ln.SetDialHook(nil)
	accepted := make(chan error, 1)
	go func() {
		c, acceptErr := ln.Accept()
		if acceptErr == nil {
			_ = c.Close()
		}
		accepted <- acceptErr
	}()
	c, err := ln.Dial(ctx, "tcp", "x")
	if err != nil {
		t.Fatalf("dial without hook: %v", err)
	}
	_ = c.Close()
	if err = <-accepted; err != nil {
		t.Error(err)
	}
}

func TestListener_DialCanceledInHook(t *testing.T) {
	l := NewListener(Addr("server"))
	defer l.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var client, server *Conn
	l.SetDialHook(func(c, s *Conn) error {
		client, server = c, s
		cancel()
		return nil
	})
	if c, err := l.Dial(ctx, "tcp", "x"); c != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("dial = %v, %v; want nil, context.Canceled", c, err)
	}
	if len(l.backlog)-l.head != 0 {
		t.Fatal("canceled dial left a connection in the backlog")
	}
	for _, end := range []*Conn{client, server} {
		if _, err := end.Read(nil); !errors.Is(err, net.ErrClosed) {
			t.Errorf("hook connection after cancellation: %v, want net.ErrClosed", err)
		}
	}
}

func TestListener_DialCanceledWhileBacklogFull(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := NewListener(Addr("server"))
		defer l.Close()
		fillBacklog(t, l)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() {
			_, err := l.Dial(ctx, "tcp", "x")
			done <- err
		}()
		synctest.Wait()
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("dial = %v, want context.Canceled", err)
		}
		if got := len(l.backlog) - l.head; got != Backlog {
			t.Fatalf("backlog has %d connections, want %d", got, Backlog)
		}
	})
}

func TestListener_DialWithCanceledContext(t *testing.T) {
	// A dial with a canceled context fails, as with net.Dialer. The result does
	// not depend on an Accept that waits for the dial.
	l := NewListener(Addr("server"))
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	ok := 0
	for range 2000 {
		if c, err := l.Dial(ctx, "tcp", "x"); err == nil {
			ok++
			c.Close()
		}
	}
	if ok > 0 {
		t.Fatalf("%d of 2000 dials with a canceled context succeeded, want 0", ok)
	}
}

package memnet_test

import (
	"errors"
	"io"
	"os"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sollniss/dokime/internal/memnet"
)

// shaperFunc adapts a function to the Shaper interface.
type shaperFunc func(now time.Time, off int64, n int, arr []memnet.Arrival) ([]memnet.Arrival, int, memnet.Cut)

func (f shaperFunc) Shape(
	now time.Time,
	off int64,
	p []byte,
	arr []memnet.Arrival,
) ([]memnet.Arrival, int, memnet.Cut) {
	return f(now, off, len(p), arr)
}

// delayAll delays every byte by d.
func delayAll(d time.Duration) memnet.Shaper {
	return shaperFunc(func(now time.Time, off int64, n int, arr []memnet.Arrival) ([]memnet.Arrival, int, memnet.Cut) {
		return append(arr, memnet.Arrival{End: off + int64(n), At: now.Add(d)}), n, memnet.NoCut
	})
}

func TestShaper_DelaysArrival(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, b := memnet.NewConnPair(memnet.Addr("client"), memnet.Addr("server"))
		a.SetShaper(delayAll(50 * time.Millisecond))
		start := time.Now()
		if _, err := a.Write([]byte("hello")); err != nil {
			t.Fatal(err)
		}
		got := make([]byte, 5)
		if _, err := io.ReadFull(b, got); err != nil || string(got) != "hello" {
			t.Fatalf("read %q, %v", got, err)
		}
		if d := time.Since(start); d != 50*time.Millisecond {
			t.Errorf("the bytes arrived after %v, want 50ms", d)
		}
		// The other direction has no shaper.
		start = time.Now()
		if _, err := b.Write([]byte("x")); err != nil {
			t.Fatal(err)
		}
		if _, err := a.Read(got); err != nil || time.Since(start) != 0 {
			t.Errorf("the direction without a shaper waited %v, %v", time.Since(start), err)
		}
	})
}

func TestShaper_DeliversInParts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, b := memnet.NewConnPair(memnet.Addr("client"), memnet.Addr("server"))
		// The first 3 bytes arrive after 10ms, the rest after 30ms.
		a.SetShaper(
			shaperFunc(func(now time.Time, off int64, n int, arr []memnet.Arrival) ([]memnet.Arrival, int, memnet.Cut) {
				return append(arr,
					memnet.Arrival{End: off + 3, At: now.Add(10 * time.Millisecond)},
					memnet.Arrival{End: off + int64(n), At: now.Add(30 * time.Millisecond)},
				), n, memnet.NoCut
			}),
		)
		start := time.Now()
		if _, err := a.Write([]byte("abcdef")); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 10)
		n, err := b.Read(buf)
		if err != nil || string(buf[:n]) != "abc" || time.Since(start) != 10*time.Millisecond {
			t.Fatalf("first read %q, %v after %v", buf[:n], err, time.Since(start))
		}
		n, err = b.Read(buf)
		if err != nil || string(buf[:n]) != "def" || time.Since(start) != 30*time.Millisecond {
			t.Fatalf("second read %q, %v after %v", buf[:n], err, time.Since(start))
		}
	})
}

func TestShaper_ZeroArrivalTimeNeverDelivers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, b := memnet.NewConnPair(memnet.Addr("client"), memnet.Addr("server"))
		a.SetShaper(
			shaperFunc(func(_ time.Time, off int64, n int, arr []memnet.Arrival) ([]memnet.Arrival, int, memnet.Cut) {
				return append(arr, memnet.Arrival{End: off + int64(n)}), n, memnet.NoCut
			}),
		)
		if _, err := a.Write([]byte("lost")); err != nil {
			t.Fatal(err)
		}
		_ = a.Close() // The end of the stream does not arrive either.
		_ = b.SetReadDeadline(time.Now().Add(time.Second))
		if _, err := b.Read(make([]byte, 4)); !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Errorf("err = %v, want the deadline", err)
		}
	})
}

func TestShaper_CutEOFEndsAfterKeptBytes(t *testing.T) {
	a, b := memnet.NewConnPair(memnet.Addr("client"), memnet.Addr("server"))
	a.SetShaper(
		shaperFunc(func(now time.Time, off int64, _ int, arr []memnet.Arrival) ([]memnet.Arrival, int, memnet.Cut) {
			return append(arr, memnet.Arrival{End: off + 2, At: now}), 2, memnet.CutEOF
		}),
	)
	if n, err := a.Write([]byte("abcd")); err != nil || n != 4 {
		t.Fatalf("write: %d, %v (the lost bytes count as written)", n, err)
	}
	if n, err := a.Write([]byte("more")); err != nil || n != 4 {
		t.Fatalf("write after the end: %d, %v", n, err)
	}
	got, err := io.ReadAll(b)
	if err != nil || string(got) != "ab" {
		t.Errorf("read %q, %v, want only the kept bytes and io.EOF", got, err)
	}
}

func TestConn_ResetFailsBothEnds(t *testing.T) {
	a, b := memnet.NewConnPair(memnet.Addr("client"), memnet.Addr("server"))
	if _, err := a.Write([]byte("kept")); err != nil {
		t.Fatal(err)
	}
	a.Reset()
	// As on Linux, the bytes that arrived before the reset stay readable.
	if got, err := b.Read(make([]byte, 4)); err != nil || got != 4 {
		t.Fatalf("read of the arrived bytes: %d, %v, want 4 bytes", got, err)
	}
	// Linux reports the reset once. Then a read gets io.EOF and a write
	// gets EPIPE.
	_, err := b.Read(make([]byte, 1))
	if want := "read tcp server->client: read: connection reset by peer"; err == nil || err.Error() != want {
		t.Errorf("error text %q, want %q", err, want)
	}
	if _, err = b.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Errorf("second read: %v, want io.EOF", err)
	}
	if _, err = b.Write([]byte("x")); !errors.Is(err, syscall.EPIPE) {
		t.Errorf("write after the reported reset: %v, want EPIPE", err)
	}
	if _, err = a.Write([]byte("x")); !errors.Is(err, syscall.ECONNRESET) {
		t.Errorf("first write of the other end: %v, want ECONNRESET", err)
	}
}

func TestConn_ResetWakesWaitingRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, b := memnet.NewConnPair(memnet.Addr("client"), memnet.Addr("server"))
		done := make(chan error)
		go func() {
			_, err := b.Read(make([]byte, 1))
			done <- err
		}()
		synctest.Wait()
		a.Reset()
		if err := <-done; !errors.Is(err, syscall.ECONNRESET) {
			t.Errorf("err = %v, want ECONNRESET", err)
		}
	})
}

func TestShaper_CutHoldKeepsEndOfStream(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, b := memnet.NewConnPair(memnet.Addr("client"), memnet.Addr("server"))
		a.SetShaper(
			shaperFunc(func(_ time.Time, _ int64, _ int, arr []memnet.Arrival) ([]memnet.Arrival, int, memnet.Cut) {
				return arr, 0, memnet.CutHold
			}),
		)
		if _, err := a.Write([]byte("lost")); err != nil {
			t.Fatal(err)
		}
		// The close of the writer does not overtake the reset on the way.
		_ = a.Close()
		time.AfterFunc(10*time.Millisecond, a.Reset)
		start := time.Now()
		_, err := b.Read(make([]byte, 4))
		if !errors.Is(err, syscall.ECONNRESET) || time.Since(start) != 10*time.Millisecond {
			t.Errorf("read: %v after %v, want ECONNRESET after 10ms", err, time.Since(start))
		}
	})
}

func TestShaper_CloseBeforeArrivalSendsEndOfStream(t *testing.T) {
	// b closes while the bytes of a are on the way. b got no unread bytes,
	// so it closes its end with an end of stream, not with a reset. The
	// bytes on the way then reach the closed end, which answers with a
	// reset, so the next write of a fails with EPIPE.
	synctest.Test(t, func(t *testing.T) {
		a, b := memnet.NewConnPair(memnet.Addr("client"), memnet.Addr("server"))
		a.SetShaper(delayAll(50 * time.Millisecond))
		if _, err := a.Write([]byte("late")); err != nil {
			t.Fatal(err)
		}
		if _, err := b.Write([]byte("bye")); err != nil {
			t.Fatal(err)
		}
		if err := b.Close(); err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(a)
		if err != nil || string(got) != "bye" {
			t.Errorf("read %q, %v; want the bytes of b, then io.EOF", got, err)
		}
		if _, err = a.Write([]byte("x")); !errors.Is(err, syscall.EPIPE) {
			t.Errorf("write after the close: %v, want EPIPE", err)
		}
	})
}

func TestShaper_CloseAfterArrivalResets(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, b := memnet.NewConnPair(memnet.Addr("client"), memnet.Addr("server"))
		a.SetShaper(delayAll(50 * time.Millisecond))
		if _, err := a.Write([]byte("request")); err != nil {
			t.Fatal(err)
		}
		time.Sleep(50 * time.Millisecond)
		if err := b.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := a.Read(make([]byte, 1)); !errors.Is(err, syscall.ECONNRESET) {
			t.Errorf("read after the close: %v, want ECONNRESET", err)
		}
	})
}

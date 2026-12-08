package parity_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"syscall"
	"testing"
	"time"

	"github.com/sollniss/dokime/ext"
	"github.com/sollniss/dokime/httpenv"
)

// listenFunc opens a listener and returns it with a dial function that
// reaches it, as the application dials.
type listenFunc func(t *testing.T) (net.Listener, func(ctx context.Context) (net.Conn, error))

// realListen listens on loopback TCP.
func realListen(t *testing.T) (net.Listener, func(ctx context.Context) (net.Conn, error)) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	addr := ln.Addr().String()
	return ln, func(ctx context.Context) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", addr)
	}
}

// dokimeListen returns a listenFunc on the network of the session, as a fake
// upstream listens and the application dials it.
func dokimeListen(s *httpenv.Session) listenFunc {
	return func(t *testing.T) (net.Listener, func(ctx context.Context) (net.Conn, error)) {
		t.Helper()
		nw := ext.NetworkFor(s)
		ep, err := nw.Listen("parity", "parity.test:7000")
		if err != nil {
			t.Fatal(err)
		}
		return ep, func(ctx context.Context) (net.Conn, error) {
			return nw.DialContext(ctx, "tcp", "parity.test:7000")
		}
	}
}

// connect opens a connection and returns both ends.
func connect(t *testing.T, listen listenFunc) (client, server net.Conn) {
	t.Helper()
	ln, dial := listen(t)
	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			close(accepted)
			return
		}
		accepted <- c
	}()
	client, err := dial(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	server, ok := <-accepted
	if !ok {
		t.Fatal("accept failed")
	}
	return client, server
}

// settle waits until the segments of a loopback connection arrived, for
// example the FIN or the RST of the other end.
func settle() { time.Sleep(50 * time.Millisecond) }

// closeAll closes the connections and ignores the errors.
func closeAll(conns ...net.Conn) {
	for _, c := range conns {
		_ = c.Close()
	}
}

// netScenarios run on a connection or a listener. Each one is a behavior of
// TCP that an application can observe.
//
//nolint:gochecknoglobals // A table of scenarios for 1 test.
var netScenarios = []struct {
	name  string
	known divergence
	run   func(t *testing.T, listen listenFunc) observation
}{
	{name: "read and write after own close", run: func(t *testing.T, listen listenFunc) observation {
		var o observation
		c, s := connect(t, listen)
		defer closeAll(s)
		o.addErr("close", c.Close())
		_, err := c.Read(make([]byte, 1))
		o.addErr("read", err)
		_, err = c.Write([]byte("x"))
		o.addErr("write", err)
		o.addErr("second close", c.Close())
		return o
	}},
	{name: "read deadline", run: func(t *testing.T, listen listenFunc) observation {
		var o observation
		c, s := connect(t, listen)
		defer closeAll(c, s)
		_ = c.SetReadDeadline(time.Now().Add(20 * time.Millisecond))
		_, err := c.Read(make([]byte, 1))
		o.addErr("read", err)
		return o
	}},
	{name: "peer writes and closes", run: func(t *testing.T, listen listenFunc) observation {
		var o observation
		c, s := connect(t, listen)
		defer closeAll(c)
		_, _ = s.Write([]byte("bye"))
		o.addErr("peer close", s.Close())
		got, err := io.ReadAll(c)
		o.add("read", string(got))
		o.addErr("read end", err)
		return o
	}},
	{name: "write after peer close", run: func(t *testing.T, listen listenFunc) observation {
		var o observation
		c, s := connect(t, listen)
		defer closeAll(c)
		_ = s.Close()
		settle()
		_, err := c.Write([]byte("first"))
		o.addErr("first write", err)
		settle()
		_, err = c.Write([]byte("second"))
		o.addErr("second write", err)
		return o
	}},
	{name: "peer closes with unread data", run: func(t *testing.T, listen listenFunc) observation {
		var o observation
		c, s := connect(t, listen)
		defer closeAll(c)
		_, _ = c.Write([]byte("request"))
		settle()
		_, _ = s.Write([]byte("answer"))
		settle()
		// The peer closes without a read of the request.
		_ = s.Close()
		settle()
		got, err := io.ReadAll(c)
		o.add("read", string(got))
		o.addErr("read end", err)
		_, err = c.Write([]byte("more"))
		o.addErr("write", err)
		return o
	}},
	{name: "peer resets during a large write", run: func(t *testing.T, listen listenFunc) observation {
		var o observation
		c, s := connect(t, listen)
		defer closeAll(c, s)
		// Write more than the connection can buffer.
		msg := make([]byte, 64<<20)
		type result struct {
			n   int
			err error
		}
		done := make(chan result, 1)
		go func() {
			n, err := c.Write(msg)
			done <- result{n, err}
		}()
		// Receiving one byte proves the write has started. Leave the rest unread.
		if _, err := io.ReadFull(s, make([]byte, 1)); err != nil {
			t.Fatal(err)
		}
		_ = s.Close()
		r := <-done
		o.add("write is partial", r.n > 0 && r.n < len(msg))
		// The exact errno can depend on when the writer learns of the close.
		o.add("write failed on peer close", errors.Is(r.err, syscall.ECONNRESET) || errors.Is(r.err, syscall.EPIPE))
		return o
	}},
	{name: "peer resets after its half close", run: func(t *testing.T, listen listenFunc) observation {
		var o observation
		c, s := connect(t, listen)
		defer closeAll(c)
		cw, ok := s.(interface{ CloseWrite() error })
		o.add("has CloseWrite", ok)
		if !ok {
			return o
		}
		_, _ = c.Write([]byte("request"))
		_, _ = s.Write([]byte("answer"))
		o.addErr("peer close write", cw.CloseWrite())
		settle()
		// The peer closes without a read of the request.
		_ = s.Close()
		settle()
		got, err := io.ReadAll(c)
		o.add("read", string(got))
		o.addErr("read end", err)
		_, err = c.Read(make([]byte, 1))
		o.addErr("read after end", err)
		_, err = c.Write([]byte("more"))
		o.addErr("write", err)
		_, err = c.Write([]byte("more"))
		o.addErr("second write", err)
		return o
	}},
	{name: "zero-length write after peer close", run: func(t *testing.T, listen listenFunc) observation {
		var o observation
		c, s := connect(t, listen)
		defer closeAll(c)
		_ = s.Close()
		settle()
		n, err := c.Write(nil)
		o.add("empty write", n)
		o.addErr("empty write", err)
		settle()
		n, err = c.Write([]byte("a"))
		o.add("first write", n)
		o.addErr("first write", err)
		settle()
		_, err = c.Write(nil)
		o.addErr("empty write after reset", err)
		_, err = c.Write([]byte("b"))
		o.addErr("second write", err)
		return o
	}},
	{name: "zero-length write after reset", run: func(t *testing.T, listen listenFunc) observation {
		var o observation
		c, s := connect(t, listen)
		defer closeAll(c)
		_ = c.SetWriteDeadline(time.Unix(1, 0))
		_, err := c.Write(nil)
		o.addErr("past deadline", err)
		_ = c.SetWriteDeadline(time.Time{})
		// The peer resets the connection: it closes with unread data.
		_, _ = c.Write([]byte("request"))
		settle()
		_ = s.Close()
		settle()
		_, err = c.Write(nil)
		o.addErr("empty write", err)
		_, err = c.Read(make([]byte, 1))
		o.addErr("read", err)
		_, err = c.Write(nil)
		o.addErr("second empty write", err)
		return o
	}},
	{name: "zero-length read", run: func(t *testing.T, listen listenFunc) observation {
		var o observation
		c, s := connect(t, listen)
		_, err := c.Read(nil)
		o.addErr("without data", err)
		_ = c.SetReadDeadline(time.Unix(1, 0))
		_, err = c.Read(nil)
		o.addErr("past deadline", err)
		_ = c.SetReadDeadline(time.Time{})
		// The peer resets the connection: it closes with unread data.
		_, _ = c.Write([]byte("request"))
		settle()
		_ = s.Close()
		settle()
		_, err = c.Read(nil)
		o.addErr("after reset", err)
		_, err = c.Read(make([]byte, 1))
		o.addErr("read after reset", err)
		_, err = c.Read(nil)
		o.addErr("after reported reset", err)
		o.addErr("close", c.Close())
		_, err = c.Read(nil)
		o.addErr("after own close", err)
		return o
	}},
	{name: "zero-length read after end of stream", run: func(t *testing.T, listen listenFunc) observation {
		var o observation
		c, s := connect(t, listen)
		defer closeAll(c)
		_ = s.Close()
		settle()
		_, err := c.Read(nil)
		o.addErr("before end", err)
		_, err = c.Read(make([]byte, 1))
		o.addErr("read", err)
		_, err = c.Read(nil)
		o.addErr("after end", err)
		return o
	}},
	{name: "deadlines after close", run: func(t *testing.T, listen listenFunc) observation {
		var o observation
		c, s := connect(t, listen)
		defer closeAll(s)
		_ = c.Close()
		o.addErr("set deadline", c.SetDeadline(time.Now()))
		o.addErr("set read deadline", c.SetReadDeadline(time.Now()))
		o.addErr("set write deadline", c.SetWriteDeadline(time.Now()))
		return o
	}},
	{name: "half close", run: func(t *testing.T, listen listenFunc) observation {
		var o observation
		c, s := connect(t, listen)
		defer closeAll(c, s)
		cw, ok := c.(interface{ CloseWrite() error })
		o.add("has CloseWrite", ok)
		if !ok {
			return o
		}
		_, _ = c.Write([]byte("question"))
		o.addErr("close write", cw.CloseWrite())
		got, err := io.ReadAll(s)
		o.add("peer read", string(got))
		o.addErr("peer read end", err)
		_, _ = s.Write([]byte("answer"))
		_ = s.Close()
		got, err = io.ReadAll(c)
		o.add("read", string(got))
		o.addErr("read end", err)
		_, err = c.Write([]byte("x"))
		o.addErr("write after close write", err)
		return o
	}},
	{name: "dial without accept", run: func(t *testing.T, listen listenFunc) observation {
		var o observation
		_, dial := listen(t)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		c, err := dial(ctx)
		o.addErr("dial", err)
		if c != nil {
			_ = c.Close()
		}
		return o
	}},
	{name: "dial with ended context", run: func(t *testing.T, listen listenFunc) observation {
		var o observation
		_, dial := listen(t)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := dial(ctx)
		o.addErr("dial", err)
		return o
	}},
	{name: "listener close", run: func(t *testing.T, listen listenFunc) observation {
		var o observation
		ln, dial := listen(t)
		o.addErr("close", ln.Close())
		_, err := ln.Accept()
		o.addErr("accept", err)
		_, err = dial(t.Context())
		o.addErr("dial", err)
		o.addErr("second close", ln.Close())
		return o
	}},
	{name: "listener close with a connection in the backlog", run: func(t *testing.T, listen listenFunc) observation {
		var o observation
		ln, dial := listen(t)
		c, err := dial(t.Context())
		o.addErr("dial", err)
		if c == nil {
			return o
		}
		defer c.Close()
		o.addErr("close", ln.Close())
		settle()
		_ = c.SetReadDeadline(time.Now().Add(time.Second))
		_, err = c.Read(make([]byte, 1))
		o.addErr("read", err)
		return o
	}},
	{
		name: "addresses",
		known: divergence{
			reason: "the addresses of the in-process network are host names, not IP and port",
			steps:  []string{"client remote", "server local"},
		},
		run: func(t *testing.T, listen listenFunc) observation {
			var o observation
			c, s := connect(t, listen)
			defer closeAll(c, s)
			for _, a := range []struct {
				name string
				addr net.Addr
			}{
				{"client local", c.LocalAddr()},
				{"client remote", c.RemoteAddr()},
				{"server local", s.LocalAddr()},
				{"server remote", s.RemoteAddr()},
			} {
				_, _, err := net.SplitHostPort(a.addr.String())
				o.add(a.name, fmt.Sprintf("%T, %s, host:port %v", a.addr, a.addr.Network(), err == nil))
			}
			return o
		},
	},
}

func TestNet(t *testing.T) {
	for _, sc := range netScenarios {
		t.Run(sc.name, func(t *testing.T) {
			want := sc.run(t, realListen)
			var dokime observation
			httpenv.Run(t, nil, func(s *httpenv.Session) {
				dokime = sc.run(t, dokimeListen(s))
			})
			compare(t, want, dokime, sc.known)
		})
	}
}

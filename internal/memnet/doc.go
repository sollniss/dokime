// Package memnet is an in-process network for HTTP servers and clients. The
// network has no socket. Each connection has a buffer for each direction and
// supports deadlines, as a socket does.
// [github.com/sollniss/dokime/httpenv.WithInProcessTransport] uses it outside a
// bubble.
//
// A write waits only if the buffer of its direction is full, so 2 ends can
// write at the same time before they read. On [net.Pipe], a peer that does
// not read blocks the writer.
//
// A [Shaper] can delay, discard, and end the bytes of 1 direction.
// [Conn.Reset] resets a connection. All waits use the timers of the time
// package, so in a testing/synctest bubble they run on the fake clock.
package memnet

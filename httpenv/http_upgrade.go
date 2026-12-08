// This file contains the upgraded response, the form of Response for a
// request that asks the server to switch protocols.

package httpenv

import (
	"bytes"
	"io"
	"net/http"
	"sync"
	"sync/atomic"

	"github.com/sollniss/dokime/assertion"
)

// Upgraded is the response that [RequestBase.Upgrade] returns. It holds the
// head of the response. After a 101 Switching Protocols response, it also
// holds the connection of the new protocol. Upgraded knows no protocol, so the
// test sets the headers of the handshake and writes the bytes of the protocol.
// If the test does not call [Upgraded.Close], a cleanup of the test closes the
// connection at the end of the test.
type Upgraded struct {
	// resp holds the head in the Raw field and the transcript in the Body
	// field.
	resp  *Response
	chain *assertion.Chain
	// conn is nil if the server did not switch protocols.
	conn   io.ReadWriteCloser
	rec    transcript
	closed atomic.Bool
	// finish runs the response interceptors and the [WithAfterRequest] hooks of
	// the send.
	finish func(*Response)
}

// transcript records the bytes of both directions of a connection. One side
// can read and write on 2 goroutines, so the mutex guards the buffer.
//
// The transcript does not write to the Body of a response, because the test
// goroutine reads that Body without the mutex. [Upgraded.syncBody] copies the
// bytes on the test goroutine.
type transcript struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// record adds the bytes of 1 read or 1 write to the transcript as 1 line.
func (tr *transcript) record(dir string, p []byte) {
	if len(p) == 0 {
		return
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.buf.WriteString(dir)
	tr.buf.WriteByte(' ')
	tr.buf.Write(p)
	if p[len(p)-1] != '\n' {
		tr.buf.WriteByte('\n')
	}
}

// bytes returns the transcript so far. Do not change the slice.
func (tr *transcript) bytes() []byte {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return tr.buf.Bytes()
}

// newUpgraded wraps the [Response] of a stream send in an upgraded response
// with a new chain. If the server did not switch protocols, the response is
// complete, so newUpgraded reads the full body and runs finish.
func newUpgraded(resp *Response, names []string, finish func(*Response)) *Upgraded {
	resp.T.Helper()
	u := &Upgraded{
		resp:  resp,
		chain: assertion.NewChain(resp.T, names...).WithDetail(detailOf(resp)),
	}
	rw, ok := resp.Raw.Body.(io.ReadWriteCloser)
	if ok && resp.Raw.StatusCode == http.StatusSwitchingProtocols {
		resp.setUpgraded()
		u.conn = rw
		u.finish = finish
		return u
	}

	u.closed.Store(true)
	resp.readFullBody()
	finish(resp)
	return u
}

// Status fails the test if the response does not have the given HTTP status
// code.
func (u *Upgraded) Status(want int) *Upgraded {
	u.resp.T.Helper()
	u.syncBody()
	checkStatus(u.chain, u.resp, want)
	return u
}

// Header fails the test if the response header does not have the given
// value.
func (u *Upgraded) Header(key, want string) *Upgraded {
	u.resp.T.Helper()
	u.syncBody()
	checkHeader(u.chain, u.resp, key, want)
	return u
}

// Raw returns the [http.Response] of the handshake. After a 101 response,
// its Body is the connection. Use [Upgraded.Conn] in place of that body, so
// that the transcript is complete.
func (u *Upgraded) Raw() *http.Response { return u.resp.Raw }

// Transcript returns the bytes that the test sent and received so far. Do not
// change the slice, because the failure output reads the same underlying array.
func (u *Upgraded) Transcript() []byte {
	return u.rec.bytes()
}

// Conn returns the connection of the new protocol. A test can read on 1
// goroutine and write on another goroutine. Close on the connection does the
// same as [Upgraded.Close].
//
// If the server did not switch protocols, Conn fails the test and stops it.
func (u *Upgraded) Conn() io.ReadWriteCloser {
	u.resp.T.Helper()
	if u.conn == nil {
		u.chain.Derive("Conn").Failf("upgrade", "the server did not switch protocols")
		u.resp.T.FailNow()
	}
	u.syncBody()
	return upgradedConn{u: u}
}

// Close closes the connection. You can call Close more than once. If the
// test did not call Close, Close runs at the end of the test. The next read of
// a handler that still uses the connection fails.
//
// The response interceptors and the [WithAfterRequest] hooks of the send run in
// Close, with the transcript as the body of the response.
func (u *Upgraded) Close() {
	if !u.closed.CompareAndSwap(false, true) {
		return
	}
	if err := u.conn.Close(); err != nil {
		u.resp.T.Logf("httpenv: close connection: %s", err.Error())
	}
	u.syncBody()
	if u.finish != nil {
		finish := u.finish
		u.finish = nil
		finish(u.resp)
	}
}

// upgradedConn records each read and each write in the transcript.
type upgradedConn struct {
	u *Upgraded
}

func (c upgradedConn) Read(p []byte) (int, error) {
	n, err := c.u.conn.Read(p)
	c.u.rec.record("<<", p[:n])
	return n, err
}

func (c upgradedConn) Write(p []byte) (int, error) {
	n, err := c.u.conn.Write(p)
	c.u.rec.record(">>", p[:n])
	return n, err
}

func (c upgradedConn) Close() error {
	c.u.Close()
	return nil
}

// syncBody copies the transcript into the Body of the response. Call syncBody
// only on the goroutine that reads the Body.
func (u *Upgraded) syncBody() {
	if u.conn == nil {
		return
	}
	u.resp.Body = u.rec.bytes()
}

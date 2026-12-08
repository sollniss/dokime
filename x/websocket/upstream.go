package websocket

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sollniss/dokime"
)

// Upstream is a fake WebSocket server for an upstream of the application.
// Register it as the handler of an HTTP upstream. In the test,
// [Upstream.Accept] returns the connection that the application opened.
//
// The context of the outbound request tells the session of a connection. If
// the application creates the context itself, Accept returns the connection to
// any session. The Upstream keeps at most 16 such connections and closes later
// ones at once.
type Upstream struct {
	subprotocols []string

	mu sync.Mutex
	// queues holds the connections for each test. The key nil holds the
	// connections without a session.
	queues map[*testing.T]chan connSide
}

// queueSize is the number of connections that an Upstream keeps for a
// session. On a full queue, the handler waits.
const queueSize = 16

// NewUpstream creates a fake WebSocket server. The [Subprotocols] option
// sets the subprotocols that the server supports. The server selects the
// first subprotocol of the application that it supports.
func NewUpstream(opts ...Option) *Upstream {
	cfg := config{}
	cfg.apply(opts)
	return &Upstream{subprotocols: cfg.subprotocols, queues: make(map[*testing.T]chan connSide)}
}

// ServeHTTP implements [http.Handler]. A request without a valid handshake
// gets a 400 Bad Request response.
func (u *Upstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	key, problem := checkHandshake(r)
	if problem != "" {
		http.Error(w, "websocket: "+problem, http.StatusBadRequest)
		return
	}
	subprotocol := u.selectSubprotocol(r.Header.Get("Sec-WebSocket-Protocol"))

	h := w.Header()
	h.Set("Upgrade", "websocket")
	h.Set("Connection", "Upgrade")
	h.Set("Sec-WebSocket-Accept", acceptKey(key))
	if subprotocol != "" {
		h.Set("Sec-WebSocket-Protocol", subprotocol)
	}
	w.WriteHeader(http.StatusSwitchingProtocols)
	conn, rw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	side := connSide{
		rw:          hijacked{r: rw.Reader, c: conn},
		closeFn:     sync.OnceFunc(func() { _ = conn.Close() }),
		server:      true,
		subprotocol: subprotocol,
	}
	var (
		t    *testing.T
		done <-chan struct{}
	)
	if sess, ok := dokime.SessionFromContext(r.Context()); ok {
		core := dokime.CoreOf(sess)
		t = core.T()
		done = core.Context().Done()
	}
	u.enqueue(t, done, side)
}

// Accept returns the next connection that the application opened to the
// upstream from the given session. If the application opened no connection
// before the timeout, Accept fails the test and stops it. The [Timeout]
// option sets the timeout of this call and the default timeout of the
// connection. Inside a bubble, the timeout uses the fake clock.
//
// The connection closes at the end of the test.
func (u *Upstream) Accept(s dokime.Session, opts ...Option) *Conn {
	core := dokime.CoreOf(s)
	core.Reporter().Helper()
	return accept[*DefaultMessage](u, core, opts...)
}

func closeQueued(q chan connSide) {
	for {
		select {
		case side := <-q:
			side.closeFn()
		default:
			return
		}
	}
}

func (u *Upstream) queue(t *testing.T) chan connSide {
	u.mu.Lock()
	defer u.mu.Unlock()
	q, ok := u.queues[t]
	if !ok {
		q = make(chan connSide, queueSize)
		u.queues[t] = q
		if t != nil {
			t.Cleanup(func() { u.discard(t) })
		}
	}
	return q
}

func (u *Upstream) discard(t *testing.T) {
	u.mu.Lock()
	q := u.queues[t]
	delete(u.queues, t)
	u.mu.Unlock()
	closeQueued(q)
}

// hijacked reads through the buffered reader of the server, because the reader
// can hold bytes that arrived with the handshake.
type hijacked struct {
	r *bufio.Reader
	c net.Conn
}

func (h hijacked) Read(p []byte) (int, error)  { return h.r.Read(p) }
func (h hijacked) Write(p []byte) (int, error) { return h.c.Write(p) }
func (h hijacked) Close() error                { return h.c.Close() }

// checkHandshake returns the key of the client, or the problem of an invalid
// handshake.
func checkHandshake(r *http.Request) (key, problem string) {
	switch {
	case r.Method != http.MethodGet:
		return "", "the handshake must use GET, got " + r.Method
	case !strings.EqualFold(r.Header.Get("Upgrade"), "websocket"):
		return "", "the Upgrade header is not websocket"
	case !hasToken(r.Header.Get("Connection"), "upgrade"):
		return "", "the Connection header has no Upgrade token"
	case r.Header.Get("Sec-WebSocket-Version") != "13":
		return "", "the Sec-WebSocket-Version header is not 13"
	case r.Header.Get("Sec-WebSocket-Key") == "":
		return "", "the Sec-WebSocket-Key header is empty"
	}
	return r.Header.Get("Sec-WebSocket-Key"), ""
}

// hasToken reports whether a header value with a list of tokens has the
// given token, in any case.
func hasToken(value, token string) bool {
	for t := range strings.SplitSeq(value, ",") {
		if strings.EqualFold(strings.TrimSpace(t), token) {
			return true
		}
	}
	return false
}

// enqueue puts a connection into the queue of the test t. If the test ends
// first, enqueue closes the connection. t and done are nil for a connection
// without a session.
func (u *Upstream) enqueue(t *testing.T, done <-chan struct{}, side connSide) {
	q := u.queue(t)
	if t == nil {
		// No test end discards this queue, so do not wait on a full queue.
		select {
		case q <- side:
		default:
			side.closeFn()
		}
		return
	}
	select {
	case q <- side:
	case <-done:
		side.closeFn()
	}
	// The send can go to a queue that the cleanup of the test already
	// emptied. If the test ended before the queue call, the cleanup of the new
	// queue never runs. In both cases, no Accept call reads the queue.
	u.mu.Lock()
	discarded := u.queues[t] != q
	if !discarded {
		select {
		case <-done:
			delete(u.queues, t)
			discarded = true
		default:
		}
	}
	u.mu.Unlock()
	if discarded {
		closeQueued(q)
	}
}

func (u *Upstream) selectSubprotocol(offered string) string {
	for name := range strings.SplitSeq(offered, ",") {
		name = strings.TrimSpace(name)
		if slices.Contains(u.subprotocols, name) {
			return name
		}
	}
	return ""
}

// accept is [Upstream.Accept] for the message type M.
func accept[M MessageMixin](u *Upstream, s *dokime.Core, opts ...Option) *ConnOf[M] {
	t := s.Reporter()
	t.Helper()
	cfg := defaultConfig(s)
	cfg.apply(opts)
	timer := time.NewTimer(cfg.timeout)
	defer timer.Stop()
	var side connSide
	select {
	case side = <-u.queue(s.T()):
	case side = <-u.queue(nil):
	case <-timer.C:
		t.Fatalf("websocket: Accept: the application opened no connection within %s", cfg.timeout)
	}
	c := newConn[M](t, cfg, nil, nil, side)
	s.T().Cleanup(c.CloseNow)
	return c
}

var _ io.ReadWriteCloser = hijacked{}

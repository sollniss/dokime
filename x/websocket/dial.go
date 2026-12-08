package websocket

import (
	"crypto/sha1" //nolint:gosec // The protocol requires SHA-1 for the accept key.
	"encoding/base64"
	"encoding/binary"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/ext"
	"github.com/sollniss/dokime/httpenv"
)

// Upgrader is the request that [Dial] sends. Every request type of [httpenv]
// implements it.
type Upgrader interface {
	Upgrade(opts ...httpenv.SendOption) *httpenv.Upgraded
}

// Option configures [Dial]. [ConnOf.Expect], [ConnOf.Close], and
// [ConnOf.ExpectClose] also take the [Timeout] option.
type Option func(*config)

// The options of type [Option].
func _() {
	_ = []Option{
		Subprotocols(),
		Timeout(0),
	}
}

type config struct {
	subprotocols []string
	timeout      time.Duration
}

func (c *config) apply(opts []Option) {
	for _, opt := range opts {
		opt(c)
	}
}

// DefaultTimeout is the time that [ConnOf.Expect], [ConnOf.Close], and
// [ConnOf.ExpectClose] wait for the server without a [Timeout] option. To
// change it for an environment, use [WithDefaults].
const DefaultTimeout = 5 * time.Second

// Subprotocols sets the subprotocols that the test offers in the handshake,
// the preferred one first.
func Subprotocols(names ...string) Option {
	return func(c *config) { c.subprotocols = names }
}

// Timeout sets the time that a wait for the server can take. In [Dial], it
// sets the default for the connection. In [ConnOf.Expect], [ConnOf.Close], and
// [ConnOf.ExpectClose], it sets the time for that call. Inside a bubble, the
// timeout uses the fake clock.
func Timeout(d time.Duration) Option {
	return func(c *config) { c.timeout = d }
}

// Dial sends the handshake through req and returns the connection. The request
// gives the path and the headers of the handshake. Dial adds the headers of
// the protocol. Dial fails the test and stops it if the server does not
// switch protocols, or if the accept key of the server is wrong.
func Dial(s dokime.Session, req Upgrader, opts ...Option) *Conn {
	core := dokime.CoreOf(s)
	core.Reporter().Helper()
	return dial[*DefaultMessage](core, req, opts...)
}

// dial is [Dial] for the message type M.
func dial[M MessageMixin](s *dokime.Core, req Upgrader, opts ...Option) *ConnOf[M] {
	t := s.Reporter()
	t.Helper()
	cfg := defaultConfig(s)
	cfg.apply(opts)
	// The random values of the protocol are not secret. The connection gets
	// its own generator from a derived seed. So a new Dial or Send call does
	// not change the other random values of the test.
	seed := dialSeed(s)
	rng := rand.New(rand.NewPCG(seed, seed)) //nolint:gosec // See the comment above.

	var keyBytes [16]byte
	binary.LittleEndian.PutUint64(keyBytes[:8], rng.Uint64())
	binary.LittleEndian.PutUint64(keyBytes[8:], rng.Uint64())
	key := base64.StdEncoding.EncodeToString(keyBytes[:])

	// A ping of the server arrives at a different time on each run, so the
	// pongs of the reader goroutine use their own generator.
	readRNG := rand.New(rand.NewPCG(rng.Uint64(), rng.Uint64())) //nolint:gosec // See the comment above.

	up := req.Upgrade(handshakeOption{key: key, subprotocols: cfg.subprotocols})
	up.Status(http.StatusSwitchingProtocols)
	res := up.Raw() //nolint:bodyclose // Upgraded closes the body.
	if res.StatusCode != http.StatusSwitchingProtocols {
		t.FailNow()
	}
	if got, want := res.Header.Get("Sec-WebSocket-Accept"), acceptKey(key); got != want {
		t.Fatalf("websocket: Dial: the server sent the accept key %q, want %q", got, want)
	}
	subprotocol := res.Header.Get("Sec-WebSocket-Protocol")
	if subprotocol != "" && !slices.Contains(cfg.subprotocols, subprotocol) {
		t.Fatalf("websocket: Dial: the server selected the subprotocol %q, which the test did not offer", subprotocol)
	}
	c := newConn[M](t, cfg, rng, readRNG, connSide{
		rw:          up.Conn(),
		closeFn:     up.Close,
		up:          up,
		subprotocol: subprotocol,
	})
	// The cleanup of the upgraded connection does not end a reader goroutine
	// that waits on a full queue.
	s.T().Cleanup(c.CloseNow)
	return c
}

// handshakeOption is a [httpenv.SendInterceptor], so it works with every
// request type.
type handshakeOption struct {
	httpenv.BaseSendOption

	key          string
	subprotocols []string
}

func (o handshakeOption) InterceptSend(_ *testing.T, c *httpenv.SendContext) httpenv.SendSteps {
	r := c.HTTPRequest()
	r.Header.Set("Connection", "Upgrade")
	r.Header.Set("Upgrade", "websocket")
	r.Header.Set("Sec-WebSocket-Version", "13")
	r.Header.Set("Sec-WebSocket-Key", o.key)
	if len(o.subprotocols) > 0 {
		r.Header.Set("Sec-WebSocket-Protocol", strings.Join(o.subprotocols, ", "))
	}
	return httpenv.SendSteps{}
}

// guid is the fixed value of section 1.3 of RFC 6455.
const guid = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

// acceptKey returns the value of the Sec-WebSocket-Accept header that a
// server must send for the given key.
func acceptKey(key string) string {
	sum := sha1.Sum([]byte(key + guid)) //nolint:gosec // The protocol requires SHA-1 for the accept key.
	return base64.StdEncoding.EncodeToString(sum[:])
}

// WithDefaults sets the default options of [Dial] and [Upstream.Accept] for
// the environment. The options of a call come after the defaults, so a call
// can change a default. The [Timeout] option of the defaults also sets the default timeout of each
// connection. The [Subprotocols] option of the defaults applies only to Dial.
// A later WithDefaults replaces an earlier one.
func WithDefaults(opts ...Option) dokime.EnvironmentOption {
	return dokime.WithEnvValue(defaults{opts: opts})
}

type defaults struct {
	opts []Option
}

// defaultConfig returns the configuration of a call before the options of
// the call.
func defaultConfig(s *dokime.Core) config {
	cfg := config{timeout: DefaultTimeout}
	if d, ok := dokime.EnvValue[defaults](s); ok {
		cfg.apply(d.opts)
	}
	return cfg
}

// dialCounts counts the Dial calls of each core of 1 session. A
// [dokime.SessionBase.Concurrent] worker shares the session values of its
// parent but has its own core and seed. So the count of a worker does not
// depend on the order of the workers.
type dialCounts struct {
	mu sync.Mutex
	n  map[*dokime.Core]uint64
}

// dialSeed returns the seed of the next connection of s.
func dialSeed(s *dokime.Core) uint64 {
	dc := ext.SessionValue(s, func(*dokime.Core) *dialCounts {
		return &dialCounts{n: make(map[*dokime.Core]uint64)}
	})
	dc.mu.Lock()
	i := dc.n[s]
	dc.n[s] = i + 1
	dc.mu.Unlock()
	return s.DeriveSeed("websocket/dial/" + strconv.FormatUint(i, 10))
}

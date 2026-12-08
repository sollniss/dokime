// This file contains the registration of a fake mail upstream, its handle
// [Server], and the extension point for transports.

package mailenv

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/textproto"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/ext"
)

// Transport is the way in which an application sends messages to a mail
// upstream, for example [SMTP]. Give it to [WithUpstream] as an option. A
// package of your own implements Transport for another way.
type Transport interface {
	dokime.UpstreamOption
	// ApplyTransport registers the transport in the configuration of the
	// upstream.
	ApplyTransport(c *TransportConfig) error
}

// TransportConfig is the configuration of 1 mail upstream that
// [Transport.ApplyTransport] changes.
type TransportConfig struct {
	name     string
	env      *dokime.EnvironmentConfig
	opens    []func(t *testing.T, c *TransportContext) error
	charsets CharsetReader
}

// Name returns the registered name of the upstream.
func (c *TransportConfig) Name() string { return c.name }

// Environment returns the configuration of the environment, so a transport
// can add other options.
func (c *TransportConfig) Environment() *dokime.EnvironmentConfig { return c.env }

// OnOpen registers a function that starts the transport when a top-level test
// opens the upstream. If fn returns an error, the upstream does not open.
func (c *TransportConfig) OnOpen(fn func(t *testing.T, c *TransportContext) error) {
	c.opens = append(c.opens, fn)
}

// Stage is the step of a delivery at which a rule applies.
type Stage int

const (
	// StageMail is the step with the sender, before the recipients.
	StageMail Stage = iota
	// StageRcpt is the step with 1 recipient.
	StageRcpt
	// StageData is the step with the complete message.
	StageData
)

// String returns the SMTP command of the stage.
func (s Stage) String() string {
	switch s {
	case StageMail:
		return "MAIL"
	case StageRcpt:
		return "RCPT"
	case StageData:
		return "DATA"
	default:
		return "Stage(" + strconv.Itoa(int(s)) + ")"
	}
}

// TransportContext is the upstream of 1 top-level test, as a transport sees
// it. A transport gives each attempt of the application to a [Transaction] of
// [TransportContext.Begin].
type TransportContext struct {
	srv *server
}

// Name returns the registered name of the upstream.
func (c *TransportContext) Name() string { return c.srv.name }

// Session returns the root session of the top-level test.
func (c *TransportContext) Session() dokime.Session { return c.srv.session }

// Network returns the in-process network of the top-level test.
func (c *TransportContext) Network() ext.Network { return ext.NetworkFor(c.srv.session) }

// Cleanup registers a function that runs when the top-level test ends.
func (c *TransportContext) Cleanup(fn func()) { c.srv.cleanup(fn) }

// Attach returns the context for the deliveries of a connection that the
// application opened with [Server.DialContext]. remote is the remote address
// of the server end of the connection. The first call for a connection
// returns the session and the span of the dial. Later calls return only the
// session, because a pool can reuse the connection for another request.
func (c *TransportContext) Attach(ctx context.Context, remote net.Addr) context.Context {
	return c.srv.attach(ctx, remote)
}

// Forget removes the data of [Server.DialContext] for a connection that
// closed. remote is the remote address of the server end of the connection.
func (c *TransportContext) Forget(remote net.Addr) { c.srv.forget(remote) }

// ParseMessage parses an RFC 5322 message as [ParseMessage] does, with the
// charsets of [WithCharsetReader] of the upstream.
func (c *TransportContext) ParseMessage(raw []byte) *Message {
	return parser{charsets: c.srv.charsets}.parse(raw)
}

// Provide stores a value of the transport in the handle of the upstream. The
// factory of the application reads the value with [ValuesOf].
func (c *TransportContext) Provide(v any) {
	c.srv.mu.Lock()
	defer c.srv.mu.Unlock()
	c.srv.values = append(c.srv.values, v)
}

// ValuesOf returns the values of the type T that the transports of the
// upstream stored with [TransportContext.Provide], in the order of the
// transports.
func ValuesOf[T any](s *Server) []T {
	s.srv.mu.Lock()
	defer s.srv.mu.Unlock()
	var out []T
	for _, v := range s.srv.values {
		if t, ok := v.(T); ok {
			out = append(out, t)
		}
	}
	return out
}

// WithUpstream registers a fake mail upstream with the name. The options are
// the transports, for example [SMTP], and the options of this package, for
// example [WithCharsetReader]. The upstream options of package dokime, for
// example [dokime.WithAliases], are also valid. Each upstream also accepts
// messages through [Server.SendMail].
//
// The upstream opens when a test first calls [ServerFor] for the name, usually
// in the factory of the application.
func WithUpstream(name string, opts ...dokime.UpstreamOption) dokime.EnvironmentOption {
	return dokime.EnvironmentOptionFunc(func(c *dokime.EnvironmentConfig) error {
		transports, settings, rest := splitOptions(opts)
		uc := dokime.NewUpstreamConfig()
		for _, opt := range rest {
			if err := opt.ApplyUpstream(uc); err != nil {
				return err
			}
		}
		if n := uc.Name(); n != "" {
			name = n
		}
		tc := &TransportConfig{name: name, env: c}
		for _, set := range settings {
			if err := set.applyMail(tc); err != nil {
				return err
			}
		}
		for _, tr := range transports {
			if err := tr.ApplyTransport(tc); err != nil {
				return err
			}
		}
		return dokime.WithUpstream(name, tc.open, rest...).Apply(c)
	})
}

// mailOption is an option of [WithUpstream] of this package that is not a
// transport.
type mailOption interface {
	dokime.UpstreamOption
	applyMail(c *TransportConfig) error
}

// splitOptions separates the transports and the options of this package from
// the upstream options of package dokime.
func splitOptions(opts []dokime.UpstreamOption) ([]Transport, []mailOption, []dokime.UpstreamOption) {
	var transports []Transport
	var settings []mailOption
	var rest []dokime.UpstreamOption
	for _, opt := range opts {
		switch o := opt.(type) {
		case Transport:
			transports = append(transports, o)
		case mailOption:
			settings = append(settings, o)
		default:
			rest = append(rest, opt)
		}
	}
	return transports, settings, rest
}

// open opens the upstream in 1 top-level test and starts its transports.
func (c *TransportConfig) open(t *testing.T, uc *dokime.UpstreamContext) (*Server, error) {
	srv := &server{
		name:     uc.Name(),
		session:  uc.Session(),
		root:     dokime.CoreOf(uc.Session()),
		rec:      uc.Recorder(),
		cleanup:  uc.Cleanup,
		charsets: c.charsets,
	}
	tc := &TransportContext{srv: srv}
	for _, fn := range c.opens {
		if err := fn(t, tc); err != nil {
			return nil, err
		}
	}
	return &Server{srv: srv}, nil
}

// Server is the handle of a fake mail upstream in 1 top-level test. Give its
// values to the mail client of the application.
type Server struct {
	srv *server
}

// ServerFor returns the handle of the mail upstream with the name or the
// alias. The first call in a top-level test opens the upstream.
func ServerFor(s dokime.Session, name string) *Server {
	core := dokime.CoreOf(s)
	core.Reporter().Helper()
	return core.Upstream[*Server](name).Ref
}

// Name returns the registered name of the upstream.
func (s *Server) Name() string { return s.srv.name }

// Addr returns the address of the first [SMTP] transport: the registered
// address, or the real address of [ListenTCP]. If
// the upstream has no SMTP transport, Addr panics.
func (s *Server) Addr() string {
	addrs := s.Addrs()
	if len(addrs) == 0 {
		panic(fmt.Sprintf("mailenv: Server.Addr: the upstream %q has no SMTP transport", s.srv.name))
	}
	return addrs[0]
}

// Addrs returns the address of each [SMTP] transport of the upstream, in the
// order of the transports.
func (s *Server) Addrs() []string {
	eps := ValuesOf[smtpEndpoint](s)
	out := make([]string, len(eps))
	for i, ep := range eps {
		out[i] = ep.addr
	}
	return out
}

// Host returns the host of [Server.Addr].
func (s *Server) Host() string {
	host, _, _ := net.SplitHostPort(s.Addr())
	return host
}

// Port returns the port of [Server.Addr].
func (s *Server) Port() int {
	_, port, _ := net.SplitHostPort(s.Addr())
	n, _ := strconv.Atoi(port)
	return n
}

// DialContext dials an address of the upstream. Give it to the mail client as
// its dial function. For the address of a [ListenTCP] transport, DialContext
// opens a real TCP connection. For every other address, it dials the
// in-process network of the test. The session and the span of ctx belong to
// the first message on the connection.
func (s *Server) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	n := ext.NetworkFor(s.srv.session)
	dial := n.DialContext
	if slices.Contains(ValuesOf[smtpEndpoint](s), smtpEndpoint{addr: addr, tcp: true}) {
		// The network tracks the real connection, so the end of the test
		// finds a connection that stays open.
		dial = n.TrackDial(nil)
	}
	conn, err := dial(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	session, span := ext.IDs(ctx)
	s.srv.conns.Store(conn.LocalAddr().String(), &attribution{session: session, span: span})
	return conn, nil
}

// TLSConfig returns the TLS configuration for the mail client. It trusts the
// certificate of the upstream and sets ServerName to [Server.Host], without
// the zone of an IPv6 address. Without an SMTP transport, ServerName is
// empty. For a client that takes no TLS
// configuration, see [dokime.TrustTestCertificate].
func (s *Server) TLSConfig() *tls.Config {
	var host string
	if len(s.Addrs()) > 0 {
		host = s.Host()
	}
	return &tls.Config{
		ServerName: certificateName(host),
		MinVersion: tls.VersionTLS12,
		RootCAs:    ext.TestCertPool(),
	}
}

// SendMail sends a message to the upstream without SMTP. It has the
// parameters of [net/smtp.SendMail] and a context, so an application with its
// own mail interface can use it as its sender. The context selects the
// session and the span of the delivery.
//
// As net/smtp, SendMail stops at the first rejected recipient. If the upstream
// rejects a recipient or the message, the error is a [*textproto.Error].
func (s *Server) SendMail(ctx context.Context, from string, to []string, msg []byte) error {
	tc := &TransportContext{srv: s.srv}
	tx := tc.Begin(ctx, &Delivery{Transport: "direct"})
	if r := tx.Mail(from); !r.Accepted() {
		return replyError(r)
	}
	for _, rcpt := range to {
		if r := tx.Rcpt(rcpt); !r.Accepted() {
			tx.Abort()
			return replyError(r)
		}
	}
	if r := tx.Data(tc.ParseMessage(msg)); !r.Accepted() {
		return replyError(r)
	}
	return nil
}

// replyError returns the error of net/smtp for the reply.
func replyError(r Reply) error {
	return &textproto.Error{Code: r.Code, Msg: strings.TrimSpace(r.Enhanced + " " + r.Text)}
}

// server is the state of 1 mail upstream in 1 top-level test.
type server struct {
	name    string
	session dokime.Session
	root    *dokime.Core
	rec     *dokime.Recorder
	cleanup func(func())
	// charsets converts the charsets that this package does not know, or is
	// nil.
	charsets CharsetReader

	mu sync.Mutex
	// values holds the values of [TransportContext.Provide].
	values []any

	rules ruleList
	seq   atomic.Uint64
	// conns maps the client address of each connection of
	// [Server.DialContext] to the session and the span of the dial.
	conns sync.Map
}

// attribution is the session and the span of the dial of a connection.
type attribution struct {
	mu      sync.Mutex
	session string
	span    string
}

func (s *server) attach(ctx context.Context, remote net.Addr) context.Context {
	if remote == nil {
		return ctx
	}
	v, ok := s.conns.Load(remote.String())
	if !ok {
		return ctx
	}
	a := v.(*attribution) //nolint:errcheck // The map holds only *attribution values.
	a.mu.Lock()
	session, span := a.session, a.span
	a.span = ""
	a.mu.Unlock()
	return ext.Attach(ctx, s.root, session, span)
}

// forget removes the attribution of a closed connection.
func (s *server) forget(remote net.Addr) {
	if remote != nil {
		s.conns.Delete(remote.String())
	}
}

// record gives the attempt d its ID and its time and writes it to the call
// log.
func (s *server) record(ctx context.Context, d *Delivery) {
	d.ID = strconv.FormatUint(s.seq.Add(1), 10)
	d.Received = time.Now()
	var route string
	if len(d.Envelope.To) > 0 {
		route = d.Envelope.To[0]
	}
	s.rec.RecordContext(ctx, dokime.Call{
		Op:       "send",
		Route:    route,
		Display:  d.display(),
		Exchange: d,
	})
}

func emptyMessage() *Message {
	return &Message{Header: textproto.MIMEHeader{}}
}

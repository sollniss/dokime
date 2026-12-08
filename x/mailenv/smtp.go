// This file contains the SMTP transport: an SMTP server on the in-process
// network of the test.

package mailenv

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/textproto"
	"os"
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

// SMTPOption changes the SMTP transport of [SMTP].
type SMTPOption func(*smtpTransport)

type tlsMode int

const (
	tlsStartTLS tlsMode = iota
	tlsImplicit
	tlsNone
)

// STARTTLS lets the client start TLS with the STARTTLS command. STARTTLS is the
// default. The client must trust the certificate of the upstream. Give the
// client [Server.TLSConfig]. For a client that builds its own TLS
// configuration, call [dokime.TrustTestCertificate] in TestMain.
func STARTTLS() SMTPOption { return func(t *smtpTransport) { t.tls = tlsStartTLS } }

// ImplicitTLS starts TLS before the greeting, as on port 465.
func ImplicitTLS() SMTPOption { return func(t *smtpTransport) { t.tls = tlsImplicit } }

// PlainText disables TLS.
func PlainText() SMTPOption { return func(t *smtpTransport) { t.tls = tlsNone } }

// RequireTLS rejects MAIL on a connection without TLS with 530 5.7.0.
func RequireTLS() SMTPOption { return func(t *smtpTransport) { t.requireTLS = true } }

// RequireAuth offers AUTH with the mechanisms PLAIN and LOGIN and accepts only
// these credentials. Other credentials get 535 5.7.8, and MAIL without AUTH
// gets 530 5.7.0. As a real submission server, the server offers AUTH only on
// a TLS connection. For a server that accepts AUTH without TLS, for example
// with [PlainText], add [AllowInsecureAuth].
//
// Without RequireAuth, the server does not offer AUTH, as a server without
// accounts. It answers AUTH with 503 5.5.1 and accepts MAIL without AUTH.
func RequireAuth(user, password string) SMTPOption {
	return func(t *smtpTransport) {
		t.requireAuth, t.user, t.password = true, user, password
	}
}

// AllowInsecureAuth offers AUTH also on a connection without TLS, as some
// servers inside a private network do. Without [RequireAuth], it has no
// effect. With [RequireTLS], the server still offers AUTH only on a TLS
// connection.
func AllowInsecureAuth() SMTPOption { return func(t *smtpTransport) { t.insecureAuth = true } }

// MaxSize sets the largest message in bytes. The server announces it with the
// SIZE extension and rejects a larger message with 552 5.3.4.
func MaxSize(n int) SMTPOption { return func(t *smtpTransport) { t.maxSize = n } }

// Hostname sets the name of the server in the greeting and in the reply to
// EHLO. The default is the host of the address.
func Hostname(name string) SMTPOption { return func(t *smtpTransport) { t.hostname = name } }

// defaultTimeout is the time that an SMTP server waits for a client, as
// RFC 5321 recommends.
const defaultTimeout = 5 * time.Minute

// Timeout sets the time that the server waits for the next command or the
// next part of the content. After this time, the server sends 421 4.4.2 and
// closes the connection, as a real server does with an idle connection. The
// default is 5 minutes. In a bubble, the time is the fake time.
func Timeout(d time.Duration) SMTPOption { return func(t *smtpTransport) { t.timeout = d } }

// ListenTCP lets the server listen on a real TCP address in place of the
// in-process network. Use it for a mail client that dials the address itself
// and takes no dial function, for example [net/smtp.SendMail]. The address of
// [SMTP] is then the address to listen on, for example "127.0.0.1:0" for a
// free port in each test. Give the client [Server.Host] and [Server.Port].
// The host stays the configured host, for example "localhost", and the
// certificate is for that host.
//
// A real connection does not work in a bubble. The deliveries of a client that
// dials the address itself belong to the sub-session that runs, but to no
// span.
func ListenTCP() SMTPOption { return func(t *smtpTransport) { t.tcp = true } }

// SMTP is the transport for SMTP clients. The server listens on addr, a
// "host:port" address, on the in-process network of the test. Give the client
// of the application [Server.DialContext] and [Server.TLSConfig]. For a client
// without a dial function, see [ListenTCP].
//
// Each message records a delivery. An attempt that ends before DATA records
// a delivery only if the server rejected the sender or a recipient.
func SMTP(addr string, opts ...SMTPOption) Transport {
	t := &smtpTransport{addr: addr, timeout: defaultTimeout}
	for _, opt := range opts {
		opt(t)
	}
	return t
}

// smtpTransport is the configuration of an SMTP transport. All tests of the
// environment share it.
type smtpTransport struct {
	addr        string
	hostname    string
	tls         tlsMode
	requireTLS  bool
	requireAuth bool
	// insecureAuth is true with [AllowInsecureAuth].
	insecureAuth bool
	user         string
	password     string
	maxSize      int
	timeout      time.Duration
	tcp          bool
}

// smtpEndpoint is the value that an SMTP transport stores in the handle of
// the upstream: its address in 1 top-level test.
type smtpEndpoint struct {
	addr string
	// tcp is true for the real address of [ListenTCP].
	tcp bool
}

// ApplyUpstream implements [dokime.UpstreamOption]. It returns an error,
// because [WithUpstream] never calls it: a call means that the transport is
// on an upstream that is not a mail upstream.
func (*smtpTransport) ApplyUpstream(*dokime.UpstreamConfig) error {
	return errors.New("mailenv: SMTP: the transport works only with mailenv.WithUpstream")
}

// ApplyTransport implements [Transport].
func (t *smtpTransport) ApplyTransport(c *TransportConfig) error {
	host, port, err := net.SplitHostPort(t.addr)
	if err != nil || host == "" || port == "" {
		return fmt.Errorf("mailenv: SMTP: the address must be host:port, got %q", t.addr)
	}
	if t.requireTLS && t.tls == tlsNone {
		return errors.New("mailenv: SMTP: RequireTLS needs TLS, but the transport has PlainText")
	}
	if t.requireAuth && t.tls == tlsNone && !t.insecureAuth {
		return errors.New("mailenv: SMTP: RequireAuth with PlainText needs AllowInsecureAuth, " +
			"because the server offers AUTH only on a TLS connection")
	}
	if t.timeout <= 0 {
		return fmt.Errorf("mailenv: SMTP: Timeout must be positive, got %s", t.timeout)
	}
	if t.hostname == "" {
		t.hostname = host
	}
	c.OnOpen(func(_ *testing.T, tc *TransportContext) error { return t.open(tc) })
	return nil
}

func (t *smtpTransport) open(tc *TransportContext) error {
	ln, addr, err := t.listen(tc)
	if err != nil {
		return err
	}
	tc.Provide(smtpEndpoint{addr: addr, tcp: t.tcp})

	s := &smtpServer{
		cfg:   t,
		tc:    tc,
		ln:    ln,
		base:  ext.BaseContext(tc.Session()),
		tls:   &tls.Config{GetCertificate: certificateFor(addr), MinVersion: tls.VersionTLS12},
		conns: make(map[*smtpConn]struct{}),
	}
	s.sessions.Go(s.serve)
	tc.Cleanup(s.close)
	return nil
}

// certificateFor returns the certificate function of the server at addr. A
// real mail server has a certificate for its own host, so the certificate
// does not depend on the name that the client asks for. A client that checks
// another name fails, as with a real server.
func certificateFor(addr string) func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	hello := &tls.ClientHelloInfo{ServerName: certificateName(host)}
	return func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return ext.GetTestCertificate(hello) }
}

// certificateName returns the name of host in a certificate. The zone of an
// IPv6 address, as in "fe80::1%eth0", selects the interface for the dial. It
// is not part of the identity of the server.
func certificateName(host string) string {
	if ip, _, found := strings.Cut(host, "%"); found && net.ParseIP(ip) != nil {
		return ip
	}
	return host
}

// listen opens the listener of the server and returns the address for the
// client. The address is the registered address on the in-process network, or
// the address of the real TCP listener.
func (t *smtpTransport) listen(tc *TransportContext) (net.Listener, string, error) {
	if !t.tcp {
		ep, err := tc.Network().Listen(tc.Name(), t.addr)
		return ep, t.addr, err
	}
	if dokime.CoreOf(tc.Session()).InBubble() {
		return nil, "", errors.New("mailenv: SMTP: ListenTCP does not work in a bubble, " +
			"because a real connection blocks the fake clock; use Run, not RunInBubble")
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(ext.BaseContext(tc.Session()), "tcp", t.addr)
	if err != nil {
		return nil, "", fmt.Errorf("mailenv: SMTP: listen on %s: %w", t.addr, err)
	}
	// A client reaches a real server by the name of its configuration, and
	// the certificate is for that name.
	host, _, _ := net.SplitHostPort(t.addr)
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	return ln, net.JoinHostPort(host, port), nil
}

// smtpServer is the SMTP server of 1 transport in 1 top-level test. It gives
// each mail transaction to a [Transaction].
type smtpServer struct {
	cfg  *smtpTransport
	tc   *TransportContext
	ln   net.Listener
	base context.Context //nolint:containedctx // The base of the context of each attempt.
	tls  *tls.Config

	mu     sync.Mutex
	conns  map[*smtpConn]struct{}
	closed bool
	// sessions counts the accept loop and the goroutine of each connection.
	sessions sync.WaitGroup
	// lingers counts the closed connections that still read from their
	// client.
	lingers sync.WaitGroup
}

func (s *smtpServer) serve() {
	for {
		raw, err := s.ln.Accept()
		if err != nil {
			return
		}
		c := &smtpConn{Conn: raw, srv: s}
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			_ = raw.Close()
			return
		}
		s.conns[c] = struct{}{}
		s.mu.Unlock()
		s.sessions.Go(func() { newSMTPSession(s, c).run() })
	}
}

// close closes the listener and each connection. Then it waits for the
// goroutines of the connections.
func (s *smtpServer) close() {
	s.mu.Lock()
	s.closed = true
	conns := make([]*smtpConn, 0, len(s.conns))
	for c := range s.conns {
		conns = append(conns, c)
	}
	s.mu.Unlock()
	_ = s.ln.Close()
	for _, c := range conns {
		_ = c.Conn.Close()
	}
	s.sessions.Wait()
	s.lingers.Wait()
}

// smtpSession is the state of 1 SMTP connection.
type smtpSession struct {
	srv *smtpServer
	raw *smtpConn
	// conn is the connection of [smtpSession.raw], or the TLS connection on that
	// connection.
	conn net.Conn
	r    *textproto.Reader
	w    *bufio.Writer

	tls bool
	// greeted is true after EHLO or HELO.
	greeted  bool
	helo     string
	authUser string
	authed   bool
	// txn is the open mail transaction: the commands from MAIL to the end of
	// the content. It is nil outside a transaction.
	txn *Transaction
}

func newSMTPSession(s *smtpServer, c *smtpConn) *smtpSession {
	ss := &smtpSession{srv: s, raw: c}
	ss.setConn(c)
	return ss
}

// setConn starts to use the connection c. setConn discards the bytes that the
// client sent before, as RFC 3207 requires for STARTTLS.
func (ss *smtpSession) setConn(c net.Conn) {
	ss.conn = c
	ss.r = textproto.NewReader(bufio.NewReader(timeoutReader{ss}))
	ss.w = bufio.NewWriter(c)
}

// timeoutReader reads from the connection of a session. Each read waits at
// most the timeout of the transport.
type timeoutReader struct{ ss *smtpSession }

func (r timeoutReader) Read(p []byte) (int, error) {
	_ = r.ss.raw.SetReadDeadline(time.Now().Add(r.ss.srv.cfg.timeout))
	return r.ss.conn.Read(p)
}

func (ss *smtpSession) run() {
	defer func() {
		ss.abort()
		_ = ss.conn.Close()
	}()
	if ss.srv.cfg.tls == tlsImplicit && !ss.handshake() {
		return
	}
	if !ss.reply(Reply{Code: 220, Text: ss.srv.cfg.hostname + " ESMTP dokime mailenv"}) {
		return
	}
	for {
		line, err := ss.r.ReadLine()
		if err != nil {
			ss.readFailed(err)
			return
		}
		verb, arg, _ := strings.Cut(line, " ")
		if !ss.command(strings.ToUpper(verb), strings.TrimSpace(arg)) {
			return
		}
	}
}

// readFailed handles an error of a read from the client. After the timeout,
// the server sends 421, as a real server does with an idle connection.
func (ss *smtpSession) readFailed(err error) {
	if errors.Is(err, os.ErrDeadlineExceeded) {
		ss.reply(Reply{Code: 421, Enhanced: "4.4.2", Text: ss.srv.cfg.hostname + " idle timeout, closing connection"})
	}
}

// command runs 1 command. It returns false if the connection must close.
func (ss *smtpSession) command(verb, arg string) bool {
	switch verb {
	case "EHLO", "HELO":
		return ss.hello(verb, arg)
	case "STARTTLS":
		return ss.startTLS(arg)
	case "AUTH":
		return ss.auth(arg)
	case "MAIL":
		return ss.mail(arg)
	case "RCPT":
		return ss.rcpt(arg)
	case "DATA":
		return ss.data(arg)
	case "RSET":
		ss.abort()
		return ss.reply(Reply{Code: 250, Enhanced: enhancedOK, Text: "OK"})
	case "NOOP":
		return ss.reply(Reply{Code: 250, Enhanced: enhancedOK, Text: "OK"})
	case "VRFY":
		return ss.reply(Reply{Code: 252, Enhanced: "2.5.0", Text: "cannot verify the user"})
	case "QUIT":
		ss.abort()
		ss.reply(Reply{Code: 221, Enhanced: enhancedOK, Text: "bye"})
		return false
	default:
		return ss.reply(Reply{Code: 500, Enhanced: "5.5.2", Text: "unknown command"})
	}
}

func (ss *smtpSession) hello(verb, arg string) bool {
	if arg == "" {
		return ss.reply(syntaxError(verb + " needs a domain or an address"))
	}
	ss.abort()
	ss.greeted, ss.helo = true, arg
	cfg := ss.srv.cfg
	if verb == "HELO" {
		return ss.reply(Reply{Code: 250, Text: cfg.hostname})
	}
	lines := []string{cfg.hostname, "PIPELINING", "8BITMIME", "SMTPUTF8", "ENHANCEDSTATUSCODES"}
	if cfg.maxSize > 0 {
		lines = append(lines, "SIZE "+strconv.Itoa(cfg.maxSize))
	}
	if cfg.tls == tlsStartTLS && !ss.tls {
		lines = append(lines, "STARTTLS")
	}
	if ss.srv.cfg.requireAuth && ss.authAllowed() && !ss.authed {
		lines = append(lines, "AUTH PLAIN LOGIN")
	}
	return ss.reply(Reply{Code: 250, Text: strings.Join(lines, "\n")})
}

// authAllowed reports whether the server accepts AUTH on the connection: on
// a TLS connection, and with [AllowInsecureAuth] also without TLS.
func (ss *smtpSession) authAllowed() bool {
	cfg := ss.srv.cfg
	return ss.tls || (cfg.insecureAuth && !cfg.requireTLS)
}

func (ss *smtpSession) startTLS(arg string) bool {
	switch {
	case arg != "":
		return ss.reply(syntaxError("STARTTLS has no parameters"))
	case ss.srv.cfg.tls != tlsStartTLS || ss.tls:
		return ss.reply(Reply{Code: 502, Enhanced: enhancedInvalidCommand, Text: "TLS is not available"})
	case !ss.greeted:
		return ss.reply(sequenceError("send EHLO first"))
	}
	if !ss.reply(Reply{Code: 220, Enhanced: enhancedOK, Text: "ready to start TLS"}) {
		return false
	}
	if !ss.handshake() {
		return false
	}
	// RFC 3207: the client starts again with EHLO.
	ss.abort()
	ss.greeted, ss.helo, ss.authUser, ss.authed = false, "", "", false
	return true
}

// handshake starts TLS on the connection. It returns false if the handshake
// fails.
func (ss *smtpSession) handshake() bool {
	ss.raw.tls.Store(true)
	_ = ss.raw.SetReadDeadline(time.Now().Add(ss.srv.cfg.timeout))
	c := tls.Server(ss.conn, ss.srv.tls)
	if err := c.HandshakeContext(ss.srv.base); err != nil {
		return false
	}
	ss.setConn(c)
	ss.tls = true
	return true
}

// errAuthCanceled is the error of [smtpSession.challenge] for the response
// "*" of the client.
var errAuthCanceled = errors.New("authentication canceled")

func (ss *smtpSession) auth(arg string) bool {
	switch {
	case !ss.greeted:
		return ss.reply(sequenceError("send EHLO first"))
	case !ss.srv.cfg.requireAuth:
		return ss.reply(Reply{Code: 503, Enhanced: "5.5.1", Text: "authentication not enabled"})
	case !ss.authAllowed():
		return ss.reply(Reply{Code: 538, Enhanced: "5.7.11", Text: "encryption required for authentication"})
	case ss.authed:
		return ss.reply(sequenceError("already authenticated"))
	case ss.txn != nil:
		return ss.reply(sequenceError("AUTH is not allowed in a mail transaction"))
	}
	mech, initial, hasInitial := strings.Cut(arg, " ")
	var user, password string
	var err error
	switch strings.ToUpper(mech) {
	case "PLAIN":
		var resp string
		if resp, err = ss.challenge(initial, hasInitial, ""); err == nil {
			// The response is "authzid NUL user NUL password".
			fields := strings.Split(resp, "\x00")
			if len(fields) != 3 {
				return ss.reply(syntaxError("malformed PLAIN response"))
			}
			user, password = fields[1], fields[2]
		}
	case "LOGIN":
		// The client can send the user name with the AUTH command.
		if user, err = ss.challenge(initial, hasInitial, "Username:"); err == nil {
			password, err = ss.challenge("", false, "Password:")
		}
	default:
		return ss.reply(Reply{Code: 504, Enhanced: enhancedSyntax, Text: "unknown authentication mechanism"})
	}
	switch {
	case errors.Is(err, errAuthCanceled):
		return ss.reply(Reply{Code: 501, Enhanced: "5.0.0", Text: "authentication canceled"})
	case errors.As(err, new(base64.CorruptInputError)):
		return ss.reply(syntaxError("malformed base64 response"))
	case err != nil:
		ss.readFailed(err)
		return false
	}
	cfg := ss.srv.cfg
	if user != cfg.user || password != cfg.password {
		return ss.reply(Reply{Code: 535, Enhanced: "5.7.8", Text: "authentication credentials invalid"})
	}
	ss.authUser, ss.authed = user, true
	return ss.reply(Reply{Code: 235, Enhanced: "2.7.0", Text: "authentication successful"})
}

// challenge returns the decoded response of the client. If the AUTH command
// has an initial response, that is the response. Otherwise, challenge sends
// the prompt and reads the response.
func (ss *smtpSession) challenge(initial string, hasInitial bool, prompt string) (string, error) {
	resp := initial
	if !hasInitial {
		_, _ = ss.w.WriteString("334 " + base64.StdEncoding.EncodeToString([]byte(prompt)) + "\r\n")
		if err := ss.w.Flush(); err != nil {
			return "", err
		}
		line, err := ss.r.ReadLine()
		if err != nil {
			return "", err
		}
		resp = line
	}
	switch resp {
	case "*":
		return "", errAuthCanceled
	case "=":
		// RFC 4954: "=" is an empty initial response.
		return "", nil
	}
	b, err := base64.StdEncoding.DecodeString(resp)
	return string(b), err
}

func (ss *smtpSession) mail(arg string) bool {
	cfg := ss.srv.cfg
	switch {
	case !ss.greeted:
		return ss.reply(sequenceError("send EHLO first"))
	case ss.txn != nil:
		return ss.reply(sequenceError("a mail transaction is already open"))
	case cfg.requireTLS && !ss.tls:
		return ss.reply(Reply{Code: 530, Enhanced: "5.7.0", Text: "must issue a STARTTLS command first"})
	case cfg.requireAuth && !ss.authed:
		return ss.reply(Reply{Code: 530, Enhanced: "5.7.0", Text: "authentication required"})
	}
	from, params, ok := parsePath(arg, "FROM:")
	if !ok {
		return ss.reply(syntaxError("the form is MAIL FROM:<address>"))
	}
	if r, valid := checkMailParams(params, ss.authed); !valid {
		return ss.reply(r)
	}
	ctx := ss.srv.tc.Attach(ss.srv.base, ss.raw.RemoteAddr())
	txn := ss.srv.tc.Begin(ctx, &Delivery{
		Transport: "smtp",
		Envelope:  Envelope{From: from},
		Conn:      ConnInfo{TLS: ss.tls, AuthUser: ss.authUser, HELO: ss.helo},
	})
	if size, err := strconv.Atoi(params["SIZE"]); err == nil && cfg.maxSize > 0 && size > cfg.maxSize {
		return ss.reply(txn.Reject(nil, tooLarge()))
	}
	r := txn.Mail(from)
	if r.Accepted() {
		ss.txn = txn
	}
	return ss.reply(r)
}

func (ss *smtpSession) rcpt(arg string) bool {
	if ss.txn == nil {
		return ss.reply(sequenceError("send MAIL first"))
	}
	to, params, ok := parsePath(arg, "TO:")
	if !ok || to == "" {
		return ss.reply(syntaxError("the form is RCPT TO:<address>"))
	}
	if len(params) > 0 {
		return ss.reply(unknownParam(slices.Min(slices.Collect(maps.Keys(params)))))
	}
	return ss.reply(ss.txn.Rcpt(to))
}

func (ss *smtpSession) data(arg string) bool {
	txn := ss.txn
	switch {
	case arg != "":
		return ss.reply(syntaxError("DATA has no parameters"))
	case txn == nil:
		return ss.reply(sequenceError("send MAIL first"))
	}
	ss.txn = nil
	if !txn.HasRecipient() {
		return ss.reply(txn.Data(nil))
	}
	if !ss.reply(Reply{Code: 354, Text: "end data with <CR><LF>.<CR><LF>"}) {
		txn.Abort()
		return false
	}
	raw, err := readData(ss.r.R)
	if err != nil {
		txn.Abort()
		ss.readFailed(err)
		return false
	}
	msg := ss.srv.tc.ParseMessage(raw)
	if n := ss.srv.cfg.maxSize; n > 0 && len(raw) > n {
		return ss.reply(txn.Reject(msg, tooLarge()))
	}
	return ss.reply(txn.Data(msg))
}

// abort ends the open mail transaction without content.
func (ss *smtpSession) abort() {
	if ss.txn != nil {
		ss.txn.Abort()
		ss.txn = nil
	}
}

// reply sends the reply r. Each line of the text is 1 line of the reply. It
// returns false if the connection must close: after a failed write, and after
// a 421 reply, as RFC 5321 requires.
func (ss *smtpSession) reply(r Reply) bool {
	lines := strings.Split(strings.TrimRight(r.Text, "\r\n"), "\n")
	for i, line := range lines {
		// "-" marks a line that is not the last line of the reply.
		sep := "-"
		if i == len(lines)-1 {
			sep = " "
		}
		out := strconv.Itoa(r.Code) + sep
		if r.Enhanced != "" {
			out += r.Enhanced + " "
		}
		_, _ = ss.w.WriteString(out + strings.TrimRight(line, "\r") + "\r\n")
	}
	if ss.w.Flush() != nil {
		return false
	}
	if r.Code == 421 {
		ss.abort()
		return false
	}
	return true
}

// enhancedSyntax is the enhanced status code of RFC 3463 for a command with
// wrong syntax or parameters.
const enhancedSyntax = "5.5.4"

func syntaxError(text string) Reply {
	return Reply{Code: 501, Enhanced: enhancedSyntax, Text: "syntax error: " + text}
}

// checkMailParams checks the parameters of MAIL. The server knows SIZE, BODY,
// SMTPUTF8, and AUTH. Without [MaxSize], EHLO does not announce SIZE, but the
// server accepts SIZE as a server without a limit. RFC 5321 requires 555 for a
// parameter that the server does not know. The parameter AUTH of RFC 4954
// belongs to the AUTH extension, so it needs an authenticated client.
func checkMailParams(params map[string]string, authed bool) (Reply, bool) {
	for _, k := range slices.Sorted(maps.Keys(params)) {
		if r, ok := checkMailParam(k, params[k], authed); !ok {
			return r, false
		}
	}
	return Reply{}, true
}

func checkMailParam(k, v string, authed bool) (Reply, bool) {
	switch k {
	case "SIZE":
		if _, err := strconv.ParseUint(v, 10, 63); err != nil {
			return syntaxError("SIZE must be a number"), false
		}
	case "BODY":
		if !strings.EqualFold(v, "7BIT") && !strings.EqualFold(v, "8BITMIME") {
			return syntaxError("BODY must be 7BIT or 8BITMIME"), false
		}
	case "SMTPUTF8":
		if v != "" {
			return syntaxError("SMTPUTF8 has no value"), false
		}
	case "AUTH":
		if !authed {
			return unknownParam(k), false
		}
		if mailbox, ok := decodeXtext(v); !ok || mailbox != "<>" && !isMailbox(mailbox) {
			return syntaxError("AUTH must be <> or an address"), false
		}
	default:
		return unknownParam(k), false
	}
	return Reply{}, true
}

// decodeXtext decodes the xtext of RFC 3461, in which "+" and 2 upper-case
// hex digits stand for 1 byte.
func decodeXtext(s string) (string, bool) {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '+':
			if i+2 >= len(s) {
				return "", false
			}
			n, err := strconv.ParseUint(s[i+1:i+3], 16, 8)
			if err != nil || strings.ToUpper(s[i+1:i+3]) != s[i+1:i+3] {
				return "", false
			}
			b.WriteByte(byte(n))
			i += 2
		case c < '!' || c > '~' || c == '=':
			return "", false
		default:
			b.WriteByte(c)
		}
	}
	return b.String(), b.Len() > 0
}

func unknownParam(k string) Reply {
	return Reply{Code: 555, Enhanced: enhancedSyntax, Text: "parameter " + k + " is not supported"}
}

func tooLarge() Reply {
	return Reply{Code: 552, Enhanced: "5.3.4", Text: "message exceeds the maximum size"}
}

// parsePath parses the argument of MAIL or RCPT, for example
// "FROM:<a@example.com> SIZE=100". It returns the address and the
// parameters with upper-case keys. A parameter given twice keeps its last
// value.
func parsePath(arg, prefix string) (string, map[string]string, bool) {
	if len(arg) < len(prefix) || !strings.EqualFold(arg[:len(prefix)], prefix) {
		return "", nil, false
	}
	rest := strings.TrimSpace(arg[len(prefix):])
	if !strings.HasPrefix(rest, "<") {
		return "", nil, false
	}
	end := pathEnd(rest)
	if end < 0 {
		return "", nil, false
	}
	// A source route "@a,@b:" before the address is an old form. RFC 5321
	// requires the server to accept and ignore it.
	addr := rest[1:end]
	if strings.HasPrefix(addr, "@") {
		if _, after, ok := strings.Cut(addr, ":"); ok {
			addr = after
		}
	}
	params := make(map[string]string)
	for p := range strings.FieldsSeq(rest[end+1:]) {
		k, v, _ := strings.Cut(p, "=")
		params[strings.ToUpper(k)] = v
	}
	return addr, params, true
}

// pathEnd returns the index of the ">" that closes the path at the start of
// s, or -1. A ">" in a quoted local part does not close the path.
func pathEnd(s string) int {
	quoted := false
	for i := 1; i < len(s); i++ {
		switch {
		case quoted && s[i] == '\\':
			i++
		case s[i] == '"':
			// A quoted local part can open only after "<" or a source route's ":".
			quoted = !quoted && (i == 1 || s[1] == '@' && s[i-1] == ':')
		case !quoted && s[i] == '>':
			return i
		}
	}
	return -1
}

// readData reads the content of DATA up to the line "." after a CRLF. It
// removes the dot that the client adds before a line that starts with ".". It
// keeps the line endings as the client sent them.
func readData(r *bufio.Reader) ([]byte, error) {
	var out []byte
	lineStart := true
	for {
		chunk, err := r.ReadSlice('\n')
		full := errors.Is(err, bufio.ErrBufferFull)
		if err != nil && !full {
			return nil, err
		}
		if lineStart {
			if string(chunk) == ".\r\n" {
				return out, nil
			}
			if len(chunk) > 0 && chunk[0] == '.' {
				chunk = chunk[1:]
			}
		}
		out = append(out, chunk...)
		// Only a CRLF starts a line. A chunk of a long line does not end the
		// line.
		lineStart = !full && len(out) >= 2 && out[len(out)-2] == '\r' && out[len(out)-1] == '\n'
	}
}

// lingerTimeout is the time that the server end of a closed connection still
// reads from the client.
const lingerTimeout = time.Second

// smtpConn is the server end of 1 connection. After the server closes a TLS
// connection, the client can still write until the client closes its own end,
// as on a TCP connection. So a TLS client can send its close_notify alert after the
// reply to QUIT. On the in-process network, a write to a closed connection
// fails at once.
type smtpConn struct {
	net.Conn

	srv  *smtpServer
	once sync.Once
	// tls is true after the server started a TLS handshake.
	tls atomic.Bool
}

func (c *smtpConn) Close() error {
	c.once.Do(func() {
		s := c.srv
		s.tc.Forget(c.RemoteAddr())
		s.mu.Lock()
		linger := c.tls.Load() && !s.closed
		if linger {
			s.lingers.Add(1)
		} else {
			delete(s.conns, c)
		}
		s.mu.Unlock()
		if !linger {
			_ = c.Conn.Close()
			return
		}
		// A real TCP connection tells the client the end of the data.
		if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
		go func() {
			defer s.lingers.Done()
			_ = c.Conn.SetReadDeadline(time.Now().Add(lingerTimeout))
			_, _ = io.Copy(io.Discard, c.Conn)
			_ = c.Conn.Close()
			s.mu.Lock()
			delete(s.conns, c)
			s.mu.Unlock()
		}()
	})
	return nil
}

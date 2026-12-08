package parity_test

import (
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/textproto"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-sasl"
	"github.com/emersion/go-smtp"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/ext"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/x/mailenv"
)

// The SMTP scenarios compare the fake SMTP server of mailenv with
// github.com/emersion/go-smtp, a server in production use. The reply codes of
// 2 correct servers differ in details, for example 502 or 503 for a command
// in the wrong order. So the scenarios compare the class of each reply: 2xx,
// 3xx, 4xx, or 5xx. A client acts on the class.

const (
	mailHost     = "smtp.example.test"
	mailUser     = "app"
	mailPassword = "secret"
	mailMaxSize  = 64 << 10
)

// mailTarget is the server of a scenario, as the application reaches it.
type mailTarget struct {
	dial func(t *testing.T) net.Conn
	tls  *tls.Config
	// received returns the content of the messages that the server accepted.
	received func(t *testing.T) []string
}

// realMailServer starts go-smtp on loopback TCP. It offers STARTTLS with a
// certificate for mailHost, offers AUTH only after TLS, and requires AUTH for
// MAIL, as a submission server does. The backend uses the codes of RFC 4954
// for the decisions that are its own.
func realMailServer(t *testing.T) mailTarget {
	t.Helper()
	be := &smtpBackend{received: make(chan string, 8)}
	srv := smtp.NewServer(be)
	srv.Domain = mailHost
	srv.MaxMessageBytes = mailMaxSize
	srv.ReadTimeout, srv.WriteTimeout = 10*time.Second, 10*time.Second
	hello := &tls.ClientHelloInfo{ServerName: mailHost}
	srv.TLSConfig = &tls.Config{
		MinVersion:     tls.VersionTLS12,
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return ext.GetTestCertificate(hello) },
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return mailTarget{
		dial: func(t *testing.T) net.Conn {
			t.Helper()
			var d net.Dialer
			c, dialErr := d.DialContext(t.Context(), "tcp", ln.Addr().String())
			if dialErr != nil {
				t.Fatal(dialErr)
			}
			return c
		},
		tls: &tls.Config{ServerName: mailHost, RootCAs: ext.TestCertPool(), MinVersion: tls.VersionTLS12},
		received: func(*testing.T) []string {
			var out []string
			for {
				select {
				case m := <-be.received:
					out = append(out, m)
				default:
					return out
				}
			}
		},
	}
}

type smtpBackend struct {
	received chan string
}

func (b *smtpBackend) NewSession(*smtp.Conn) (smtp.Session, error) {
	return &smtpSession{b: b}, nil
}

type smtpSession struct {
	b      *smtpBackend
	authed bool
}

func (s *smtpSession) AuthMechanisms() []string { return []string{sasl.Plain} }

func (s *smtpSession) Auth(string) (sasl.Server, error) {
	return sasl.NewPlainServer(func(_, user, password string) error {
		if user != mailUser || password != mailPassword {
			return &smtp.SMTPError{Code: 535, EnhancedCode: smtp.EnhancedCode{5, 7, 8}, Message: "invalid credentials"}
		}
		s.authed = true
		return nil
	}), nil
}

func (s *smtpSession) Mail(string, *smtp.MailOptions) error {
	if !s.authed {
		return &smtp.SMTPError{Code: 530, EnhancedCode: smtp.EnhancedCode{5, 7, 0}, Message: "authentication required"}
	}
	return nil
}

func (s *smtpSession) Rcpt(string, *smtp.RcptOptions) error { return nil }

func (s *smtpSession) Data(r io.Reader) error {
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	s.b.received <- string(b)
	return nil
}

func (s *smtpSession) Reset()        {}
func (s *smtpSession) Logout() error { return nil }

// dokimeMailServer returns the fake SMTP upstream "mailer" of the session.
func dokimeMailServer(s *httpenv.Session) mailTarget {
	up := mailenv.NewMessagesAs(s).MailUpstream("mailer")
	srv := up.Server()
	return mailTarget{
		dial: func(t *testing.T) net.Conn {
			t.Helper()
			c, err := srv.DialContext(t.Context(), "tcp", srv.Addr())
			if err != nil {
				t.Fatal(err)
			}
			return c
		},
		tls: srv.TLSConfig(),
		received: func(*testing.T) []string {
			var out []string
			calls := up.Messages().Accepted().Calls()
			for i := range calls.Len() {
				d := dokime.MustExchangeOf[*mailenv.Delivery](calls.At(i))
				out = append(out, string(d.Message.Raw))
			}
			return out
		},
	}
}

// smtpDialog is a connection of a scenario. It records the class of each
// reply.
type smtpDialog struct {
	t    *testing.T
	o    *observation
	raw  net.Conn
	conn *textproto.Conn
	tgt  mailTarget
}

func openDialog(t *testing.T, o *observation, tgt mailTarget) *smtpDialog {
	t.Helper()
	raw := tgt.dial(t)
	d := &smtpDialog{t: t, o: o, raw: raw, conn: textproto.NewConn(raw), tgt: tgt}
	t.Cleanup(func() { _ = d.conn.Close() })
	d.read("greeting")
	return d
}

// read reads 1 reply and records its class. It returns the text.
func (d *smtpDialog) read(step string) string {
	d.t.Helper()
	_ = d.raw.SetReadDeadline(time.Now().Add(5 * time.Second))
	code, text, err := d.conn.ReadResponse(0)
	var protoErr textproto.ProtocolError
	switch {
	case errors.As(err, &protoErr):
		d.o.add(step, "protocol error")
	case code == 0 && err != nil:
		d.o.add(step, errorKind(err))
	default:
		d.o.add(step, fmt.Sprintf("%dxx", code/100))
	}
	return text
}

// cmd sends a command and records the class of the reply.
func (d *smtpDialog) cmd(line string) string {
	d.t.Helper()
	if err := d.conn.PrintfLine("%s", line); err != nil {
		d.t.Fatal(err)
	}
	return d.read(line)
}

// ehlo sends EHLO and records whether the server offers STARTTLS and AUTH.
func (d *smtpDialog) ehlo() {
	d.t.Helper()
	text := d.cmd("EHLO app.example")
	for _, ext := range []string{"STARTTLS", "AUTH"} {
		offered := false
		for line := range strings.SplitSeq(text, "\n") {
			offered = offered || strings.HasPrefix(strings.ToUpper(line), ext)
		}
		d.o.add(ext+" offered", offered)
	}
}

// startTLS sends STARTTLS and starts TLS on the connection.
func (d *smtpDialog) startTLS() {
	d.t.Helper()
	d.cmd("STARTTLS")
	tc := tls.Client(d.raw, d.tgt.tls)
	if err := tc.HandshakeContext(d.t.Context()); err != nil {
		d.t.Fatal(err)
	}
	d.raw, d.conn = tc, textproto.NewConn(tc)
}

// login says EHLO, starts TLS, says EHLO again, and authenticates.
func (d *smtpDialog) login() {
	d.t.Helper()
	d.ehlo()
	d.startTLS()
	d.ehlo()
	d.cmd("AUTH PLAIN " + plainAuth(mailPassword))
}

// plainAuth returns the response of AUTH PLAIN for mailUser.
func plainAuth(password string) string {
	return base64.StdEncoding.EncodeToString([]byte("\x00" + mailUser + "\x00" + password))
}

var mailScenarios = []struct { //nolint:gochecknoglobals // A table of scenarios for 1 test.
	name  string
	known divergence
	run   func(t *testing.T, tgt mailTarget) observation
}{
	{name: "auth needs TLS", run: func(t *testing.T, tgt mailTarget) observation {
		var o observation
		d := openDialog(t, &o, tgt)
		d.ehlo()
		d.cmd("AUTH PLAIN " + plainAuth(mailPassword))
		d.cmd("MAIL FROM:<a@example.test>")
		d.startTLS()
		d.ehlo()
		d.cmd("AUTH PLAIN " + plainAuth("wrong"))
		d.cmd("MAIL FROM:<a@example.test>")
		d.cmd("AUTH PLAIN " + plainAuth(mailPassword))
		d.cmd("AUTH PLAIN " + plainAuth(mailPassword))
		d.cmd("MAIL FROM:<a@example.test>")
		d.cmd("QUIT")
		return o
	}},
	{name: "commands in the wrong order", run: func(t *testing.T, tgt mailTarget) observation {
		var o observation
		d := openDialog(t, &o, tgt)
		d.cmd("MAIL FROM:<a@example.test>")
		d.login()
		d.cmd("RCPT TO:<b@example.test>")
		d.cmd("DATA")
		d.cmd("MAIL FROM:<a@example.test>")
		d.cmd("DATA")
		d.cmd("MAIL FROM:<a@example.test>")
		d.cmd("RSET")
		d.cmd("RCPT TO:<b@example.test>")
		d.cmd("STARTTLS")
		d.cmd("QUIT")
		return o
	}},
	{name: "malformed commands", run: func(t *testing.T, tgt mailTarget) observation {
		var o observation
		d := openDialog(t, &o, tgt)
		d.cmd("FOO")
		d.login()
		d.cmd("MAIL FROM:<a@example.test> NOSUCHPARAM=1")
		d.cmd("MAIL FROM:<a@example.test> SIZE=big")
		d.cmd("MAIL FROM:<a@example.test> BODY=9BIT")
		d.cmd("MAIL FROM:<a@example.test> AUTH=<>")
		d.cmd("RSET")
		d.cmd(`MAIL FROM:<a@example.test> AUTH="two+20words"@example.test`)
		d.cmd("RSET")
		d.cmd("MAIL FROM:<a@example.test> AUTH=a@")
		d.cmd("MAIL FROM:<a@example.test> BODY=8BITMIME")
		d.cmd("RCPT TO:<b@example.test> NOSUCHPARAM=1")
		d.cmd("RCPT TO:<>")
		d.cmd("RCPT TO:<b@example.test>")
		d.cmd("NOOP")
		d.cmd("QUIT")
		return o
	}},
	{
		name: "lenient syntax",
		known: divergence{
			reason: "dokime follows RFC 5321 where go-smtp is lenient: it rejects an address without angle " +
				"brackets, as Gmail does (Postfix accepts it with its default strict_rfc821_envelopes=no), " +
				"and a nested MAIL, as Gmail and Postfix do",
			steps: []string{"MAIL FROM:a@example.test", "MAIL FROM:<nested@example.test>", "RCPT TO:b@example.test"},
		},
		run: func(t *testing.T, tgt mailTarget) observation {
			var o observation
			d := openDialog(t, &o, tgt)
			d.login()
			d.cmd("MAIL FROM:a@example.test")
			d.cmd("RSET")
			d.cmd("MAIL FROM:<a@example.test>")
			d.cmd("MAIL FROM:<nested@example.test>")
			d.cmd("RCPT TO:b@example.test")
			d.cmd("QUIT")
			return o
		},
	},
	{name: "message with dots and a size limit", run: func(t *testing.T, tgt mailTarget) observation {
		var o observation
		d := openDialog(t, &o, tgt)
		d.login()
		d.cmd(fmt.Sprintf("MAIL FROM:<a@example.test> SIZE=%d", mailMaxSize+1))
		d.cmd("MAIL FROM:<a@example.test> SIZE=100")
		d.cmd("RCPT TO:<b@example.test>")
		d.cmd("DATA")
		// Dot stuffing: the client doubles a dot at the start of a line.
		d.cmd("Subject: dots\r\n\r\n..first\r\nsecond\r\n.")
		d.cmd("MAIL FROM:<a@example.test>")
		d.cmd("RCPT TO:<b@example.test>")
		d.cmd("DATA")
		// RFC 5321 limits a line to 1000 octets. So the large message has
		// many short lines.
		d.cmd("Subject: large\r\n\r\n" + strings.Repeat(strings.Repeat("x", 78)+"\r\n", mailMaxSize/80+1) + ".")
		d.cmd("QUIT")
		for i, m := range tgt.received(t) {
			o.add(fmt.Sprintf("received %d", i), fmt.Sprintf("%q", m))
		}
		return o
	}},
	{name: "pipelining", run: func(t *testing.T, tgt mailTarget) observation {
		var o observation
		d := openDialog(t, &o, tgt)
		d.login()
		if err := d.conn.PrintfLine(
			"MAIL FROM:<a@example.test>\r\nRCPT TO:<b@example.test>\r\nRCPT TO:<c@example.test>\r\nDATA",
		); err != nil {
			t.Fatal(err)
		}
		for _, step := range []string{"MAIL", "RCPT b", "RCPT c", "DATA"} {
			d.read("pipelined " + step)
		}
		d.cmd("Subject: pipelined\r\n\r\nhello\r\n.")
		d.cmd("QUIT")
		return o
	}},
	{name: "quit closes the connection", run: func(t *testing.T, tgt mailTarget) observation {
		var o observation
		d := openDialog(t, &o, tgt)
		d.cmd("EHLO app.example")
		d.cmd("QUIT")
		_ = d.raw.SetReadDeadline(time.Now().Add(5 * time.Second))
		_, err := d.raw.Read(make([]byte, 1))
		o.addErr("read after QUIT", err)
		return o
	}},
}

func TestMail(t *testing.T) {
	for _, sc := range mailScenarios {
		t.Run(sc.name, func(t *testing.T) {
			want := sc.run(t, realMailServer(t))
			var got observation
			httpenv.Run(t, nil, func(s *httpenv.Session) {
				got = sc.run(t, dokimeMailServer(s))
			}, mailenv.WithUpstream("mailer", mailenv.SMTP(mailHost+":587",
				mailenv.RequireAuth(mailUser, mailPassword), mailenv.MaxSize(mailMaxSize))))
			compare(t, want, got, sc.known)
		})
	}
}

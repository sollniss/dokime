package mailenv_test

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/textproto"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/x/mailenv"
)

func TestSMTP_ContentEndsOnlyAfterCRLF(t *testing.T) {
	plainEnv(t).Run(t, func(s *session) {
		c := openDialog(t, s)
		dialog(t, c,
			smtpStep{"EHLO app.example", 250},
			smtpStep{"MAIL FROM:<a@example.com>", 250},
			smtpStep{"RCPT TO:<b@example.com>", 250},
			smtpStep{"DATA", 354},
		)
		// The line "." after a line feed without a carriage return is content.
		if _, err := c.W.WriteString("Subject: hi\r\n\r\nfirst\n.\nsecond\r\n.\r\n"); err != nil {
			t.Fatal(err)
		}
		if err := c.W.Flush(); err != nil {
			t.Fatal(err)
		}
		if _, _, err := c.ReadResponse(250); err != nil {
			t.Fatal(err)
		}
		dialog(t, c, smtpStep{"QUIT", 221})

		s.MailUpstream("mailer").Messages().Count(1).Last().Text().Equal("first\n.\nsecond\r\n")
	})
}

func TestSMTP_RequireTLSHidesAuthBeforeTLS(t *testing.T) {
	env := newEnv(t, mailenv.WithUpstream("mailer", mailenv.SMTP("smtp.example.com:587",
		mailenv.RequireTLS(), mailenv.RequireAuth(smtpUser, smtpPassword), mailenv.AllowInsecureAuth())))
	env.Run(t, func(s *session) {
		c := openDialog(t, s)
		if ext := dialog(t, c, smtpStep{"EHLO app.example", 250}); strings.Contains(ext, "AUTH") ||
			!strings.Contains(ext, "STARTTLS") {
			t.Errorf("extensions before TLS = %q, want STARTTLS and no AUTH", ext)
		}
		dialog(t, c,
			smtpStep{"AUTH PLAIN AGFwcABzZWNyZXQ=", 538},
			smtpStep{"MAIL FROM:<a@example.com>", 530},
			smtpStep{"QUIT", 221},
		)
	})
}

func TestSMTP_ClosesAfterReply421(t *testing.T) {
	plainEnv(t).Run(t, func(s *session) {
		s.MailUpstream("mailer").On(mailenv.Recipient("b@example.com")).Handle(reply421)
		c := openDialog(t, s)
		dialog(t, c,
			smtpStep{"EHLO app.example", 250},
			smtpStep{"MAIL FROM:<a@example.com>", 250},
			smtpStep{"RCPT TO:<b@example.com>", 421},
		)
		if _, err := c.R.ReadByte(); !errors.Is(err, io.EOF) {
			t.Errorf("read after the reply 421: err = %v, want io.EOF", err)
		}
		s.MailUpstream("mailer").Await(mailenv.Rejected()).Rejected()
	})
}

func TestSMTP_ClosesAfterQuitOnTLS(t *testing.T) {
	env := newEnv(t, mailenv.WithUpstream("mailer", mailenv.SMTP("smtps.example.com:465", mailenv.ImplicitTLS())))
	env.Run(t, func(s *session) {
		srv := s.MailUpstream("mailer").Server()
		raw, err := srv.DialContext(s.Context(), "tcp", srv.Addr())
		if err != nil {
			t.Fatal(err)
		}
		conn := tlsClient(raw, srv)
		c := textproto.NewConn(conn)
		defer c.Close()
		if _, _, err = c.ReadResponse(220); err != nil {
			t.Fatal(err)
		}
		dialog(t, c, smtpStep{"QUIT", 221})
		// The client reads the end of the connection, as from a real server,
		// before it closes its own end.
		if _, err = c.R.ReadByte(); !errors.Is(err, io.EOF) {
			t.Errorf("read after QUIT: err = %v, want io.EOF", err)
		}
		if err = conn.Close(); err != nil {
			t.Errorf("close of the client: %v", err)
		}
	})
}

func TestSMTP_TimeoutClosesIdleConnection(t *testing.T) {
	plainEnv(t).RunInBubble(t, func(s *session) {
		c := openDialog(t, s)
		dialog(t, c, smtpStep{"EHLO app.example", 250})
		// The fake clock passes the timeout of the server.
		time.Sleep(6 * time.Minute)
		if _, msg, err := c.ReadResponse(421); err != nil || !strings.Contains(msg, "4.4.2") {
			t.Errorf("reply after the timeout = %q, %v, want 421 4.4.2", msg, err)
		}
		if _, err := c.R.ReadByte(); !errors.Is(err, io.EOF) {
			t.Errorf("read after the timeout: err = %v, want io.EOF", err)
		}
	})
}

func TestSMTP_TimeoutAppliesInsideContent(t *testing.T) {
	plainEnv(t).RunInBubble(t, func(s *session) {
		c := openDialog(t, s)
		dialog(t, c,
			smtpStep{"EHLO app.example", 250},
			smtpStep{"MAIL FROM:<a@example.com>", 250},
			smtpStep{"RCPT TO:<b@example.com>", 250},
			smtpStep{"DATA", 354},
		)
		if _, err := c.W.WriteString("Subject: hi\r\n"); err != nil || c.W.Flush() != nil {
			t.Fatal(err)
		}
		time.Sleep(6 * time.Minute)
		if _, _, err := c.ReadResponse(421); err != nil {
			t.Errorf("reply after the timeout: %v, want 421", err)
		}
		s.MailUpstream("mailer").Messages().Count(0)
	})
}

func TestSMTP_RejectsUnknownParameters(t *testing.T) {
	plainEnv(t).Run(t, func(s *session) {
		c := openDialog(t, s)
		dialog(t, c,
			smtpStep{"EHLO app.example", 250},
			smtpStep{"MAIL FROM:<a@example.com> NOSUCHPARAM=1", 555},
			smtpStep{"MAIL FROM:<a@example.com> SIZE=big", 501},
			smtpStep{"MAIL FROM:<a@example.com> BODY=9BIT", 501},
			smtpStep{"MAIL FROM:<a@example.com> BODY=8bitmime SMTPUTF8 SIZE=10", 250},
			smtpStep{"RCPT TO:<b@example.com> NOTIFY=NEVER", 555},
			smtpStep{"RCPT TO:<b@example.com>", 250},
			smtpStep{"QUIT", 221},
		)
	})
}

func TestSMTP_AcceptsAuthParameterAfterAuth(t *testing.T) {
	env := newEnv(t, mailenv.WithUpstream("mailer", mailenv.SMTP("smtp.example.com:587", mailenv.PlainText(),
		mailenv.RequireAuth(smtpUser, smtpPassword), mailenv.AllowInsecureAuth())))
	env.Run(t, func(s *session) {
		c := openDialog(t, s)
		dialog(t, c,
			smtpStep{"EHLO app.example", 250},
			smtpStep{"AUTH PLAIN AGFwcABzZWNyZXQ=", 235},
			smtpStep{"MAIL FROM:<a@example.com> AUTH=<>", 250},
			smtpStep{"RSET", 250},
			smtpStep{"MAIL FROM:<a@example.com> AUTH=a+2Bb@example.com", 250},
			smtpStep{"RSET", 250},
			smtpStep{"MAIL FROM:<a@example.com> AUTH=", 501},
			smtpStep{"MAIL FROM:<a@example.com> AUTH=a+ZZ@example.com", 501},
			smtpStep{"MAIL FROM:<a@example.com> AUTH=\"two+20words\"@example.com", 250},
			smtpStep{"RSET", 250},
			smtpStep{"MAIL FROM:<a@example.com> AUTH=(c)a@example.com", 501},
			smtpStep{"MAIL FROM:<a@example.com> AUTH=+3Ca@example.com+3E", 501},
			smtpStep{"MAIL FROM:<a@example.com> AUTH=a@", 501},
			smtpStep{"MAIL FROM:<a@example.com> AUTH=@example.com", 501},
			smtpStep{"MAIL FROM:<a@example.com> AUTH=a@b@example.com", 501},
			smtpStep{"MAIL FROM:<a@example.com> AUTH=+FF@example.com", 501},
			smtpStep{"MAIL FROM:<a@example.com> AUTH=+C3+A9@example.com", 250},
			smtpStep{"QUIT", 221},
		)
	})
}

func TestSMTP_PathWithQuotedLocalPartAndAddressLiteral(t *testing.T) {
	plainEnv(t).Run(t, func(s *session) {
		c := openDialog(t, s)
		dialog(t, c,
			smtpStep{"EHLO app.example", 250},
			smtpStep{`MAIL FROM:<"a>b"@example.com> SIZE=10`, 250},
			smtpStep{`RCPT TO:<"b c"@example.com>`, 250},
			smtpStep{`RCPT TO:<@relay.example:"b\">c"@example.com>`, 250},
			smtpStep{"RCPT TO:<b@[192.0.2.1]>", 250},
			smtpStep{"RCPT TO:<b@[IPv6:2001:db8::1]>", 250},
			smtpStep{"RCPT TO:<b@[iPv6:2001:db8::1]>", 250},
			smtpStep{"RCPT TO:<b@[001.09.0.255]>", 250},
			smtpStep{"RCPT TO:<b@[ipv6:::ffff:192.000.2.1]>", 250},
			smtpStep{"RCPT TO:<b@[300.0.0.1]>", 501},
			smtpStep{"RCPT TO:<b@[0000.0.0.1]>", 501},
			smtpStep{"RCPT TO:<b@[IPv6:192.0.2.1]>", 501},
			smtpStep{"RCPT TO:<b@[example.com]>", 501},
			smtpStep{"QUIT", 221},
		)
		env := s.MailUpstream("mailer").Messages().Count(1).Last().Delivery.Envelope
		if env.From != `"a>b"@example.com` {
			t.Errorf("From = %q", env.From)
		}
	})
}

func TestSMTP_RecordsMalformedRecipientOnQuit(t *testing.T) {
	const to = `"b"c"@example.com`
	plainEnv(t).Run(t, func(s *session) {
		c := openDialog(t, s)
		dialog(t, c,
			smtpStep{"EHLO app.example", 250},
			smtpStep{"MAIL FROM:<a@example.com>", 250},
			smtpStep{"RCPT TO:<" + to + ">", 501},
			smtpStep{"QUIT", 221},
		)
		d := s.MailUpstream("mailer").Messages().Count(1).Last().Delivery
		checkResult(t, d.Result, 501, []int{501})
		if !slices.Equal(d.Envelope.To, []string{to}) {
			t.Errorf("envelope recipients = %q, want only %q", d.Envelope.To, to)
		}
		if got := d.Result.Recipients; len(got) != 1 || got[0].Addr != to {
			t.Errorf("recipient results = %+v, want only %q", got, to)
		}
	})
}

func TestDirect_SendMailWithAddressLiterals(t *testing.T) {
	plainEnv(t).Run(t, func(s *session) {
		srv := s.MailUpstream("mailer").Server()
		msg := []byte("Subject: hi\r\n\r\nbody\r\n")
		if err := srv.SendMail(s.Context(), "a@[001.09.0.255]", []string{"b@[iPv6:2001:db8::1]"}, msg); err != nil {
			t.Fatal(err)
		}
	})
}

func TestSMTP_RejectsAuthParameterWithoutAuth(t *testing.T) {
	plainEnv(t).Run(t, func(s *session) {
		c := openDialog(t, s)
		dialog(t, c,
			smtpStep{"EHLO app.example", 250},
			smtpStep{"MAIL FROM:<a@example.com> AUTH=<>", 555},
			smtpStep{"QUIT", 221},
		)
	})
}

func TestSMTP_MaxSizeRejectsLargeMessage(t *testing.T) {
	plainEnv(t, mailenv.MaxSize(20)).Run(t, func(s *session) {
		c := openDialog(t, s)
		if ext := dialog(t, c, smtpStep{"EHLO app.example", 250}); !strings.Contains(ext, "SIZE 20") {
			t.Errorf("extensions = %q, want SIZE 20", ext)
		}
		// The client announces the size with MAIL.
		dialog(t, c, smtpStep{"MAIL FROM:<a@example.com> SIZE=100", 552})
		// The client announces no size.
		dialog(t, c,
			smtpStep{"MAIL FROM:<a@example.com>", 250},
			smtpStep{"RCPT TO:<b@example.com>", 250},
			smtpStep{"DATA", 354},
		)
		w := c.DotWriter()
		if _, err := w.Write([]byte("Subject: large\r\n\r\n" + strings.Repeat("x", 50) + "\r\n")); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		if _, msg, err := c.ReadResponse(552); err != nil || !strings.Contains(msg, "5.3.4") {
			t.Errorf("reply to the content = %q, %v, want 552 5.3.4", msg, err)
		}
		dialog(t, c, smtpStep{"QUIT", 221})

		msgs := s.MailUpstream("mailer").Messages().Count(2)
		msgs.At(0).Rejected()
		msgs.At(1).Rejected().Subject("large")
	})
}

func TestSMTP_OffersAuthOnlyWithCredentialsAndTLS(t *testing.T) {
	for _, tc := range []struct {
		name     string
		opts     []mailenv.SMTPOption
		wantAuth int
	}{
		{name: "without credentials", wantAuth: 503},
		{
			name:     "before STARTTLS",
			opts:     []mailenv.SMTPOption{mailenv.STARTTLS(), mailenv.RequireAuth(smtpUser, smtpPassword)},
			wantAuth: 538,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plainEnv(t, tc.opts...).Run(t, func(s *session) {
				c := openDialog(t, s)
				if ext := dialog(t, c, smtpStep{"EHLO app.example", 250}); strings.Contains(ext, "AUTH") {
					t.Errorf("extensions = %q, want no AUTH", ext)
				}
				dialog(t, c, smtpStep{"AUTH PLAIN AGFwcABzZWNyZXQ=", tc.wantAuth}, smtpStep{"QUIT", 221})
			})
		})
	}
}

func TestSMTP_AuthLogin(t *testing.T) {
	plainEnv(t, mailenv.RequireAuth(smtpUser, smtpPassword), mailenv.AllowInsecureAuth()).Run(t, func(s *session) {
		c := openDialog(t, s)
		b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
		dialog(t, c,
			smtpStep{"EHLO app.example", 250},
			// The server asks for the user name and the password.
			smtpStep{"AUTH LOGIN", 334},
			smtpStep{b64(smtpUser), 334},
			smtpStep{b64("wrong"), 535},
			// The client sends the user name with the command.
			smtpStep{"AUTH LOGIN " + b64(smtpUser), 334},
			smtpStep{b64(smtpPassword), 235},
			smtpStep{"MAIL FROM:<a@example.com>", 250},
			smtpStep{"QUIT", 221},
		)
	})
}

func TestSMTP_AuthPlainCancelAndMalformedResponse(t *testing.T) {
	plainEnv(t, mailenv.RequireAuth(smtpUser, smtpPassword), mailenv.AllowInsecureAuth()).Run(t, func(s *session) {
		c := openDialog(t, s)
		dialog(t, c,
			smtpStep{"EHLO app.example", 250},
			smtpStep{"AUTH PLAIN", 334},
			smtpStep{"*", 501},
			smtpStep{"AUTH PLAIN not-base64!", 501},
			smtpStep{"AUTH CRAM-MD5", 504},
			smtpStep{"QUIT", 221},
		)
	})
}

func TestSMTP_RemovesDotOfDotStuffedLine(t *testing.T) {
	plainEnv(t).Run(t, func(s *session) {
		srv := s.MailUpstream("mailer").Server()
		raw := []byte("Subject: dots\r\n\r\n.hidden\r\n..two\r\n")
		if err := srv.SendMail(s.Context(), "a@example.com", []string{"b@example.com"}, raw); err != nil {
			t.Fatal(err)
		}
		c := openDialog(t, s)
		dialog(t, c,
			smtpStep{"EHLO app.example", 250},
			smtpStep{"MAIL FROM:<a@example.com>", 250},
			smtpStep{"RCPT TO:<b@example.com>", 250},
			smtpStep{"DATA", 354},
		)
		w := c.DotWriter()
		if _, err := w.Write(raw); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		if _, _, err := c.ReadResponse(250); err != nil {
			t.Fatal(err)
		}
		dialog(t, c, smtpStep{"QUIT", 221})

		for _, m := range s.MailUpstream("mailer").Messages().Count(2).All() {
			m.Text().Equal(".hidden\r\n..two\r\n")
		}
	})
}

func TestSMTP_CommandsOutOfSequence(t *testing.T) {
	plainEnv(t).Run(t, func(s *session) {
		c := openDialog(t, s)
		dialog(t, c,
			smtpStep{"MAIL FROM:<a@example.com>", 503},
			smtpStep{"EHLO", 501},
			smtpStep{"EHLO app.example", 250},
			smtpStep{"RCPT TO:<b@example.com>", 503},
			smtpStep{"DATA", 503},
			smtpStep{"MAIL FROM:a@example.com", 501},
			smtpStep{"MAIL FROM:<a@example.com>", 250},
			smtpStep{"MAIL FROM:<a@example.com>", 503},
			smtpStep{"RSET", 250},
			smtpStep{"MAIL FROM:<a@example.com>", 250},
			smtpStep{"FOO", 500},
			smtpStep{"QUIT", 221},
		)
		s.MailUpstream("mailer").Messages().Count(0)
	})
}

// send is a way to give a message to the upstream "mailer".
type send func(s *session, from string, to []string, raw []byte)

// apiTransport is a transport of a test package. It uses only the exported
// API of package mailenv, as the transport of a mail provider does.
type apiTransport struct{}

func (apiTransport) ApplyUpstream(*dokime.UpstreamConfig) error {
	return errors.New("apiTransport works only with mailenv.WithUpstream")
}

func (apiTransport) ApplyTransport(c *mailenv.TransportConfig) error {
	c.OnOpen(func(_ *testing.T, tc *mailenv.TransportContext) error {
		tc.Provide(&apiClient{tc: tc})
		return nil
	})
	return nil
}

// apiClient is the value that apiTransport gives to the application.
type apiClient struct{ tc *mailenv.TransportContext }

// send gives the complete message to the upstream in 1 call.
func (c *apiClient) send(ctx context.Context, from string, to []string, raw []byte) mailenv.Reply {
	tx := c.tc.Begin(ctx, &mailenv.Delivery{Transport: "api"})
	if r := tx.Mail(from); !r.Accepted() {
		return r
	}
	for _, rcpt := range to {
		tx.Rcpt(rcpt)
	}
	return tx.Data(c.tc.ParseMessage(raw))
}

// transports returns each way to send a message. The client of the SMTP
// transport goes on after a rejected recipient. The other way is the transport
// of the test package.
func transports() map[string]send {
	return map[string]send{
		"smtp": func(s *session, from string, to []string, raw []byte) {
			c := openDialog(s.T(), s)
			dialog(s.T(), c, smtpStep{"EHLO app.example", 250})
			_, _ = c.Cmd("MAIL FROM:<%s>", from)
			if code, _, _ := c.ReadResponse(0); code != 250 {
				dialog(s.T(), c, smtpStep{"QUIT", 221})
				_, _ = c.R.ReadByte()
				return
			}
			for _, rcpt := range to {
				_, _ = c.Cmd("RCPT TO:<%s>", rcpt)
				_, _, _ = c.ReadResponse(0)
			}
			_, _ = c.Cmd("DATA")
			if code, _, _ := c.ReadResponse(0); code == 354 {
				w := c.DotWriter()
				_, _ = w.Write(raw)
				_ = w.Close()
				_, _, _ = c.ReadResponse(0)
			}
			dialog(s.T(), c, smtpStep{"QUIT", 221})
			// The server records an attempt without content when the
			// connection ends.
			_, _ = c.R.ReadByte()
		},
		"api": func(s *session, from string, to []string, raw []byte) {
			client := mailenv.ValuesOf[*apiClient](s.MailUpstream("mailer").Server())[0]
			client.send(s.Context(), from, to, raw)
		},
	}
}

func TestRules_GiveTheSameRecordOnEveryTransport(t *testing.T) {
	raw := []byte("From: a@example.com\r\nSubject: hello\r\n\r\nbody\r\n")
	for _, tc := range []struct {
		name string
		rule func(up *mailenv.Upstream)
		from string
		to   []string
		// want is the final reply, and wantRcpt the reply to each recipient.
		want     int
		wantRcpt []int
	}{
		{
			name: "no rule",
			rule: func(*mailenv.Upstream) {},
			from: "a@example.com", to: []string{"b@example.com"},
			want: 250, wantRcpt: []int{250},
		},
		{
			name: "recipient rule rejects 1 of 2",
			rule: func(up *mailenv.Upstream) {
				up.On(mailenv.Recipient("bounce@example.com")).Fail()
			},
			from: "a@example.com", to: []string{"bounce@example.com", "b@example.com"},
			want: 250, wantRcpt: []int{550, 250},
		},
		{
			name: "recipient rule rejects all",
			rule: func(up *mailenv.Upstream) {
				up.On(mailenv.Recipient("*@example.com")).Fail()
			},
			from: "a@example.com", to: []string{"b@example.com", "c@example.com"},
			want: 550, wantRcpt: []int{550, 550},
		},
		{
			name: "message rule",
			rule: func(up *mailenv.Upstream) { up.On(mailenv.Subject("hello")).FailTemporarily() },
			from: "a@example.com", to: []string{"b@example.com"},
			want: 451, wantRcpt: []int{250},
		},
		{
			name: "address without domain",
			rule: func(*mailenv.Upstream) {},
			from: "a@example.com", to: []string{"bob", "b@example.com"},
			want: 250, wantRcpt: []int{501, 250},
		},
		{
			name: "no recipient",
			rule: func(*mailenv.Upstream) {},
			from: "a@example.com",
			want: 554,
		},
	} {
		for name, send := range transports() {
			t.Run(tc.name+"/"+name, func(t *testing.T) {
				env := newEnv(t, mailenv.WithUpstream("mailer",
					mailenv.SMTP("smtp.example.com:25", mailenv.PlainText()), apiTransport{}))
				env.Run(t, func(s *session) {
					tc.rule(mailenv.UpstreamFor(s, "mailer"))
					send(s, tc.from, tc.to, raw)

					d := s.MailUpstream("mailer").Messages().Count(1).Last().Delivery
					if d.Transport != name {
						t.Errorf("Transport = %q, want %q", d.Transport, name)
					}
					checkResult(t, d.Result, tc.want, tc.wantRcpt)
				})
			})
		}
	}
}

// checkResult checks the code of the final reply and of the reply to each
// recipient.
func checkResult(t *testing.T, got mailenv.Result, want int, wantRcpt []int) {
	t.Helper()
	if got.Reply.Code != want {
		t.Errorf("final reply = %s, want the code %d", got.Reply, want)
	}
	var rcpt []int
	for _, r := range got.Recipients {
		rcpt = append(rcpt, r.Reply.Code)
	}
	if !slices.Equal(rcpt, wantRcpt) {
		t.Errorf("recipient replies = %v, want %v", rcpt, wantRcpt)
	}
}

func TestCharsetReader_ConvertsBodyAndHeaderWords(t *testing.T) {
	// The message has the text "Grüße" in the charset windows-1252, in the
	// subject and in the body.
	raw := []byte("Subject: =?windows-1252?Q?Gr=FC=DFe?=\r\n" +
		"Content-Type: text/plain; charset=windows-1252\r\n\r\nGr\xfc\xdfe\r\n")
	// The reader converts each byte to the character with the same number,
	// which is correct for these characters of windows-1252.
	reader := func(charset string, input io.Reader) (io.Reader, error) {
		if charset != "windows-1252" {
			return nil, errors.New("unknown charset " + charset)
		}
		b, err := io.ReadAll(input)
		if err != nil {
			return nil, err
		}
		return strings.NewReader(string([]rune(string(latin1(b))))), nil
	}
	env := newEnv(t, mailenv.WithUpstream("mailer",
		mailenv.SMTP("smtp.example.com:25", mailenv.PlainText()), mailenv.WithCharsetReader(reader)))
	env.Run(t, func(s *session) {
		srv := s.MailUpstream("mailer").Server()
		if err := srv.SendMail(s.Context(), "a@example.com", []string{"b@example.com"}, raw); err != nil {
			t.Fatal(err)
		}
		msg := s.MailUpstream("mailer").Messages(mailenv.Subject("Grüße")).Count(1).Last().Subject("Grüße")
		msg.Text().Equal("Grüße\r\n")
		if err := msg.Delivery.Message.ParseErr; err != nil {
			t.Errorf("ParseErr = %v", err)
		}
	})
}

// latin1 returns the UTF-8 text of bytes in which each byte is 1 character.
func latin1(b []byte) []byte {
	out := make([]rune, len(b))
	for i, c := range b {
		out[i] = rune(c)
	}
	return []byte(string(out))
}

func TestCharset_ConvertsCommonCharsetsWithoutOption(t *testing.T) {
	m := mailenv.ParseMessage([]byte("Subject: =?windows-1252?Q?Gr=FC=DFe?=\r\n" +
		"Content-Type: text/plain; charset=windows-1252\r\n\r\nGr\xfc\xdfe \x80\r\n"))
	if m.ParseErr != nil {
		t.Errorf("ParseErr = %v", m.ParseErr)
	}
	if got := m.Subject(); got != "Grüße" {
		t.Errorf("Subject = %q", got)
	}
	// The byte 0x80 is the character € only in windows-1252.
	if got := string(m.Text().Body); got != "Grüße €\r\n" {
		t.Errorf("Body = %q", got)
	}
}

func TestCharset_UnknownCharsetIsAParseError(t *testing.T) {
	m := mailenv.ParseMessage([]byte("Content-Type: text/plain; charset=x-no-such-charset\r\n\r\nGr\xfc\xdfe\r\n"))
	if m.ParseErr == nil || !strings.Contains(m.ParseErr.Error(), "x-no-such-charset") {
		t.Errorf("ParseErr = %v, want an error for the charset", m.ParseErr)
	}
	if got := string(m.Text().Body); got != "Gr\xfc\xdfe\r\n" {
		t.Errorf("Body = %q, want the text as the client sent it", got)
	}
}

func TestAttachments_SetAndContent(t *testing.T) {
	raw := []byte("From: a@example.com\r\nTo: b@example.com\r\nSubject: report\r\n" +
		"Content-Type: multipart/mixed; boundary=\"b\"\r\n\r\n" +
		"--b\r\nContent-Type: text/plain\r\n\r\nsee the files\r\n" +
		"--b\r\nContent-Type: text/csv\r\nContent-Disposition: attachment; filename=\"report.csv\"\r\n\r\nid,total\r\n1,20\r\n" +
		"--b\r\nContent-Type: application/pdf\r\nContent-Transfer-Encoding: base64\r\n" +
		"Content-Disposition: attachment; filename=\"invoice.pdf\"\r\n\r\nJVBERi0=\r\n" +
		"--b--\r\n")
	newEnv(t).Run(t, func(s *session) {
		srv := s.MailUpstream("mailer").Server()
		if err := srv.SendMail(s.Context(), "a@example.com", []string{"b@example.com"}, raw); err != nil {
			t.Fatal(err)
		}
		files := s.MailUpstream("mailer").Messages().Count(1).Last().Attachments().Count(2)
		files.At(0).Filename("report.csv").ContentType("text/csv").Contains("1,20")
		pdf := files.Named("invoice.pdf").ContentType("application/pdf")
		if got := string(pdf.Content()); got != "%PDF-" || pdf.Size() != 5 {
			t.Errorf("Content = %q, Size = %d", got, pdf.Size())
		}
		var names []string
		for _, f := range files.All() {
			names = append(names, f.Part.Filename)
		}
		if strings.Join(names, ",") != "report.csv,invoice.pdf" {
			t.Errorf("All = %v", names)
		}
	})
}

func TestAttachments_MissingFileFails(t *testing.T) {
	env := newEnv(t)
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		env.Run(t, func(s *session) {
			s.App.POST("/send").JSON(signup("alice@example.com")).Expect().Status(http.StatusAccepted)
			s.MailUpstream("mailer").Messages().Last().Attachments().Named("report.csv").Contains("x")
		})
	})
	if !failed || !strings.Contains(out, "no attachment \"report.csv\"") {
		t.Errorf("want a failure for the missing file:\n%s", out)
	}
}

func TestListenTCP_DialContextKeepsTheSpan(t *testing.T) {
	env := newEnv(t, mailenv.WithUpstream("mailer",
		mailenv.SMTP("127.0.0.1:0", mailenv.ListenTCP(), mailenv.PlainText())))
	env.Run(t, func(s *session) {
		// The test app dials with Server.DialContext, which opens a real
		// connection for the address of ListenTCP.
		req := signup("alice@example.com")
		req.NoTLS = true
		resp := s.App.POST("/send").JSON(req).Expect().Status(http.StatusAccepted)

		mailenv.SpanMessages(resp.Span()).Count(1).Last().Accepted().To("alice@example.com")
	})
}

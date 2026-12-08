package mailenv_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"
	"net/textproto"
	"strings"
	"testing"
	"time"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/netfault"
	"github.com/sollniss/dokime/x/mailenv"
)

func TestSMTP_RecordsMessageWithTLSAndAuth(t *testing.T) {
	newEnv(t).Run(t, func(s *session) {
		s.App.POST("/send").JSON(signup("alice@example.com")).Expect().Status(http.StatusAccepted)

		msg := s.MailUpstream("mailer").Messages(mailenv.Recipient("alice@example.com")).Count(1).Last()
		msg.Accepted().
			From("no-reply@acme.example").
			To("ALICE@example.com").
			Subject("Confirm your account")
		msg.Text().Contains("token=abc123")
		// The checks of htmlq decode the entities of the attribute.
		msg.HTML("a").Text("Confirm").
			HTML("a").Attr("href", "https://acme.example/confirm?token=abc123&src=mail")
		if href, _ := msg.HTML("a").Get().Attr("href"); !strings.Contains(href, "/confirm") {
			t.Errorf("href = %q", href)
		}
		if got := msg.Text().Match(`token=(\w+)`).Exists().Match(`token=(\w+)`).First().Group(1); got != "abc123" {
			t.Errorf("Group(1) = %q", got)
		}
		conn := msg.Delivery.Conn
		if !conn.TLS || conn.AuthUser != smtpUser || conn.HELO != "app.example" {
			t.Errorf("Conn = %+v", conn)
		}
	})
}

func TestDirect_SendMail(t *testing.T) {
	newEnv(t).Run(t, func(s *session) {
		req := signup("bob@example.com")
		req.Direct = true
		s.App.POST("/send").JSON(req).Expect().Status(http.StatusAccepted)

		direct := mailenv.Where("direct", func(d *mailenv.Delivery) bool { return d.Transport == "direct" })
		s.MailUpstream("mailer").Messages(direct).Count(1).
			Last().Accepted().Subject("Confirm your account")
	})
}

func TestSpanMessages_BelongToTheRequest(t *testing.T) {
	newEnv(t).Run(t, func(s *session) {
		first := s.App.POST("/send").JSON(signup("a@example.com")).Expect().Status(http.StatusAccepted)
		second := s.App.POST("/send").JSON(signup("b@example.com")).Expect().Status(http.StatusAccepted)

		mailenv.SpanMessages(first.Span()).Count(1).Last().To("a@example.com")
		mailenv.SpanMessages(second.Span()).Count(1).Last().To("b@example.com")
		s.Outbox().Messages().Count(2)
	})
}

func TestRule_RejectsOneRecipient(t *testing.T) {
	newEnv(t).Run(t, func(s *session) {
		s.MailUpstream("mailer").On(mailenv.Recipient("bounce@example.com")).Fail()

		req := signup("alice@example.com")
		req.To = append(req.To, "bounce@example.com")
		s.App.POST("/send").JSON(req).Expect().Status(http.StatusAccepted)

		msg := s.MailUpstream("mailer").Messages(mailenv.Recipient("bounce@example.com")).Count(1).Last().Accepted()
		rs := msg.Delivery.Result.Recipients
		if len(rs) != 2 || !rs[0].Reply.Accepted() || rs[1].Reply.Accepted() {
			t.Errorf("Recipients = %+v", rs)
		}
	})
}

func TestRule_RecordsAttemptWithoutAcceptedRecipient(t *testing.T) {
	for _, direct := range []bool{false, true} {
		t.Run(map[bool]string{false: "smtp", true: "direct"}[direct], func(t *testing.T) {
			newEnv(t).Run(t, func(s *session) {
				s.MailUpstream("mailer").On(mailenv.Recipient("*@blocked.example")).Fail()

				req := signup("x@blocked.example")
				req.Direct = direct
				s.App.POST("/send").JSON(req).Expect().Status(http.StatusBadGateway)

				s.MailUpstream("mailer").Messages().Count(1).Rejected().Count(1).Last().Rejected()
			})
		})
	}
}

func TestRule_TimesThenRetrySucceeds(t *testing.T) {
	newEnv(t).Run(t, func(s *session) {
		s.MailUpstream("mailer").On().Times(1).FailTemporarily()

		req := signup("alice@example.com")
		req.Retries = 1
		s.App.POST("/send").JSON(req).Expect().Status(http.StatusAccepted)

		all := s.MailUpstream("mailer").Messages(mailenv.Recipient("alice@example.com")).Count(2)
		all.Accepted().Count(1)
		all.Rejected().Count(1).Last().Rejected().Subject("Confirm your account")
	})
}

func TestRule_MessageRuleAppliesAfterData(t *testing.T) {
	newEnv(t).Run(t, func(s *session) {
		var stage string
		s.MailUpstream("mailer").On(mailenv.Subject("*spam*")).Handle(
			func(_ *testing.T, _ context.Context, d *mailenv.Delivery) mailenv.Reply {
				stage = d.Message.Subject()
				return mailenv.Reply{Code: 554, Enhanced: "5.7.1", Text: "rejected"}
			})

		req := signup("alice@example.com")
		req.Subject = "Buy spam now"
		s.App.POST("/send").JSON(req).Expect().Status(http.StatusBadGateway)
		if stage != "Buy spam now" {
			t.Errorf("the handler saw the subject %q", stage)
		}
		s.MailUpstream("mailer").Messages().Count(1).Last().Rejected()
	})
}

func TestRule_EndsWithSubSession(t *testing.T) {
	newEnv(t).Run(t, func(s *session) {
		s.Run("blocked", func(_ *testing.T, s *session) {
			s.MailUpstream("mailer").On().Fail()
			s.App.POST("/send").JSON(signup("a@example.com")).Expect().Status(http.StatusBadGateway)
		})
		s.App.POST("/send").JSON(signup("b@example.com")).Expect().Status(http.StatusAccepted)
		s.MailUpstream("mailer").Messages().Count(2).Accepted().Count(1)
	})
}

func TestRule_RateLimitClosesConnection(t *testing.T) {
	newEnv(t).Run(t, func(s *session) {
		s.MailUpstream("mailer").On(mailenv.Recipient("alice@example.com")).Handle(reply421)
		s.App.POST("/send").JSON(signup("alice@example.com")).Expect().Status(http.StatusBadGateway)
		s.MailUpstream("mailer").Messages().Count(1).Last().Rejected()
	})
}

func TestSMTP_RequireAuthRejectsWrongPassword(t *testing.T) {
	newEnv(t).Run(t, func(s *session) {
		req := signup("alice@example.com")
		req.Password = "wrong"
		s.App.POST("/send").JSON(req).Expect().Status(http.StatusBadGateway)
		s.MailUpstream("mailer").Messages().None()
	})
}

func TestSMTP_RequireAuthRejectsMailWithoutAuth(t *testing.T) {
	newEnv(t).Run(t, func(s *session) {
		req := signup("alice@example.com")
		req.NoTLS = true
		s.App.POST("/send").JSON(req).Expect().Status(http.StatusBadGateway)
		s.MailUpstream("mailer").Messages().None()
	})
}

func TestSMTP_StartTLSOnIPAddress(t *testing.T) {
	// A client that dials an IP address sends no server name, so the server
	// selects the certificate by the address of its endpoint.
	env := newEnv(t, mailenv.WithUpstream("mailer", mailenv.SMTP("10.0.0.5:587")))
	env.Run(t, func(s *session) {
		s.App.POST("/send").JSON(signup("alice@example.com")).Expect().Status(http.StatusAccepted)

		msg := s.MailUpstream("mailer").Messages().Count(1).Last().Accepted()
		if !msg.Delivery.Conn.TLS {
			t.Error("the delivery must record TLS")
		}
	})
}

func TestSMTP_ImplicitTLS(t *testing.T) {
	env := newEnv(t, mailenv.WithUpstream("mailer",
		mailenv.SMTP("smtps.example.com:465", mailenv.ImplicitTLS()),
	))
	env.Run(t, func(s *session) {
		ctx := s.Context()
		srv := s.MailUpstream("mailer").Server()
		raw, err := srv.DialContext(ctx, "tcp", srv.Addr())
		if err != nil {
			t.Fatal(err)
		}
		conn := tlsClient(raw, srv)
		c := textproto.NewConn(conn)
		defer c.Close()
		if _, _, err = c.ReadResponse(220); err != nil {
			t.Fatal(err)
		}
		for _, step := range []struct {
			cmd  string
			code int
		}{
			{"EHLO test", 250}, {"MAIL FROM:<a@example.com>", 250}, {"RCPT TO:<b@example.com>", 250}, {"DATA", 354},
		} {
			if _, err = c.Cmd("%s", step.cmd); err != nil {
				t.Fatal(err)
			}
			if _, _, err = c.ReadResponse(step.code); err != nil {
				t.Fatalf("%s: %v", step.cmd, err)
			}
		}
		w := c.DotWriter()
		_, _ = w.Write([]byte("Subject: hi\r\n\r\n.leading dot\r\n"))
		_ = w.Close()
		if _, _, err = c.ReadResponse(250); err != nil {
			t.Fatal(err)
		}
		_, _ = c.Cmd("QUIT")
		_, _, _ = c.ReadResponse(221)

		msg := s.MailUpstream("mailer").Messages().Count(1).Last().Subject("hi")
		msg.Text().Equal(".leading dot\r\n")
		if !msg.Delivery.Conn.TLS {
			t.Error("the delivery must record TLS")
		}
	})
}

func TestAwait_WaitsForAsyncMailInBubble(t *testing.T) {
	newEnv(t).RunInBubble(t, func(s *session) {
		req := signup("alice@example.com")
		req.Async = true
		s.App.POST("/send").JSON(req).Expect().Status(http.StatusAccepted)

		s.MailUpstream("mailer").Await(mailenv.Recipient("alice@example.com"), mailenv.Subject("Confirm*")).Accepted()
	})
}

func TestAwait_TimeoutListsRecordedMessages(t *testing.T) {
	env := newEnv(t)
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		env.RunInBubble(t, func(s *session) {
			s.App.POST("/send").JSON(signup("alice@example.com")).Expect().Status(http.StatusAccepted)
			s.MailUpstream("mailer").Await(mailenv.Recipient("bob@example.com"))
		})
	})
	if !failed {
		t.Fatal("Await must fail")
	}
	for _, want := range []string{"no message matches recipient=bob@example.com", `alice@example.com "Confirm your account"`} {
		if !strings.Contains(out, want) {
			t.Errorf("the failure must contain %q:\n%s", want, out)
		}
	}
}

func TestBcc_IsEnvelopeRecipientOutsideHeaders(t *testing.T) {
	newEnv(t).Run(t, func(s *session) {
		req := signup("alice@example.com")
		req.To = append(req.To, "audit@acme.example")
		req.HeaderTo = []string{"alice@example.com"}
		req.Direct = true
		s.App.POST("/send").JSON(req).Expect().Status(http.StatusAccepted)

		s.MailUpstream("mailer").Messages(mailenv.Bcc("audit@acme.example")).Count(1).
			Last().Bcc("audit@acme.example").To("alice@example.com")
		s.MailUpstream("mailer").Messages(mailenv.To("audit@acme.example")).None()
	})
}

func TestOutbox_SeesEveryUpstream(t *testing.T) {
	env := newEnv(t,
		mailenv.WithUpstream("mailer", mailenv.SMTP("smtp.example.com:587")),
		mailenv.WithUpstream("marketing", mailenv.SMTP("smtp.news.example:25", mailenv.PlainText()),
			dokime.WithAliases("news")),
	)
	env.Run(t, func(s *session) {
		s.App.POST("/send").JSON(signup("a@example.com")).Expect().Status(http.StatusAccepted)
		req := signup("b@example.com")
		req.Upstream = "news"
		s.App.POST("/send").JSON(req).Expect().Status(http.StatusAccepted)

		s.Outbox().Messages().Count(2)
		if s.MailUpstream("news").Messages().Count(1).Last().To("b@example.com").Delivery.Conn.TLS {
			t.Error("the plain-text upstream must record no TLS")
		}
		s.MailUpstream("mailer").Messages(mailenv.Recipient("b@example.com")).None()
	})
}

func TestFailure_ShowsDeliveryDetail(t *testing.T) {
	env := newEnv(t)
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		env.Run(t, func(s *session) {
			s.App.POST("/send").JSON(signup("alice@example.com")).Expect().Status(http.StatusAccepted)
			s.MailUpstream("mailer").Messages().Last().Subject("Welcome").Text()
		})
	})
	if !failed {
		t.Fatal("Subject must fail")
	}
	for _, want := range []string{
		`Subject: assert: got "Confirm your account", want "Welcome"`,
		"--- mail ---",
		"envelope: from <no-reply@acme.example> to <alice@example.com>",
		"result: 250 2.0.0 OK",
		"multipart/alternative",
		"text/html",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the failure must contain %q:\n%s", want, out)
		}
	}
	if n := strings.Count(out, "assert:"); n != 1 {
		t.Errorf("want 1 failure, got %d:\n%s", n, out)
	}
}

func TestFailure_MissingPart(t *testing.T) {
	env := newEnv(t)
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		env.Run(t, func(s *session) {
			req := signup("alice@example.com")
			req.HTML = ""
			s.App.POST("/send").JSON(req).Expect().Status(http.StatusAccepted)
			s.MailUpstream("mailer").Messages().Last().HTML("a").Exists()
		})
	})
	if !failed || !strings.Contains(out, "the message has no text/html part") {
		t.Errorf("want a failure for the missing part:\n%s", out)
	}
}

func TestSendMail_ErrorIsTextprotoError(t *testing.T) {
	newEnv(t).Run(t, func(s *session) {
		s.MailUpstream("mailer").On(mailenv.Recipient("x@example.com")).Fail()
		err := s.MailUpstream("mailer").Server().SendMail(s.Context(), "a@example.com", []string{"x@example.com"},
			[]byte("Subject: hi\r\n\r\nbody\r\n"))
		var te *textproto.Error
		if !errors.As(err, &te) || te.Code != 550 {
			t.Fatalf("err = %#v", err)
		}
	})
}

func TestWithUpstream_RejectsBadAddress(t *testing.T) {
	_, err := dokime.NewCustomEnvironment(func(*testing.T, *dokime.FactoryContext) *session {
		return &session{}
	}, mailenv.WithUpstream("mailer", mailenv.SMTP("smtp.example.com")))
	if err == nil || !strings.Contains(err.Error(), "host:port") {
		t.Fatalf("err = %v", err)
	}
}

func TestWithUpstream_RejectsTransportThatCannotDeliver(t *testing.T) {
	tests := []struct {
		name string
		opts []mailenv.SMTPOption
		want string
	}{
		{
			"RequireTLS with PlainText",
			[]mailenv.SMTPOption{mailenv.PlainText(), mailenv.RequireTLS()},
			"RequireTLS needs TLS",
		},
		{
			"RequireAuth with PlainText",
			[]mailenv.SMTPOption{mailenv.PlainText(), mailenv.RequireAuth(smtpUser, smtpPassword)},
			"needs AllowInsecureAuth",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := dokime.NewCustomEnvironment(func(*testing.T, *dokime.FactoryContext) *session {
				return &session{}
			}, mailenv.WithUpstream("mailer", mailenv.SMTP("smtp.example.com:25", tt.opts...)))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestReceived_UsesFakeClock(t *testing.T) {
	newEnv(t).RunInBubble(t, func(s *session) {
		start := time.Now()
		s.Advance(time.Hour)
		req := signup("alice@example.com")
		req.Direct = true
		s.App.POST("/send").JSON(req).Expect().Status(http.StatusAccepted)
		got := s.MailUpstream("mailer").Messages().Last().Delivery.Received
		if got.Sub(start) != time.Hour {
			t.Errorf("Received = %v after the start, want 1h", got.Sub(start))
		}
	})
}

func TestNetfault_OutageFailsTheDial(t *testing.T) {
	env := newEnv(t,
		mailenv.WithUpstream("mailer", mailenv.SMTP("smtp.example.com:587")),
		netfault.WithFaults("mailer"),
	)
	env.Run(t, func(s *session) {
		outage := netfault.NetworkFor(s, "mailer").Down()
		s.App.POST("/send").JSON(signup("alice@example.com")).Expect().Status(http.StatusBadGateway)
		outage.Restore()
		s.App.POST("/send").JSON(signup("alice@example.com")).Expect().Status(http.StatusAccepted)
		s.MailUpstream("mailer").Messages().Count(1)
	})
}

func TestFailure_ShowsHTMLWithoutTextPart(t *testing.T) {
	env := newEnv(t)
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		env.Run(t, func(s *session) {
			// The raw message has only an HTML part.
			err := s.MailUpstream("mailer").Server().SendMail(s.Context(), "a@example.com", []string{"b@example.com"},
				[]byte("Subject: html only\r\nContent-Type: text/html\r\n\r\n<p>Total 36.00</p>\r\n"))
			if err != nil {
				t.Fatal(err)
			}
			s.MailUpstream("mailer").Messages(mailenv.Subject("html only")).Last().Subject("other")
		})
	})
	if !failed || !strings.Contains(out, "html:\n          <p>Total 36.00</p>") {
		t.Errorf("the failure must show the HTML part:\n%s", out)
	}
}

func TestRule_ReplyWithSeveralLines(t *testing.T) {
	env := newEnv(t, mailenv.WithUpstream("mailer", mailenv.SMTP("smtp.example.com:25", mailenv.PlainText())))
	env.Run(t, func(s *session) {
		srv := s.MailUpstream("mailer").Server()
		s.MailUpstream("mailer").On(mailenv.Recipient("b@example.com")).Handle(
			func(*testing.T, context.Context, *mailenv.Delivery) mailenv.Reply {
				return mailenv.Reply{Code: 550, Enhanced: "5.7.1", Text: "line one\nline two"}
			})

		conn, err := srv.DialContext(s.Context(), "tcp", srv.Addr())
		if err != nil {
			t.Fatal(err)
		}
		c := textproto.NewConn(conn)
		defer c.Close()
		if _, _, err = c.ReadResponse(220); err != nil {
			t.Fatal(err)
		}
		for _, step := range []struct {
			cmd  string
			code int
			want string
		}{
			{"EHLO test", 250, ""},
			{"MAIL FROM:<a@example.com>", 250, ""},
			// Each line of the text is 1 line of the reply, with the enhanced code.
			{"RCPT TO:<b@example.com>", 550, "5.7.1 line one\n5.7.1 line two"},
			// The next command gets its own reply.
			{"NOOP", 250, ""},
		} {
			if _, err = c.Cmd("%s", step.cmd); err != nil {
				t.Fatal(err)
			}
			_, msg, respErr := c.ReadResponse(step.code)
			if respErr != nil {
				t.Fatalf("%s: %v", step.cmd, respErr)
			}
			if step.want != "" && msg != step.want {
				t.Errorf("%s: reply text = %q, want %q", step.cmd, msg, step.want)
			}
		}
		_, _ = c.Cmd("QUIT")
		_, _, _ = c.ReadResponse(221)
	})
}

func TestRule_HandleWithInvalidCodeFailsTheTest(t *testing.T) {
	env := newEnv(t)
	var sendErr error
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		env.Run(t, func(s *session) {
			s.MailUpstream("mailer").On().Handle(func(*testing.T, context.Context, *mailenv.Delivery) mailenv.Reply {
				return mailenv.Reply{Code: 99}
			})
			srv := s.MailUpstream("mailer").Server()
			sendErr = srv.SendMail(s.Context(), "a@example.com", []string{"b@example.com"},
				[]byte("Subject: hi\r\n\r\nhello\r\n"))
		})
	})
	if !failed || !strings.Contains(out, "the reply code must be 0 or between 200 and 599, got 99") {
		t.Errorf("want a failure for the reply code:\n%s", out)
	}
	var te *textproto.Error
	if !errors.As(sendErr, &te) || te.Code != 451 {
		t.Errorf("err = %v, want the reply 451", sendErr)
	}
}

func TestRule_RecordsRecipientRejectionWhenDataFollows(t *testing.T) {
	// Some clients send DATA also after the server rejected every recipient.
	env := newEnv(t, mailenv.WithUpstream("mailer", mailenv.SMTP("smtp.example.com:25", mailenv.PlainText())))
	env.Run(t, func(s *session) {
		srv := s.MailUpstream("mailer").Server()
		s.MailUpstream("mailer").On(mailenv.Recipient("*@blocked.example")).Fail()

		conn, err := srv.DialContext(s.Context(), "tcp", srv.Addr())
		if err != nil {
			t.Fatal(err)
		}
		c := textproto.NewConn(conn)
		defer c.Close()
		if _, _, err = c.ReadResponse(220); err != nil {
			t.Fatal(err)
		}
		for _, step := range []struct {
			cmd  string
			code int
		}{
			{"EHLO test", 250}, {"MAIL FROM:<a@example.com>", 250}, {"RCPT TO:<x@blocked.example>", 550},
			{"DATA", 554}, {"QUIT", 221},
		} {
			if _, err = c.Cmd("%s", step.cmd); err != nil {
				t.Fatal(err)
			}
			if _, _, err = c.ReadResponse(step.code); err != nil {
				t.Fatalf("%s: %v", step.cmd, err)
			}
		}

		// The server records the attempt at DATA, with the reply to the
		// recipient.
		d := s.MailUpstream("mailer").Messages().Count(1).Last().Rejected().Delivery
		if d.Result.Reply.Code != 550 {
			t.Errorf("final reply = %s, want 550", d.Result.Reply)
		}
	})
}

func TestRule_AcceptKeepsRejectionOfAnotherStage(t *testing.T) {
	newEnv(t).Run(t, func(s *session) {
		up := s.MailUpstream("mailer")
		up.On(mailenv.Recipient("x@blocked.example")).Fail()
		// The rule accepts the complete message. The server rejects the
		// recipient before the message arrives, so the recipient stays
		// rejected.
		up.On().Accept()

		s.App.POST("/send").JSON(signup("x@blocked.example")).Expect().Status(http.StatusBadGateway)

		up.Messages().Count(1).Last().Rejected()
	})
}

func TestRule_AcceptCancelsOlderRuleOfItsStage(t *testing.T) {
	newEnv(t).Run(t, func(s *session) {
		up := s.MailUpstream("mailer")
		up.On(mailenv.Recipient("*@example.com")).Fail()
		up.On(mailenv.Recipient("alice@example.com")).Accept()

		s.App.POST("/send").JSON(signup("alice@example.com")).Expect().Status(http.StatusAccepted)

		up.Messages().Count(1).Last().Accepted()
	})
}

func TestRule_TimesCountsOnlyAnsweredDeliveries(t *testing.T) {
	newEnv(t).Run(t, func(s *session) {
		srv := s.MailUpstream("mailer").Server()
		// The function answers only the messages with the subject "fail".
		s.MailUpstream("mailer").On().Times(1).Handle(
			func(_ *testing.T, _ context.Context, d *mailenv.Delivery) mailenv.Reply {
				if d.Message.Subject() != "fail" {
					return mailenv.Reply{}
				}
				return mailenv.Reply{Code: 451, Enhanced: "4.3.0", Text: "try again"}
			})
		send := func(subject string) error {
			return srv.SendMail(s.Context(), "a@example.com", []string{"b@example.com"},
				[]byte("Subject: "+subject+"\r\n\r\nhello\r\n"))
		}

		if err := send("pass"); err != nil {
			t.Errorf("a message that the function does not answer: %v", err)
		}
		var te *textproto.Error
		if err := send("fail"); !errors.As(err, &te) || te.Code != 451 {
			t.Errorf("the first answered message: err = %v, want the reply 451", err)
		}
		if err := send("fail"); err != nil {
			t.Errorf("a message after the limit: %v", err)
		}
	})
}

func TestSMTP_CertificateIsForServerHost(t *testing.T) {
	env := newEnv(t, mailenv.WithUpstream("mailer",
		mailenv.SMTP("smtps.example.com:465", mailenv.ImplicitTLS()),
	))
	env.Run(t, func(s *session) {
		srv := s.MailUpstream("mailer").Server()
		raw, err := srv.DialContext(s.Context(), "tcp", srv.Addr())
		if err != nil {
			t.Fatal(err)
		}
		cfg := srv.TLSConfig()
		cfg.ServerName = "other.example.com"
		conn := tls.Client(raw, cfg)
		defer conn.Close()
		var hostErr x509.HostnameError
		if err = conn.HandshakeContext(s.Context()); !errors.As(err, &hostErr) {
			t.Errorf("handshake for another name: %v, want an x509.HostnameError", err)
		}
	})
}

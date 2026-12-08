package mailenv_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/http"
	"net/smtp"
	"net/textproto"
	"strings"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/x/mailenv"
)

type session struct {
	dokime.SessionBase[*session]
	mailenv.MailMixin

	App httpenv.App
}

// sendReq is the request to the test application to send 1 message.
type sendReq struct {
	Upstream string   `json:"upstream,omitempty"`
	From     string   `json:"from"`
	To       []string `json:"to"`
	// HeaderTo is the To header. Without it, the To header lists To.
	HeaderTo []string `json:"headerTo,omitempty"`
	Subject  string   `json:"subject"`
	Text     string   `json:"text,omitempty"`
	HTML     string   `json:"html,omitempty"`
	// Retries is the number of retries after a temporary failure.
	Retries int  `json:"retries,omitempty"`
	Async   bool `json:"async,omitempty"`
	Direct  bool `json:"direct,omitempty"`
	// Password replaces the password of the AUTH command.
	Password string `json:"password,omitempty"`
	// NoTLS skips STARTTLS.
	NoTLS bool `json:"noTLS,omitempty"`
}

const (
	smtpUser     = "app"
	smtpPassword = "secret"
)

// newMailApp returns the test app. It sends each message of POST /send to the
// mail upstream of the request.
func newMailApp(c *dokime.FactoryContext) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /send", func(w http.ResponseWriter, r *http.Request) {
		var req sendReq
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		name := req.Upstream
		if name == "" {
			name = "mailer"
		}
		srv := mailenv.ServerFor(c, name)
		if req.Async {
			go func() { _ = sendWithRetries(context.WithoutCancel(r.Context()), srv, req) }()
			w.WriteHeader(http.StatusAccepted)
			return
		}
		if err := sendWithRetries(r.Context(), srv, req); err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	})
	return mux
}

// sendWithRetries sends the message and retries after a temporary failure.
func sendWithRetries(ctx context.Context, srv *mailenv.Server, req sendReq) error {
	var err error
	for range req.Retries + 1 {
		if req.Direct {
			err = srv.SendMail(ctx, req.From, req.To, buildMessage(req))
		} else {
			err = sendSMTP(ctx, srv, req)
		}
		var te *textproto.Error
		if !errors.As(err, &te) || te.Code/100 != 4 {
			return err
		}
	}
	return err
}

// sendSMTP sends the message with net/smtp. If the server accepts another
// recipient, sendSMTP continues after a rejected recipient.
func sendSMTP(ctx context.Context, srv *mailenv.Server, req sendReq) error {
	c, err := openSMTP(ctx, srv, req)
	if err != nil {
		return err
	}
	defer c.Close()
	if err = c.Mail(req.From); err != nil {
		_ = c.Quit()
		return err
	}
	var rcptErr error
	accepted := 0
	for _, to := range req.To {
		if rcptErr = c.Rcpt(to); rcptErr == nil {
			accepted++
		}
	}
	if accepted == 0 {
		_ = c.Quit()
		return rcptErr
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err = w.Write(buildMessage(req)); err != nil {
		return err
	}
	if err = w.Close(); err != nil {
		_ = c.Quit()
		return err
	}
	return c.Quit()
}

// openSMTP dials the upstream, says hello, starts TLS, and authenticates if
// the server offers AUTH. It authenticates only after STARTTLS, as net/smtp
// requires.
func openSMTP(ctx context.Context, srv *mailenv.Server, req sendReq) (*smtp.Client, error) {
	conn, err := srv.DialContext(ctx, "tcp", srv.Addr())
	if err != nil {
		return nil, err
	}
	c, err := smtp.NewClient(conn, srv.Host())
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	if err = c.Hello("app.example"); err != nil {
		_ = c.Close()
		return nil, err
	}
	if ok, _ := c.Extension("STARTTLS"); !ok || req.NoTLS {
		return c, nil
	}
	if err = c.StartTLS(srv.TLSConfig()); err != nil {
		_ = c.Close()
		return nil, err
	}
	if ok, _ := c.Extension("AUTH"); !ok {
		return c, nil
	}
	password := smtpPassword
	if req.Password != "" {
		password = req.Password
	}
	if err = c.Auth(smtp.PlainAuth("", smtpUser, password, srv.Host())); err != nil {
		_ = c.Close()
		return nil, err
	}
	return c, nil
}

func buildMessage(req sendReq) []byte {
	var b bytes.Buffer
	to := req.HeaderTo
	if to == nil {
		to = req.To
	}
	fmt.Fprintf(&b, "From: %s\r\nTo: %s\r\nSubject: %s\r\nMIME-Version: 1.0\r\n",
		req.From, strings.Join(to, ", "), mime.QEncoding.Encode("utf-8", req.Subject))
	if req.HTML == "" {
		fmt.Fprintf(&b, "Content-Type: text/plain; charset=utf-8\r\n\r\n%s\r\n", req.Text)
		return b.Bytes()
	}
	b.WriteString("Content-Type: multipart/alternative; boundary=\"b1\"\r\n\r\n")
	fmt.Fprintf(&b, "--b1\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n%s\r\n", req.Text)
	b.WriteString(
		"--b1\r\nContent-Type: text/html; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n",
	)
	qp := quotedprintable.NewWriter(&b)
	_, _ = qp.Write([]byte(req.HTML))
	_ = qp.Close()
	b.WriteString("\r\n--b1--\r\n")
	return b.Bytes()
}

func newEnv(t *testing.T, opts ...dokime.EnvironmentOption) *dokime.EnvironmentOf[*session] {
	t.Helper()
	if len(opts) == 0 {
		opts = []dokime.EnvironmentOption{mailenv.WithUpstream("mailer",
			mailenv.SMTP("smtp.example.com:587", mailenv.RequireAuth(smtpUser, smtpPassword)),
		)}
	}
	env, err := dokime.NewCustomEnvironment(func(_ *testing.T, c *dokime.FactoryContext) *session {
		return &session{App: httpenv.NewApp(c, newMailApp(c))}
	}, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func signup(to string) sendReq {
	return sendReq{
		From:    "no-reply@acme.example",
		To:      []string{to},
		Subject: "Confirm your account",
		Text:    "Open https://acme.example/confirm?token=abc123 to confirm.",
		HTML:    `<p><a href="https://acme.example/confirm?token=abc123&amp;src=mail">Confirm</a></p>`,
	}
}

func tlsClient(raw net.Conn, srv *mailenv.Server) net.Conn {
	return tls.Client(raw, srv.TLSConfig())
}

// smtpStep is 1 command of an SMTP client and the code of the reply that the
// test expects.
type smtpStep struct {
	cmd  string
	code int
}

// plainEnv returns an environment with an SMTP upstream without TLS, for a
// test that writes the SMTP commands itself.
func plainEnv(t *testing.T, opts ...mailenv.SMTPOption) *dokime.EnvironmentOf[*session] {
	t.Helper()
	opts = append([]mailenv.SMTPOption{mailenv.PlainText()}, opts...)
	return newEnv(t, mailenv.WithUpstream("mailer", mailenv.SMTP("smtp.example.com:25", opts...)))
}

// openDialog dials the upstream and reads the first reply of the server.
func openDialog(t *testing.T, s *session) *textproto.Conn {
	t.Helper()
	// In a bubble, the test of the session is the test in the bubble.
	t = s.T()
	srv := s.MailUpstream("mailer").Server()
	conn, err := srv.DialContext(s.Context(), "tcp", srv.Addr())
	if err != nil {
		t.Fatal(err)
	}
	c := textproto.NewConn(conn)
	t.Cleanup(func() { _ = c.Close() })
	if _, _, err = c.ReadResponse(220); err != nil {
		t.Fatal(err)
	}
	return c
}

// dialog sends each command and checks the code of its reply. It returns the
// text of the last reply.
func dialog(t *testing.T, c *textproto.Conn, steps ...smtpStep) string {
	t.Helper()
	var last string
	for _, step := range steps {
		if _, err := c.Cmd("%s", step.cmd); err != nil {
			t.Fatal(err)
		}
		_, msg, err := c.ReadResponse(step.code)
		if err != nil {
			t.Fatalf("%s: %v", step.cmd, err)
		}
		last = msg
	}
	return last
}

// reply421 answers a delivery with the reply 421, after which an SMTP server
// closes the connection.
//
//nolint:revive // The parameters of mailenv.HandleFunc.
func reply421(*testing.T, context.Context, *mailenv.Delivery) mailenv.Reply {
	return mailenv.Reply{Code: 421, Enhanced: "4.7.0", Text: "too many messages"}
}

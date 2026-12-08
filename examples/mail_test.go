package examples_test

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/smtp"
	"net/url"
	"sync"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/x/mailenv"
)

// smtpMailer is the mail client of the example application. In production, it
// dials the mail server with a [net.Dialer] and the default TLS configuration.
type smtpMailer struct {
	addr string
	dial func(ctx context.Context, network, addr string) (net.Conn, error)
	tls  *tls.Config
}

func (m smtpMailer) send(ctx context.Context, to, subject, html string) error {
	conn, err := m.dial(ctx, "tcp", m.addr)
	if err != nil {
		return err
	}
	host, _, _ := net.SplitHostPort(m.addr)
	c, err := smtp.NewClient(conn, host)
	if err != nil {
		_ = conn.Close()
		return err
	}
	defer c.Close()
	if err = c.StartTLS(m.tls); err != nil {
		return err
	}
	if err = c.Auth(smtp.PlainAuth("", "app", "secret", host)); err != nil {
		return err
	}
	if err = c.Mail("no-reply@app.example"); err != nil {
		return err
	}
	if err = c.Rcpt(to); err != nil {
		return err
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "From: no-reply@app.example\r\nTo: %s\r\nSubject: %s\r\n"+
		"Content-Type: text/html; charset=utf-8\r\n\r\n%s\r\n", to, subject, html)
	if err != nil {
		return err
	}
	if err = w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

// newMailSignupHandler sends a mail with a token for POST /signup and
// accepts the token of the mail for GET /confirm.
func newMailSignupHandler(m smtpMailer) http.Handler {
	var mu sync.Mutex
	tokens := map[string]bool{}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /signup", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Email string `json:"email"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		token := fmt.Sprintf("t%d", len(req.Email))
		mu.Lock()
		tokens[token] = true
		mu.Unlock()
		html := `<p><a href="https://app.example/confirm?token=` + token + `">Confirm</a></p>`
		if err := m.send(r.Context(), req.Email, "Confirm your account", html); err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusCreated)
	})
	mux.HandleFunc("GET /confirm", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		ok := tokens[r.URL.Query().Get("token")]
		mu.Unlock()
		if !ok {
			http.Error(w, "unknown token", http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	return mux
}

func newMailEnv(t *testing.T) *dokime.EnvironmentOf[*httpenv.Session] {
	t.Helper()
	// #region mail_upstream_env
	env, err := httpenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			// The mail client of the application dials the fake SMTP
			// server and trusts its certificate.
			srv := mailenv.ServerFor(s, "mailer")
			return newMailSignupHandler(smtpMailer{
				addr: srv.Addr(), // The production address.
				dial: srv.DialContext,
				tls:  srv.TLSConfig(),
			})
		},
		mailenv.WithUpstream("mailer",
			mailenv.SMTP("smtp.example.com:587", mailenv.RequireAuth("app", "secret")),
		),
	)
	// #endregion
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestMailUpstream_ConfirmLink(t *testing.T) {
	newMailEnv(t).Run(t, func(s *httpenv.Session) {
		// #region mail_upstream_test
		s.App.POST("/signup").JSON(map[string]string{"email": "bob@example.com"}).
			Expect().Status(http.StatusCreated)

		// Await waits until a mail matches, also a mail that the application
		// sends in the background.
		mail := mailenv.UpstreamFor(s, "mailer").
			Await(mailenv.Recipient("bob@example.com"), mailenv.Subject("Confirm*"))
		mail.From("no-reply@app.example").To("bob@example.com")

		// HTML finds the elements of the HTML part with a CSS selector.
		link, _ := mail.HTML("a").Text("Confirm").HTML("a").Get().Attr("href")
		confirm, err := url.Parse(link)
		if err != nil {
			t.Fatal(err)
		}
		s.App.GET(confirm.RequestURI()).Expect().Status(http.StatusOK)
		// #endregion
	})
}

func TestMailUpstream_Rule(t *testing.T) {
	newMailEnv(t).Run(t, func(s *httpenv.Session) {
		// #region mail_upstream_rule
		mailer := mailenv.UpstreamFor(s, "mailer")
		mailer.On().Fail() // The mail server rejects each message.

		s.App.POST("/signup").JSON(map[string]string{"email": "bob@example.com"}).
			Expect().Status(http.StatusBadGateway)

		// The messages of the upstream include the rejected attempts.
		mailer.Messages().Count(1).Last().Rejected().To("bob@example.com")
		// #endregion
	})
}

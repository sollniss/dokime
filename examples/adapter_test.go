// adapter_test.go holds the example of a small adapter: a fake mailer that
// records the mail of the application and does not send it.

package examples_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
)

// #region adapter_mailer
// Mailer is the handle that the application gets. In production, the
// application sends the mail through SMTP. In tests, it gets this fake handle.
type Mailer struct{ rec *dokime.Recorder }

// Send records the mail and does not send it.
func (m *Mailer) Send(to, subject string) error {
	m.rec.Record(dokime.Call{
		Op:       "send",
		Route:    to,
		Exchange: &mail{To: to, Subject: subject},
	})
	return nil
}

// mail is the exchange of 1 call. Failure messages use DescribeCall.
type mail struct{ To, Subject string }

func (m *mail) DescribeCall() string { return "mail to " + m.To + ": " + m.Subject }

// WithFakeMailer registers the fake mailer as an upstream. A pattern of
// Calls is a recipient address.
func WithFakeMailer(name string) dokime.EnvironmentOption {
	return dokime.WithUpstream(name,
		func(_ *testing.T, c *dokime.UpstreamContext) (*Mailer, error) {
			return &Mailer{rec: c.Recorder()}, nil
		},
		dokime.WithMatcher(func(to string) (dokime.CallMatcher, error) {
			return dokime.MatcherFunc(to, func(c *dokime.Call) bool {
				return c.Route == to
			}), nil
		}),
	)
}

// #endregion

// newSignupHandler returns an application that sends a mail for each
// "POST /signup" request.
func newSignupHandler(mailer *Mailer) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /signup", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Email string `json:"email"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := mailer.Send(body.Email, "Welcome"); err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusCreated)
	})
	return mux
}

func TestWithUpstream_RecordsCallsOfOwnAdapter(t *testing.T) {
	// #region adapter_mailer_use
	env, err := httpenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			// Give the application the handle of the upstream.
			return newSignupHandler(s.Upstream[*Mailer]("mail").Ref)
		},
		WithFakeMailer("mail"),
	)
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		s.App.POST("/signup").JSON(map[string]string{"email": "bob@example.com"}).
			Expect().Status(http.StatusCreated)

		s.Upstream[*Mailer]("mail").Calls("bob@example.com").Count(1)
	})
	// #endregion
}

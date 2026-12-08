package mailenv_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/ext"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/x/mailenv"
)

// WordsExt is a mixin for every protocol: it counts the words of the payload.
type WordsExt[Self any] struct {
	*ext.MixinBase[Self]
}

func (e *WordsExt[Self]) Words(want int) Self {
	e.Payload.T.Helper()
	if e.Chain.Failed() {
		return e.Owner
	}
	if got := len(strings.Fields(string(e.Payload.Body))); got != want {
		e.Chain.Derive("Words").Failf("assert", "got %d words, want %d", got, want)
	}
	return e.Owner
}

type myPart struct {
	mailenv.PartBase[*myPart]
	WordsExt[*myPart]
}

type myMail struct {
	mailenv.MessageBase[*myMail]
	mailenv.PartsAs[*myMail, *myPart]
}

type mySession struct {
	dokime.SessionBase[*mySession]
	mailenv.MessagesAs[*myMail]

	App httpenv.App
}

func newMyEnv(t *testing.T) *dokime.EnvironmentOf[*mySession] {
	t.Helper()
	env, err := dokime.NewCustomEnvironment(func(_ *testing.T, c *dokime.FactoryContext) *mySession {
		return &mySession{App: httpenv.NewApp(c, newMailApp(c))}
	}, mailenv.WithUpstream("mailer", mailenv.SMTP("smtp.example.com:587")))
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestPartsAs_PartMixinReadsPartBody(t *testing.T) {
	newMyEnv(t).Run(t, func(s *mySession) {
		s.App.POST("/send").JSON(signup("alice@example.com")).Expect().Status(http.StatusAccepted)

		msg := s.MailUpstream("mailer").Await(mailenv.Recipient("alice@example.com"))
		msg.Subject("Confirm your account").
			Text().Words(4).Contains("confirm")
		msg.HTML().ContentType("text/html").Words(2)
	})
}

func TestPartsAs_PartSharesChainOfMessage(t *testing.T) {
	env := newMyEnv(t)
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		env.Run(t, func(s *mySession) {
			s.App.POST("/send").JSON(signup("alice@example.com")).Expect().Status(http.StatusAccepted)
			msg := s.MailUpstream("mailer").Messages().Last()
			msg.Text().Words(1)
			msg.Subject("other")
		})
	})
	if !failed {
		t.Fatal("Words must fail")
	}
	if !strings.Contains(out, "At(0).Text.Words: assert: got 4 words, want 1") {
		t.Errorf("the failure must name the path:\n%s", out)
	}
	if n := strings.Count(out, "assert:"); n != 1 {
		t.Errorf("want 1 failure, got %d:\n%s", n, out)
	}
}

func TestPartsOf_DefaultMessage(t *testing.T) {
	newEnv(t).Run(t, func(s *session) {
		s.App.POST("/send").JSON(signup("alice@example.com")).Expect().Status(http.StatusAccepted)
		msg := s.MailUpstream("mailer").Messages().Last()
		mailenv.PartsOf[*myPart](msg, (*mailenv.Message).HTML).Words(2)
	})
}

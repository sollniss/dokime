package websocket_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/ext"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/x/websocket"
)

// BodyExt is an extension of each protocol for the tests.
type BodyExt[Self any] struct {
	*ext.MixinBase[Self]
}

// BodyContains checks that the payload contains part.
func (e *BodyExt[Self]) BodyContains(part string) Self {
	e.Payload.T.Helper()
	if e.Chain.Failed() {
		return e.Owner
	}
	if !strings.Contains(string(e.Payload.Body), part) {
		e.Chain.Derive("BodyContains").Failf("assert", "%q has no %q", e.Payload.Body, part)
	}
	return e.Owner
}

// LenExt is a WebSocket extension for the tests. It reads the data of the
// message through MessageBase.
type LenExt[Self websocket.MessageMixin] struct {
	*websocket.MessageBase[Self]
}

// Len checks the number of bytes of the payload.
func (e *LenExt[Self]) Len(n int) Self {
	if !e.Chain.Failed() && len(e.Data) != n {
		e.Chain.Derive("Len").Failf("assert", "got %d bytes, want %d", len(e.Data), n)
	}
	return e.Owner
}

// myMsg is a composite message type with both kinds of extensions.
type myMsg struct {
	websocket.MessageBase[*myMsg]
	BodyExt[*myMsg]
	LenExt[*myMsg]
}

type msgSession struct {
	dokime.SessionBase[*msgSession]
	websocket.ConnsAs[*myMsg]

	App httpenv.App
}

func newMsgEnvironment(t *testing.T, handler http.Handler) *dokime.EnvironmentOf[*msgSession] {
	t.Helper()
	env, err := dokime.NewCustomEnvironment(func(_ *testing.T, s *dokime.FactoryContext) *msgSession {
		return &msgSession{App: httpenv.NewApp(s, handler)}
	})
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestConnsAs_BindsExtensions(t *testing.T) {
	newMsgEnvironment(t, echo(0)).Run(t, func(s *msgSession) {
		// Expect and Messages return the message type of the session, with
		// the extensions bound.
		ws := s.Dial(s.App.GET("/ws"))
		ws.Send(`{"type":"price"}`).Expect().
			Text(`{"type":"price"}`).
			BodyContains(`"price"`).
			Len(16)

		ws.Send("next")
		got := 0
		for msg := range ws.Messages() {
			msg.BodyContains("next").Len(4)
			got++
			break
		}
		if got != 1 {
			t.Errorf("Messages yielded %d messages, want 1", got)
		}
		ws.Close(websocket.StatusNormalClosure, "")
	})
}

func TestConnsAs_SharesChainWithExtensions(t *testing.T) {
	// A failure of an extension stops the later assertions of the base. The
	// failure shows the exchange.
	env := newMsgEnvironment(t, echo(0))
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		env.Run(t, func(s *msgSession) {
			s.Dial(s.App.GET("/ws")).Send("hello").Expect().
				BodyContains("bye").
				Text("wrong").
				Len(99)
		})
	})
	if !failed {
		t.Fatal("BodyContains must fail the test")
	}
	if n := strings.Count(out, "websocket: message 1:"); n != 1 {
		t.Errorf("want exactly 1 failure, got %d:\n%s", n, out)
	}
	if !strings.Contains(out, "BodyContains") || !strings.Contains(out, "--- websocket exchange ---") {
		t.Errorf("the failure must name the assertion and show the exchange:\n%s", out)
	}
}

func TestMessage_AsStopsTheTest(t *testing.T) {
	// As on an HTTP response does the same for a payload that is not JSON.
	continued := false
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		httpenv.Run(t, echo(0), func(s *httpenv.Session) {
			ws := websocket.Dial(s, s.App.GET("/ws"))
			var v map[string]any
			ws.Send("not json").Expect().As(&v)
			continued = true
		})
	})
	if !failed || continued {
		t.Fatalf("As must fail the test and stop it: failed = %v, continued = %v", failed, continued)
	}
	if !strings.Contains(out, "As: decode: decode JSON") {
		t.Errorf("unexpected output:\n%s", out)
	}
}

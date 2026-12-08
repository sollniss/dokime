package websocket_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	cws "github.com/coder/websocket"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/x/websocket"
)

func TestWithDefaults_SetsExpectTimeout(t *testing.T) {
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		httpenv.RunInBubble(t, echo(time.Hour), func(s *httpenv.Session) {
			ws := websocket.Dial(s, s.App.GET("/ws"))
			ws.Send("ping").Expect()
		}, websocket.WithDefaults(websocket.Timeout(30*time.Millisecond)))
	})
	if !failed || !strings.Contains(out, "no message within 30ms") {
		t.Fatalf("Expect must use the default timeout of the environment:\n%s", out)
	}
}

func TestWithDefaults_CallOptionOverrides(t *testing.T) {
	h := serve(&cws.AcceptOptions{Subprotocols: []string{"chat", "other"}}, func(ctx context.Context, c *cws.Conn) {
		_, _, _ = c.Read(ctx)
	})
	httpenv.Run(t, h, func(s *httpenv.Session) {
		ws := websocket.Dial(s, s.App.GET("/ws"))
		if got := ws.Subprotocol(); got != "chat" {
			t.Errorf("default: Subprotocol() = %q, want %q", got, "chat")
		}
		ws.Close(websocket.StatusNormalClosure, "")

		ws = websocket.Dial(s, s.App.GET("/ws"), websocket.Subprotocols("other"))
		if got := ws.Subprotocol(); got != "other" {
			t.Errorf("call option: Subprotocol() = %q, want %q", got, "other")
		}
		ws.Close(websocket.StatusNormalClosure, "")
	}, websocket.WithDefaults(websocket.Subprotocols("chat")))
}

func TestWithDefaults_SetsAcceptTimeout(t *testing.T) {
	feed := websocket.NewUpstream()
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		env, err := httpenv.New(
			func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
				return newFeedApp(httpenv.EgressClientFor(s))
			},
			httpenv.WithUpstream("feed.example.com", feed, dokime.WithName("feed")),
			websocket.WithDefaults(websocket.Timeout(20*time.Millisecond)),
		)
		if err != nil {
			t.Fatal(err)
		}
		env.Run(t, func(s *httpenv.Session) {
			feed.Accept(s)
		})
	})
	if !failed || !strings.Contains(out, "no connection within 20ms") {
		t.Fatalf("Accept must use the default timeout of the environment:\n%s", out)
	}
}

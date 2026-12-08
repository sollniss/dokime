package websocket_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	cws "github.com/coder/websocket"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/x/websocket"
)

// newFeedApp returns an application that connects to a WebSocket upstream.
// The application uses coder/websocket as its client, so the test checks the
// server of this package against a second implementation.
func newFeedApp(client *http.Client) http.Handler {
	var last atomic.Value
	last.Store("")
	mux := http.NewServeMux()
	mux.HandleFunc("POST /subscribe", func(w http.ResponseWriter, r *http.Request) {
		// The connection stays open after the request ends. The context
		// keeps the session, so dokime attributes the connection to the test.
		ctx := context.WithoutCancel(r.Context())
		go func() {
			c, _, err := cws.Dial(ctx, "wss://feed.example.com/stream", &cws.DialOptions{HTTPClient: client})
			if err != nil {
				last.Store("dial: " + err.Error())
				return
			}
			defer c.CloseNow()
			if werr := c.Write(ctx, cws.MessageText, []byte("subscribe")); werr != nil {
				return
			}
			for {
				_, data, rerr := c.Read(ctx)
				if rerr != nil {
					return
				}
				last.Store(string(data))
			}
		}()
		w.WriteHeader(http.StatusAccepted)
	})
	mux.HandleFunc("GET /last", func(w http.ResponseWriter, _ *http.Request) {
		v, _ := last.Load().(string)
		_, _ = io.WriteString(w, v)
	})
	return mux
}

func newFeedEnvironment(t *testing.T, feed *websocket.Upstream) *httpenv.Environment {
	t.Helper()
	env, err := httpenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			return newFeedApp(httpenv.EgressClientFor(s))
		},
		httpenv.WithUpstream("feed.example.com", feed, dokime.WithName("feed")),
	)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func subscribeFlow(t *testing.T, feed *websocket.Upstream) func(s *httpenv.Session) {
	return func(s *httpenv.Session) {
		s.App.POST("/subscribe").Expect().Status(http.StatusAccepted)

		conn := feed.Accept(s)
		conn.Expect().Text("subscribe")
		conn.Send("price 1")
		s.Eventually(func() bool {
			return s.App.GET("/last").Expect().String() == "price 1"
		})
		conn.Close(websocket.StatusNormalClosure, "")

		calls := s.HTTPUpstream("feed").Calls("GET /stream").Count(1)
		call := dokime.MustExchangeOf[*httpenv.HTTPCall](calls.Calls().Last())
		if !call.Upgraded() {
			t.Error("the call is not upgraded")
		}
		if got := string(call.Transcript()); !strings.Contains(got, "<< ") || !strings.Contains(got, "price 1") {
			t.Errorf("the transcript does not show the message of the upstream:\n%s", got)
		}
	}
}

func TestUpstream_AcceptsAppConnection(t *testing.T) {
	t.Run("real", func(t *testing.T) {
		feed := websocket.NewUpstream()
		newFeedEnvironment(t, feed).Run(t, subscribeFlow(t, feed))
	})
	t.Run("bubble", func(t *testing.T) {
		feed := websocket.NewUpstream()
		newFeedEnvironment(t, feed).RunInBubble(t, subscribeFlow(t, feed))
	})
}

func TestUpstream_AcceptTimesOut(t *testing.T) {
	feed := websocket.NewUpstream()
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		env := newFeedEnvironment(t, feed)
		env.Run(t, func(s *httpenv.Session) {
			feed.Accept(s, websocket.Timeout(10*time.Millisecond))
			t.Error("Accept returned without a connection")
		})
	})
	if !failed {
		t.Fatal("expected the test to fail")
	}
	if !strings.Contains(out, "no connection within 10ms") {
		t.Errorf("output does not name the timeout:\n%s", out)
	}
	if strings.Contains(out, "Accept returned") {
		t.Errorf("Accept did not stop the test:\n%s", out)
	}
}

func TestUpstream_RejectsInvalidHandshake(t *testing.T) {
	feed := websocket.NewUpstream()
	env := newFeedEnvironment(t, feed)
	env.Run(t, func(s *httpenv.Session) {
		req, err := http.NewRequestWithContext(s.Context(), http.MethodGet, "http://feed.example.com/stream", nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := s.EgressClient().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, _ := io.ReadAll(res.Body)
		if res.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "Upgrade header") {
			t.Errorf("status = %d, body = %q; want 400 and the problem", res.StatusCode, body)
		}
	})
}

func TestUpstream_NegotiatesSubprotocol(t *testing.T) {
	feed := websocket.NewUpstream(websocket.Subprotocols("chat"))
	var selected atomic.Value
	selected.Store("")
	env, err := httpenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			mux := http.NewServeMux()
			mux.HandleFunc("POST /connect", func(w http.ResponseWriter, r *http.Request) {
				c, _, derr := cws.Dial(r.Context(), "ws://feed.example.com/stream", &cws.DialOptions{
					HTTPClient:   httpenv.EgressClientFor(s),
					Subprotocols: []string{"other", "chat"},
				})
				if derr != nil {
					http.Error(w, derr.Error(), http.StatusBadGateway)
					return
				}
				selected.Store(c.Subprotocol())
				_ = c.Close(cws.StatusNormalClosure, "done")
				w.WriteHeader(http.StatusNoContent)
			})
			return mux
		},
		httpenv.WithUpstream("feed.example.com", feed),
	)
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *httpenv.Session) {
		// The handler waits for the close handshake, so the test accepts the
		// connection while the request runs. Accept and ExpectClose can stop
		// the test, so they run in a worker, not in a plain goroutine.
		s.Concurrent(2, func(_ dokime.TestingT, s *httpenv.Session, i int) struct{} {
			if i == 0 {
				s.App.POST("/connect").Expect().Status(http.StatusNoContent)
				return struct{}{}
			}
			conn := feed.Accept(s)
			if got := conn.Subprotocol(); got != "chat" {
				s.Reporter().Errorf("Subprotocol() = %q, want %q", got, "chat")
			}
			if reason := conn.ExpectClose(websocket.StatusNormalClosure); reason != "done" {
				s.Reporter().Errorf("reason = %q, want %q", reason, "done")
			}
			return struct{}{}
		})
		if got := selected.Load(); got != "chat" {
			t.Errorf("the application got the subprotocol %q, want %q", got, "chat")
		}
	})
}

func TestMixin_AcceptReturnsConnection(t *testing.T) {
	feed := websocket.NewUpstream()
	env, err := dokime.NewCustomEnvironment(func(_ *testing.T, s *dokime.FactoryContext) *wsSession {
		return &wsSession{App: httpenv.NewApp(s, newFeedApp(httpenv.EgressClientFor(s)))}
	}, httpenv.WithUpstream("feed.example.com", feed, dokime.WithName("feed")))
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *wsSession) {
		s.App.POST("/subscribe").Expect().Status(http.StatusAccepted)
		conn := s.Accept(feed)
		conn.Expect().Text("subscribe")
		conn.Close(websocket.StatusNormalClosure, "")
	})
}

func TestUpstream_ConnectionsDoNotCrossTests(t *testing.T) {
	// The session IDs repeat across top-level tests, but a connection of 1
	// top-level test must never reach the Accept call of another.
	feed := websocket.NewUpstream()
	first := dokimetest.Failed(func(t *testing.T) {
		env := newFeedEnvironment(t, feed)
		env.Run(t, func(s *httpenv.Session) {
			s.App.POST("/subscribe").Expect().Status(http.StatusAccepted)
			s.Eventually(func() bool {
				return s.HTTPUpstream("feed").Calls("GET /stream").Len() == 1
			})
		})
	})
	if first {
		t.Fatal("the first test must pass")
	}
	second := dokimetest.Failed(func(t *testing.T) {
		env := newFeedEnvironment(t, feed)
		env.Run(t, func(s *httpenv.Session) {
			feed.Accept(s, websocket.Timeout(50*time.Millisecond))
		})
	})
	if !second {
		t.Fatal("Accept in the second test must time out, not return the connection of the first test")
	}
}

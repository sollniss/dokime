// websocket_test.go holds the examples of the guide for WebSocket connections.
// The application uses coder/websocket. The test uses x/websocket.

package examples_test

import (
	"context"
	"io"
	"net/http"
	"sync/atomic"
	"testing"

	cws "github.com/coder/websocket"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/x/jsonq"
	"github.com/sollniss/dokime/x/websocket"
)

// newChatHandler returns an application with a WebSocket endpoint. The
// endpoint writes each message back with the prefix "echo:".
func newChatHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /chat", func(w http.ResponseWriter, r *http.Request) {
		c, err := cws.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		for {
			typ, data, rerr := c.Read(r.Context())
			if rerr != nil {
				return
			}
			if werr := c.Write(r.Context(), typ, append([]byte("echo:"), data...)); werr != nil {
				return
			}
		}
	})
	return mux
}

func TestWebSocketDial_EchoesMessages(t *testing.T) {
	httpenv.Run(t, newChatHandler(), func(s *httpenv.Session) {
		// #region websocket_dial
		ws := websocket.Dial(s, s.App.GET("/chat").Header("Authorization", "Bearer token"))
		ws.Send("hello").Expect().Text("echo:hello")
		ws.SendJSON(map[string]int{"n": 1}).Expect().Text(`echo:{"n":1}`)
		ws.Close(websocket.StatusNormalClosure, "")
		// #endregion
	})
}

// newFeedHandler returns an application that connects to a feed over
// WebSocket. A request to /subscribe opens the connection. A request to
// /price returns the last value from the feed.
func newFeedHandler(client *http.Client) http.Handler {
	var price atomic.Value
	price.Store("")
	mux := http.NewServeMux()
	mux.HandleFunc("POST /subscribe", func(w http.ResponseWriter, r *http.Request) {
		// The connection stays open after the request ends, so the goroutine
		// needs a context that the end of the request does not cancel. The
		// context keeps the session, so dokime attributes the connection to
		// the test.
		ctx := context.WithoutCancel(r.Context())
		go func() {
			c, _, err := cws.Dial(ctx, "wss://feed.example.com/stream", &cws.DialOptions{HTTPClient: client})
			if err != nil {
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
				price.Store(string(data))
			}
		}()
		w.WriteHeader(http.StatusAccepted)
	})
	mux.HandleFunc("GET /price", func(w http.ResponseWriter, _ *http.Request) {
		last, _ := price.Load().(string)
		_, _ = io.WriteString(w, last)
	})
	return mux
}

func TestWebSocketUpstream_AcceptsAppConnection(t *testing.T) {
	// #region websocket_upstream
	feed := websocket.NewUpstream()
	env, err := httpenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			return newFeedHandler(httpenv.EgressClientFor(s))
		},
		httpenv.WithUpstream("feed.example.com", feed, dokime.WithName("feed")),
	)
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		s.App.POST("/subscribe").Expect().Status(http.StatusAccepted)

		// Accept returns the connection that the application opened.
		conn := feed.Accept(s)
		conn.Expect().Text("subscribe")
		conn.Send("100")
		s.Eventually(func() bool {
			return s.App.GET("/price").Expect().String() == "100"
		})
		conn.Close(websocket.StatusNormalClosure, "")

		s.HTTPUpstream("feed").Calls("GET /stream").Count(1)
	})
	// #endregion
}

// newPriceHandler returns an application that sends 1 JSON message to each
// WebSocket client.
func newPriceHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /prices", func(w http.ResponseWriter, r *http.Request) {
		c, err := cws.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		_ = c.Write(r.Context(), cws.MessageText, []byte(`{"type":"price","value":100}`))
		_, _, _ = c.Read(r.Context())
	})
	return mux
}

// #region websocket_message_type
// WSMsg is a WebSocket message type with the JSON mixin of jsonq.
type WSMsg struct {
	websocket.MessageBase[*WSMsg]

	jsonq.JSONExt[*WSMsg]
}

// WSSession is a session whose connections return *WSMsg messages.
type WSSession struct {
	dokime.SessionBase[*WSSession]
	websocket.ConnsAs[*WSMsg]

	App httpenv.App
}

// #endregion

func TestConnsAs_DecodesJSON(t *testing.T) {
	env, err := dokime.NewCustomEnvironment(func(_ *testing.T, s *dokime.FactoryContext) *WSSession {
		return &WSSession{App: httpenv.NewApp(s, newPriceHandler())}
	})
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *WSSession) {
		// #region websocket_message_type_use
		ws := s.Dial(s.App.GET("/prices"))
		ws.Expect().
			JSON("type").String("price").
			JSON("value").Int(100)
		// #endregion
		ws.Close(websocket.StatusNormalClosure, "")
	})
}

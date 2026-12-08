package websocket_test

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	cws "github.com/coder/websocket"

	"github.com/sollniss/dokime/assertion"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/x/websocket"
)

// The servers of these tests use coder/websocket. So the tests check the
// client of this package against a second implementation of the protocol.

// serve returns a handler that accepts a WebSocket on GET /ws and gives the
// connection to fn. When fn returns, the handler closes the connection.
func serve(opts *cws.AcceptOptions, fn func(ctx context.Context, c *cws.Conn)) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ws", func(w http.ResponseWriter, r *http.Request) {
		c, err := cws.Accept(w, r, opts)
		if err != nil {
			return
		}
		defer c.CloseNow()
		fn(r.Context(), c)
	})
	return mux
}

// echo returns a handler that writes every message back after the delay. The
// end of the test also ends the wait, because a bubble needs every goroutine
// to end.
func echo(delay time.Duration) http.Handler {
	return serve(nil, func(ctx context.Context, c *cws.Conn) {
		for {
			typ, data, err := c.Read(ctx)
			if err != nil {
				return
			}
			select {
			case <-time.After(delay):
			case <-ctx.Done():
				return
			}
			if werr := c.Write(ctx, typ, data); werr != nil {
				return
			}
		}
	})
}

func TestDial_ExchangesMessages(t *testing.T) {
	httpenv.Run(t, echo(0), func(s *httpenv.Session) {
		ws := websocket.Dial(s, s.App.GET("/ws"))
		ws.Upgraded().Header("Upgrade", "websocket")
		ws.Send("hello").Expect().Text("hello")
		ws.SendBytes([]byte{1, 2, 3}).Expect().Bytes([]byte{1, 2, 3}).OfType(websocket.MessageBinary)
		ws.Close(websocket.StatusNormalClosure, "bye")
	})
}

func TestSendJSON_RoundTrips(t *testing.T) {
	type order struct {
		ID    int    `json:"id"`
		State string `json:"state"`
	}
	httpenv.Run(t, echo(0), func(s *httpenv.Session) {
		ws := websocket.Dial(s, s.App.GET("/ws"))
		var got order
		ws.SendJSON(order{ID: 7, State: "open"}).Expect().
			As(&got).
			Check(func(p *assertion.Payload) error {
				if !strings.Contains(string(p.Body), `"state":"open"`) {
					return errors.New("the body has no open state")
				}
				return nil
			})
		if got != (order{ID: 7, State: "open"}) {
			t.Errorf("As() = %+v", got)
		}
		ws.Close(websocket.StatusNormalClosure, "")
	})
}

func TestExpect_WaitMovesFakeClock(t *testing.T) {
	// The server answers after 1 hour. The wait of the test moves the fake
	// clock, so the test gets the answer at once.
	httpenv.RunInBubble(t, echo(time.Hour), func(s *httpenv.Session) {
		ws := websocket.Dial(s, s.App.GET("/ws"))
		start := time.Now()
		ws.Send("ping").Expect(websocket.Timeout(2 * time.Hour)).Text("ping")
		if elapsed := time.Since(start); elapsed != time.Hour {
			t.Errorf("the fake clock moved by %s, want %s", elapsed, time.Hour)
		}
		ws.Close(websocket.StatusNormalClosure, "")
	})
}

func TestExpect_TimeoutUsesFakeClock(t *testing.T) {
	var elapsed time.Duration
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		httpenv.RunInBubble(t, echo(time.Hour), func(s *httpenv.Session) {
			ws := websocket.Dial(s, s.App.GET("/ws"))
			start := time.Now()
			defer func() { elapsed = time.Since(start) }()
			ws.Send("ping").Expect() // The default timeout is 5 s. The answer takes 1 hour.
		})
	})
	if !failed {
		t.Fatal("expected the test to fail")
	}
	if !strings.Contains(out, "no message within 5s") {
		t.Errorf("output does not name the timeout:\n%s", out)
	}
	if elapsed != websocket.DefaultTimeout {
		t.Errorf("the fake clock moved by %s, want %s", elapsed, websocket.DefaultTimeout)
	}
}

func TestExpectClose_ReturnsReason(t *testing.T) {
	h := serve(nil, func(ctx context.Context, c *cws.Conn) {
		if _, _, err := c.Read(ctx); err != nil {
			return
		}
		_ = c.Close(cws.StatusPolicyViolation, "banned")
	})
	httpenv.Run(t, h, func(s *httpenv.Session) {
		ws := websocket.Dial(s, s.App.GET("/ws"))
		ws.Send("hi")
		if reason := ws.ExpectClose(websocket.StatusPolicyViolation); reason != "banned" {
			t.Errorf("reason = %q, want %q", reason, "banned")
		}
	})
}

func TestMessages_EndsWhenServerCloses(t *testing.T) {
	h := serve(nil, func(ctx context.Context, c *cws.Conn) {
		for _, m := range []string{"a", "b", "c"} {
			if err := c.Write(ctx, cws.MessageText, []byte(m)); err != nil {
				return
			}
		}
		_ = c.Close(cws.StatusNormalClosure, "done")
	})
	httpenv.Run(t, h, func(s *httpenv.Session) {
		ws := websocket.Dial(s, s.App.GET("/ws"))
		var got []string
		for m := range ws.Messages() {
			got = append(got, m.String())
		}
		if want := "a,b,c"; strings.Join(got, ",") != want {
			t.Errorf("messages = %q, want %q", got, want)
		}
		if reason := ws.ExpectClose(websocket.StatusNormalClosure); reason != "done" {
			t.Errorf("reason = %q, want %q", reason, "done")
		}
	})
}

func TestConn_AnswersPing(t *testing.T) {
	// Ping of coder/websocket waits for the pong. So the server sends the
	// text message only if the client answered the ping.
	h := serve(nil, func(ctx context.Context, c *cws.Conn) {
		ctx = c.CloseRead(ctx)
		if err := c.Ping(ctx); err != nil {
			return
		}
		if err := c.Write(ctx, cws.MessageText, []byte("pong received")); err != nil {
			return
		}
		<-ctx.Done()
	})
	httpenv.Run(t, h, func(s *httpenv.Session) {
		ws := websocket.Dial(s, s.App.GET("/ws"))
		ws.Expect().Text("pong received")
		ws.Close(websocket.StatusNormalClosure, "")
	})
}

func TestDial_NegotiatesSubprotocol(t *testing.T) {
	h := serve(&cws.AcceptOptions{Subprotocols: []string{"chat"}}, func(ctx context.Context, c *cws.Conn) {
		_ = c.Write(ctx, cws.MessageText, []byte(c.Subprotocol()))
		_, _, _ = c.Read(ctx)
	})
	httpenv.Run(t, h, func(s *httpenv.Session) {
		ws := websocket.Dial(s, s.App.GET("/ws"), websocket.Subprotocols("other", "chat"))
		if got := ws.Subprotocol(); got != "chat" {
			t.Errorf("Subprotocol() = %q, want %q", got, "chat")
		}
		ws.Expect().Text("chat")
		ws.Close(websocket.StatusNormalClosure, "")
	})
}

func TestRawFrame_ServerRejectsReservedOpcode(t *testing.T) {
	httpenv.Run(t, echo(0), func(s *httpenv.Session) {
		ws := websocket.Dial(s, s.App.GET("/ws"))
		ws.RawFrame(true, websocket.Opcode(0x3), []byte("x"))
		ws.ExpectClose(websocket.StatusProtocolError)
	})
}

func TestDial_FailsWithoutSwitch(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ws", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"error":"no token"}`, http.StatusUnauthorized)
	})
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		httpenv.Run(t, mux, func(s *httpenv.Session) {
			websocket.Dial(s, s.App.GET("/ws"))
			t.Error("Dial returned although the server did not switch protocols")
		})
	})
	if !failed {
		t.Fatal("expected the test to fail")
	}
	for _, want := range []string{"401 Unauthorized", `"no token"`} {
		if !strings.Contains(out, want) {
			t.Errorf("output does not contain %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "Dial returned") {
		t.Errorf("Dial did not stop the test:\n%s", out)
	}
}

func TestMessage_FailureShowsExchange(t *testing.T) {
	_, out := dokimetest.FailedOutput(func(t *testing.T) {
		httpenv.Run(t, echo(0), func(s *httpenv.Session) {
			ws := websocket.Dial(s, s.App.GET("/ws"))
			ws.Send("hello").Expect().Text("wrong")
		})
	})
	for _, want := range []string{
		`websocket: message 1: Text: assert: got "hello", want "wrong"`,
		"--- websocket exchange ---",
		`>> text "hello"`,
		`<< text "hello"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output does not contain %q:\n%s", want, out)
		}
	}
}

func TestDial_HandshakeKeyIsDeterministic(t *testing.T) {
	// Failed runs the function as a test with a fixed name, so the session
	// has the same seed in both runs.
	keyOf := func() string {
		var key string
		mux := http.NewServeMux()
		mux.HandleFunc("GET /ws", func(w http.ResponseWriter, r *http.Request) {
			key = r.Header.Get("Sec-WebSocket-Key")
			c, err := cws.Accept(w, r, nil)
			if err != nil {
				return
			}
			_ = c.Close(cws.StatusNormalClosure, "")
		})
		dokimetest.Failed(func(t *testing.T) {
			httpenv.Run(t, mux, func(s *httpenv.Session) {
				websocket.Dial(s, s.App.GET("/ws")).ExpectClose(websocket.StatusNormalClosure)
			})
		})
		return key
	}
	first, second := keyOf(), keyOf()
	if first == "" || first != second {
		t.Errorf("handshake keys differ: %q and %q", first, second)
	}
}

func TestDial_KeepsRandOfSession(t *testing.T) {
	// Failed runs the function as a test with a fixed name, so the session
	// has the same seed in both runs.
	var keys []string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ws", func(w http.ResponseWriter, r *http.Request) {
		keys = append(keys, r.Header.Get("Sec-WebSocket-Key"))
		c, err := cws.Accept(w, r, nil)
		if err != nil {
			return
		}
		_ = c.Close(cws.StatusNormalClosure, "")
	})
	randAfter := func(dials int) string {
		var v string
		dokimetest.Failed(func(t *testing.T) {
			httpenv.Run(t, mux, func(s *httpenv.Session) {
				for range dials {
					websocket.Dial(s, s.App.GET("/ws")).ExpectClose(websocket.StatusNormalClosure)
				}
				v = s.Rand().String(10)
			})
		})
		return v
	}

	without, with := randAfter(0), randAfter(2)
	if without != with {
		t.Errorf("Dial changed the Rand of the session: %q without Dial, %q after 2 Dial calls", without, with)
	}
	if len(keys) != 2 || keys[0] == keys[1] {
		t.Errorf("2 Dial calls of 1 session sent the keys %q, want 2 different keys", keys)
	}
}

// floodMessages is the number of messages that [flood] writes. The number is
// more than the queue of unread messages of a connection holds.
const floodMessages = 1500

// flood returns a handler that writes [floodMessages] messages at once and
// then waits for the close frame of the test.
func flood() http.Handler {
	return serve(nil, func(ctx context.Context, c *cws.Conn) {
		for i := range floodMessages {
			if err := c.Write(ctx, cws.MessageText, []byte(strconv.Itoa(i))); err != nil {
				return
			}
		}
		// Read until the test closes the connection. coder/websocket answers
		// the close frame inside Read.
		for {
			if _, _, err := c.Read(ctx); err != nil {
				return
			}
		}
	})
}

func TestClose_DrainsFullInbox(t *testing.T) {
	// The queue is full, so Close must discard the messages before the reader
	// goroutine reaches the close frame. The bubble also checks that the
	// reader goroutine ends.
	body := func(s *httpenv.Session) {
		ws := websocket.Dial(s, s.App.GET("/ws"))
		ws.Expect().Text("0")
		ws.Close(websocket.StatusNormalClosure, "")
	}
	t.Run("real", func(t *testing.T) {
		httpenv.Run(t, flood(), body)
	})
	t.Run("bubble", func(t *testing.T) {
		httpenv.RunInBubble(t, flood(), body)
	})
}

func TestCloseNow_EndsBlockedReader(t *testing.T) {
	// The bubble finds a reader goroutine that waits on the full queue.
	httpenv.RunInBubble(t, flood(), func(s *httpenv.Session) {
		ws := websocket.Dial(s, s.App.GET("/ws"))
		ws.Expect().Text("0")
		s.Advance(time.Second)
		ws.CloseNow()
	})
}

func TestDial_TestEndStopsBlockedReader(t *testing.T) {
	// The test never closes the connection. The bubble finds a reader
	// goroutine that waits on the full queue.
	httpenv.RunInBubble(t, flood(), func(s *httpenv.Session) {
		ws := websocket.Dial(s, s.App.GET("/ws"))
		ws.Expect().Text("0")
		s.Advance(time.Second)
	})
}

func TestClose_RejectsInvalidFrame(t *testing.T) {
	// Close fails the test before it sends a close frame that the peer must
	// reject.
	cases := []struct {
		name   string
		code   websocket.StatusCode
		reason string
		want   string
	}{
		{"long reason", websocket.StatusNormalClosure, strings.Repeat("x", 124), "the reason has 124 bytes"},
		{"reserved code", websocket.StatusAbnormalClosure, "", "status code 1006 is not valid"},
		{"reason without code", websocket.StatusNoStatusReceived, "bye", "cannot hold a reason"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			failed, out := dokimetest.FailedOutput(func(t *testing.T) {
				httpenv.Run(t, echo(0), func(s *httpenv.Session) {
					ws := websocket.Dial(s, s.App.GET("/ws"))
					ws.Close(c.code, c.reason)
					t.Error("Close returned")
				})
			})
			if !failed {
				t.Fatal("expected the test to fail")
			}
			if !strings.Contains(out, c.want) {
				t.Errorf("output does not contain %q:\n%s", c.want, out)
			}
			if strings.Contains(out, "Close returned") {
				t.Errorf("Close did not stop the test:\n%s", out)
			}
		})
	}
}

func TestClose_SendsNoStatusCode(t *testing.T) {
	// The code 1005 gives a close frame without a status code. The peer
	// answers in kind.
	httpenv.Run(t, echo(0), func(s *httpenv.Session) {
		ws := websocket.Dial(s, s.App.GET("/ws"))
		ws.Close(websocket.StatusNoStatusReceived, "")
		if reason := ws.ExpectClose(websocket.StatusNoStatusReceived); reason != "" {
			t.Errorf("reason = %q, want %q", reason, "")
		}
	})
}

func TestClose_ReportsOtherStatusCode(t *testing.T) {
	// For a frame with a reserved opcode, the server answers the close frame
	// with 1002 instead of the code of the test.
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		httpenv.Run(t, echo(0), func(s *httpenv.Session) {
			ws := websocket.Dial(s, s.App.GET("/ws"))
			ws.RawFrame(true, websocket.Opcode(0x3), nil)
			ws.Close(websocket.StatusNormalClosure, "")
		})
	})
	if !failed {
		t.Fatal("expected the test to fail")
	}
	if !strings.Contains(out, "the peer answered with 1002") || !strings.Contains(out, "want 1000") {
		t.Errorf("output does not name the status codes:\n%s", out)
	}
}

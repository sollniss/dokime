package httpenv

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sollniss/dokime"
)

// serveSessionHeader serves 1 request through attachSessionContext for the
// sender. The function argument changes the request first. It returns the
// session and the session header that the handler sees.
func serveSessionHeader(
	sender *dokime.Core, conns *connSessions, stripHeader bool, mutate func(*http.Request),
) (sess *dokime.Core, header string) {
	handler := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		s, _ := dokime.SessionFromContext(r.Context())
		sess = dokime.CoreOf(s)
		header = r.Header.Get(sessionHeader)
	})
	h := attachSessionContext(sender, conns, stripHeader, handler)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	mutate(req)
	h.ServeHTTP(httptest.NewRecorder(), req)
	return sess, header
}

func TestAttachSessionContext_KnownIDResolvesAndStripsHeader(t *testing.T) {
	Run(t, nil, func(s *Session) {
		sender := dokime.CoreOf(s)
		sess, header := serveSessionHeader(sender, &connSessions{}, true, func(r *http.Request) {
			r.Header.Set(sessionHeader, sender.ID())
		})
		if sess != sender {
			t.Errorf("expected the registered session, got %v", sess)
		}
		if header != "" {
			t.Errorf("header not stripped: %q", header)
		}
	})
}

func TestAttachSessionContext_KnownIDRecordsConnection(t *testing.T) {
	Run(t, nil, func(s *Session) {
		sender := dokime.CoreOf(s)
		conns := &connSessions{}
		var addr string
		serveSessionHeader(sender, conns, true, func(r *http.Request) {
			r.Header.Set(sessionHeader, sender.ID())
			addr = r.RemoteAddr
		})
		// A later request on the same connection without the header gets
		// the session that sent the last request on it.
		if got, ok := conns.lookup(addr); !ok || got != sender.ID() {
			t.Errorf("connection map holds %q, want the session of the header", got)
		}
	})
}

func TestAttachSessionContext_UnknownIDStripsHeaderWithoutSession(t *testing.T) {
	Run(t, nil, func(s *Session) {
		sender := dokime.CoreOf(s)
		sess, header := serveSessionHeader(sender, &connSessions{}, true, func(r *http.Request) {
			r.Header.Set(sessionHeader, "no-such-id")
		})
		if sess != nil {
			t.Errorf("unknown id must not inject a session, got %v", sess)
		}
		if header != "" {
			t.Errorf("header not stripped: %q", header)
		}
	})
}

func TestAttachSessionContext_StripDisabledUsesConnFallback(t *testing.T) {
	Run(t, nil, func(s *Session) {
		sender := dokime.CoreOf(s)
		conns := &connSessions{}
		sess, header := serveSessionHeader(sender, conns, false, func(r *http.Request) {
			r.Header.Set(sessionHeader, sender.ID())
			conns.record(r.RemoteAddr, sender.ID())
		})
		if sess != sender {
			t.Errorf("expected the conn-mapped session, got %v", sess)
		}
		if header != sender.ID() {
			t.Errorf("header must pass through untouched when stripping is disabled, got %q", header)
		}
	})
}

func TestSessionHeader_IsHiddenFromHandler(t *testing.T) {
	run := func(t *testing.T, opts ...dokime.EnvironmentOption) (header string, hasSession bool) {
		h := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			header = r.Header.Get(sessionHeader)
			_, hasSession = dokime.SessionFromContext(r.Context())
		})
		Run(t, h, func(s *Session) {
			s.App.GET("/").Expect().Status(http.StatusOK)
		}, opts...)
		return header, hasSession
	}

	t.Run("default", func(t *testing.T) {
		header, hasSession := run(t)
		if header != "" {
			t.Errorf("session header visible to the handler: %q", header)
		}
		if !hasSession {
			t.Error("session missing from the handler context")
		}
	})

	t.Run("WithoutSessionHeader", func(t *testing.T) {
		header, hasSession := run(t, WithoutSessionHeader())
		if header != "" {
			t.Errorf("session header sent despite the opt-out: %q", header)
		}
		if !hasSession {
			t.Error("connection fallback did not attach the session")
		}
	})
}

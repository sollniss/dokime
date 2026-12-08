package dokime_test

import (
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
)

// eventLog records the events of an observer in order.
type eventLog struct {
	mu     sync.Mutex
	events []string
}

func (l *eventLog) add(e string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, e)
}

func (l *eventLog) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.events)
}

// sessionName returns the last part of the name of the test of s.
func sessionName(s dokime.Session) string {
	name := dokime.CoreOf(s).T().Name()
	return name[strings.LastIndex(name, "/")+1:]
}

func TestObserver_SeesSessionsInOrder(t *testing.T) {
	log := &eventLog{}
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return nil },
		dokime.WithObserver(&dokime.Observer{
			SessionStart: func(s dokime.Session) { log.add("start " + sessionName(s)) },
			SessionEnd:   func(s dokime.Session, _ bool) { log.add("end " + sessionName(s)) },
		}),
		dokime.WithBeforeEach(func(*httpenv.Session) { log.add("before") }),
	)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("root", func(t *testing.T) {
		env.Run(t, func(s *httpenv.Session) {
			_, isHTTP := any(s).(*httpenv.Session)
			if !isHTTP {
				t.Error("the session is not the session of the test")
			}
			s.Run("child", func(*testing.T, *httpenv.Session) {})
		})
	})

	want := []string{"start root", "before", "start child", "end child", "end root"}
	if got := log.all(); !slices.Equal(got, want) {
		t.Errorf("events = %q, want %q", got, want)
	}
}

func TestObserver_SessionEndReportsFailure(t *testing.T) {
	var failed []bool
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return nil },
		dokime.WithObserver(&dokime.Observer{
			SessionEnd: func(_ dokime.Session, f bool) { failed = append(failed, f) },
		}),
	)
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(*httpenv.Session) {})
	dokimetest.Failed(func(t *testing.T) {
		env.Run(t, func(*httpenv.Session) { t.Error("failure") })
	})

	if !slices.Equal(failed, []bool{false, true}) {
		t.Errorf("failed of SessionEnd = %v, want [false true]", failed)
	}
}

func TestObserver_SeesCallsAndSpans(t *testing.T) {
	log := &eventLog{}
	stub := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	env, err := httpenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			client := httpenv.EgressClientFor(s)
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				req, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, "https://up.example/ping", nil)
				resp, err := client.Do(req)
				if err != nil {
					http.Error(w, err.Error(), http.StatusBadGateway)
					return
				}
				_ = resp.Body.Close()
				w.WriteHeader(resp.StatusCode)
			})
		},
		httpenv.WithUpstream("up.example", stub),
		dokime.WithObserver(&dokime.Observer{
			SpanStart: func(_ dokime.Session, sp *dokime.Span) { log.add("span start " + sp.ID()) },
			SpanEnd:   func(_ dokime.Session, sp *dokime.Span) { log.add("span end " + sp.ID()) },
			Call: func(s dokime.Session, c *dokime.Call) {
				if _, ok := s.(*httpenv.Session); !ok {
					t.Errorf("the call has the session %T, want the session of the test", s)
				}
				log.add("call " + c.Op + " " + c.Route)
			},
		}),
	)
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		s.App.GET("/").Expect().Status(http.StatusOK)
	})

	got := log.all()
	if len(got) != 3 || !strings.HasPrefix(got[0], "span start ") || got[1] != "call GET /ping" ||
		got[2] != "span end"+strings.TrimPrefix(got[0], "span start") {
		t.Errorf("events = %q, want the start of the span, the call, and the end of the span", got)
	}
}

func TestWithObserver_RejectsNil(t *testing.T) {
	_, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return nil },
		dokime.WithObserver(nil),
	)
	if err == nil || !strings.Contains(err.Error(), "WithObserver") {
		t.Errorf("expected an error that names the option, got %v", err)
	}
}

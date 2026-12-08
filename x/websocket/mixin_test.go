package websocket_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/x/websocket"
)

// wsSession is a custom session with the DialMixin.
type wsSession struct {
	dokime.SessionBase[*wsSession]
	websocket.DialMixin

	App httpenv.App
}

func newWSEnvironment(t *testing.T, handler http.Handler) *dokime.EnvironmentOf[*wsSession] {
	t.Helper()
	env, err := dokime.NewCustomEnvironment(func(_ *testing.T, s *dokime.FactoryContext) *wsSession {
		return &wsSession{App: httpenv.NewApp(s, handler)}
	})
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestMixin_WorkerFailureStopsOnlyTheWorker(t *testing.T) {
	// Worker 0 waits for a message that never comes. The failure stops that
	// worker and not the test goroutine. So the test body continues after
	// Concurrent. Worker 1 also finishes.
	var afterConcurrent, worker1 bool
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		env := newWSEnvironment(t, echo(0))
		env.Run(t, func(s *wsSession) {
			s.Concurrent(2, func(t dokime.TestingT, s *wsSession, i int) bool {
				ws := s.Dial(s.App.GET("/ws"))
				defer ws.CloseNow()
				if i == 0 {
					ws.Expect(websocket.Timeout(10 * time.Millisecond))
					t.Error("worker 0 continued after the failure")
				}
				worker1 = true
				return true
			})
			afterConcurrent = true
		})
	})
	if !failed {
		t.Fatal("expected the test to fail")
	}
	if !strings.Contains(out, "no message within 10ms") {
		t.Errorf("output does not name the timeout:\n%s", out)
	}
	if strings.Contains(out, "worker 0 continued") {
		t.Errorf("the failure did not stop worker 0:\n%s", out)
	}
	if !afterConcurrent || !worker1 {
		t.Errorf("after Concurrent: %v, worker 1 finished: %v, want both true", afterConcurrent, worker1)
	}
}

func TestNewDialMixin_DialsInDefaultSession(t *testing.T) {
	httpenv.Run(t, echo(0), func(s *httpenv.Session) {
		m := websocket.NewDialMixin(s)
		ws := m.Dial(s.App.GET("/ws"))
		ws.Send("hello").Expect().Text("hello")
		ws.Close(websocket.StatusNormalClosure, "")
	})
}

func TestNewDialMixin_PanicsOnNilSession(t *testing.T) {
	defer func() {
		if r := recover(); r == nil {
			t.Error("NewDialMixin(nil) did not panic")
		}
	}()
	websocket.NewDialMixin(nil)
}

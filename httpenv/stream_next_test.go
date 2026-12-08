package httpenv_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
)

// quietServer writes 1 line and then waits until the client leaves.
func quietServer() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("hello\n"))
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
	})
}

func TestStream_NextLineReturnsLinesInOrder(t *testing.T) {
	release := make(chan struct{})
	httpenv.Run(t, lineServer(release), func(s *httpenv.Session) {
		stream := s.App.GET("/lines").Stream()
		for i, want := range []string{"line 0", "line 1", "line 2"} {
			if got := stream.NextLine(); got != want {
				t.Errorf("line %d = %q, want %q", i, got, want)
			}
			release <- struct{}{}
		}
	})
}

func TestStream_NextLineFailsAfterTimeout(t *testing.T) {
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		httpenv.Run(t, quietServer(), func(s *httpenv.Session) {
			stream := s.App.GET("/").Stream()
			stream.NextLine()
			stream.NextLine(50 * time.Millisecond)
			t.Error("NextLine did not stop the test")
		})
	})
	if !failed || !strings.Contains(out, "no line within 50ms") || !strings.Contains(out, "received:") {
		t.Errorf("expected a timeout with the received bytes, got failed=%v output:\n%s", failed, out)
	}
	if strings.Contains(out, "did not stop the test") {
		t.Errorf("expected NextLine to stop the test, got output:\n%s", out)
	}
}

func TestStream_NextLineTimeoutUsesFakeClockInBubble(t *testing.T) {
	env, err := httpenv.New(func(*testing.T, *dokime.FactoryContext) http.Handler { return quietServer() })
	if err != nil {
		t.Fatal(err)
	}
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		env.RunInBubble(t, func(s *httpenv.Session) {
			stream := s.App.GET("/").Stream()
			stream.NextLine()
			start := time.Now()
			defer func() {
				if took := time.Since(start); took != time.Hour {
					t.Errorf("fake clock advanced %s, want 1h", took)
				}
			}()
			stream.NextLine(time.Hour)
		})
	})
	if !failed || !strings.Contains(out, "no line within 1h0m0s") || strings.Contains(out, "fake clock advanced") {
		t.Errorf("expected only the timeout failure, got failed=%v output:\n%s", failed, out)
	}
}

func TestStream_NextLineFailsAtEndOfBody(t *testing.T) {
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		httpenv.Run(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("only\n"))
		}), func(s *httpenv.Session) {
			stream := s.App.GET("/").Stream()
			if got := stream.NextLine(); got != "only" {
				t.Errorf("line = %q, want only", got)
			}
			stream.NextLine()
		})
	})
	if !failed || !strings.Contains(out, "the stream ended before the next line") {
		t.Errorf("expected the end of the body as failure, got failed=%v output:\n%s", failed, out)
	}
}

func TestStream_NextEventKeepsLastID(t *testing.T) {
	httpenv.Run(t, sseServer(), func(s *httpenv.Session) {
		stream := s.App.GET("/events").Stream()
		if ev := stream.NextEvent(); ev.Data != "hello" {
			t.Errorf("event 1 = %+v, want data hello", ev)
		}
		if ev := stream.NextEvent(); ev.ID != "7" || ev.Type != "update" {
			t.Errorf("event 2 = %+v, want ID 7 and type update", ev)
		}
		if ev := stream.NextEvent(); ev.ID != "8" {
			t.Errorf("event 3 = %+v, want ID 8", ev)
		}
	})
}

func TestStream_CloseDuringLinesEndsRangeWithoutFailure(t *testing.T) {
	httpenv.Run(t, quietServer(), func(s *httpenv.Session) {
		stream := s.App.GET("/").Stream()
		var got []string
		for line := range stream.Lines() {
			got = append(got, line)
			// Another goroutine closes the stream while the range waits for
			// the next line.
			time.AfterFunc(20*time.Millisecond, stream.Close)
		}
		if len(got) != 1 || got[0] != "hello" {
			t.Errorf("lines = %q, want [hello]", got)
		}
	})
}

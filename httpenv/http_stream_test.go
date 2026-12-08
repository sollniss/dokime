package httpenv_test

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
)

// lineServer writes 3 lines, 1 per step. Before each next line, lineServer
// waits for a release. So a test can show that each line arrived before the
// handler continued.
func lineServer(release <-chan struct{}) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /lines", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		rc := http.NewResponseController(w)
		for i := range 3 {
			fmt.Fprintf(w, "line %d\n", i)
			if err := rc.Flush(); err != nil {
				return
			}
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
	})
	return mux
}

func TestStream_LinesArriveAsWritten(t *testing.T) {
	release := make(chan struct{})
	httpenv.Run(t, lineServer(release), func(s *httpenv.Session) {
		stream := s.App.GET("/lines").Stream().
			Status(http.StatusOK).
			Header("Content-Type", "text/plain")
		var got []string
		for line := range stream.Lines() {
			// The test has the line while the handler still waits for the
			// release. Expect buffers the body, so it cannot see this state.
			got = append(got, line)
			release <- struct{}{}
		}
		if want := []string{"line 0", "line 1", "line 2"}; !slices.Equal(got, want) {
			t.Errorf("lines = %q, want %q", got, want)
		}
		if string(stream.Received()) != "line 0\nline 1\nline 2\n" {
			t.Errorf("Received() = %q", stream.Received())
		}
	})
}

func TestStream_ReadIsAnIOReader(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ndjson", func(w http.ResponseWriter, _ *http.Request) {
		rc := http.NewResponseController(w)
		for i := range 3 {
			fmt.Fprintf(w, `{"n":%d}`+"\n", i)
			_ = rc.Flush()
		}
	})
	httpenv.Run(t, mux, func(s *httpenv.Session) {
		stream := s.App.GET("/ndjson").Stream().Status(http.StatusOK)
		dec := json.NewDecoder(stream)
		var sum int
		for dec.More() {
			var v struct {
				N int `json:"n"`
			}
			if err := dec.Decode(&v); err != nil {
				t.Fatalf("decode: %v", err)
			}
			sum += v.N
		}
		if sum != 3 {
			t.Errorf("sum = %d, want 3", sum)
		}
		sc := bufio.NewScanner(stream)
		if sc.Scan() {
			t.Errorf("read past the end returned %q", sc.Text())
		}
	})
}

// sseServer serves a fixed event stream that uses every field that the
// protocol defines, and also the lines that the parser must skip.
func sseServer() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /events", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		rc := http.NewResponseController(w)
		chunks := []string{
			": a comment the parser skips\n\n",
			"data: hello\n\n",
			"event: update\nid: 7\nretry: 1500\ndata: line one\ndata:line two\n\n",
			"id: 8\n\n",             // no data field: not an event, but the parser keeps the id
			"data\n\n",              // a field name without a value is an empty data line
			"event: cut\ndata: off", // the body ends inside this block, so the parser does not use it
		}
		for _, c := range chunks {
			_, _ = fmt.Fprint(w, c)
			_ = rc.Flush()
		}
	})
	return mux
}

func TestStream_EventsYieldsCompleteEvents(t *testing.T) {
	httpenv.Run(t, sseServer(), func(s *httpenv.Session) {
		stream := s.App.GET("/events").Stream().
			Status(http.StatusOK).
			Header("Content-Type", "text/event-stream")
		var got []httpenv.ServerSentEvent
		for ev := range stream.Events() {
			got = append(got, ev)
		}
		want := []httpenv.ServerSentEvent{
			{Data: "hello"},
			{ID: "7", Type: "update", Data: "line one\nline two", Retry: 1500 * time.Millisecond},
			{ID: "8", Data: ""},
		}
		if !slices.Equal(got, want) {
			t.Errorf("events = %+v, want %+v", got, want)
		}
	})
}

func TestStream_IterationResumesAfterBreak(t *testing.T) {
	t.Run("lines", func(t *testing.T) {
		release := make(chan struct{}, 3)
		release <- struct{}{}
		release <- struct{}{}
		release <- struct{}{}
		httpenv.Run(t, lineServer(release), func(s *httpenv.Session) {
			stream := s.App.GET("/lines").Stream()
			var got []string
			for line := range stream.Lines() {
				got = append(got, line)
				break
			}
			for line := range stream.Lines() {
				got = append(got, line)
			}
			if want := []string{"line 0", "line 1", "line 2"}; !slices.Equal(got, want) {
				t.Errorf("lines = %q, want %q", got, want)
			}
		})
	})

	t.Run("events", func(t *testing.T) {
		httpenv.Run(t, sseServer(), func(s *httpenv.Session) {
			stream := s.App.GET("/events").Stream()
			var first httpenv.ServerSentEvent
			for ev := range stream.Events() {
				first = ev
				break
			}
			var rest int
			for range stream.Events() {
				rest++
			}
			if first.Data != "hello" || rest != 2 {
				t.Errorf("first = %+v, rest = %d", first, rest)
			}
		})
	})
}

func TestStream_CollectBindsWholeBody(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /export", func(w http.ResponseWriter, _ *http.Request) {
		rc := http.NewResponseController(w)
		_, _ = fmt.Fprint(w, `[{"id":1},`)
		_ = rc.Flush()
		_, _ = fmt.Fprint(w, `{"id":2}]`)
	})
	httpenv.Run(t, mux, func(s *httpenv.Session) {
		stream := s.App.GET("/export").Stream().Status(http.StatusOK)
		// The stream keeps the bytes that the test reads before Collect, so
		// the body from Collect is complete.
		var head [3]byte
		if _, err := stream.Read(head[:]); err != nil {
			t.Fatalf("read: %v", err)
		}
		var rows []struct{ ID int }
		stream.Collect().Status(http.StatusOK).As(&rows)
		if len(rows) != 2 || rows[1].ID != 2 {
			t.Errorf("rows = %+v", rows)
		}
	})
}

func TestStream_CollectReportsNothingAfterFailedHead(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /x", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	})
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		httpenv.Run(t, mux, func(s *httpenv.Session) {
			// The head assertion fails. The same chain controls the response
			// from Collect, so the Status assertion of that response reports
			// no more failures.
			s.App.GET("/x").WithName("export").Stream().Status(http.StatusOK).
				Collect().Status(http.StatusOK).Header("X-Never", "checked")
		})
	})
	if !failed {
		t.Fatal("expected the head assertion to fail the test")
	}
	if got := strings.Count(out, "--- failed exchange ---"); got != 1 {
		t.Errorf("failure dump rendered %d times, want 1:\n%s", got, out)
	}
	if !strings.Contains(out, "export: Status(200): assert: expected 200, got 418") {
		t.Errorf("failure does not carry the name and the assertion:\n%s", out)
	}
}

func TestStream_FailureDumpShowsBodySoFar(t *testing.T) {
	release := make(chan struct{})
	_, out := dokimetest.FailedOutput(func(t *testing.T) {
		httpenv.Run(t, lineServer(release), func(s *httpenv.Session) {
			stream := s.App.GET("/lines").Stream()
			for line := range stream.Lines() {
				if line == "line 1" {
					// The handler still waits for the release, so it did not
					// write the third line yet when the assertion fails.
					break
				}
				release <- struct{}{}
			}
			stream.Header("Content-Type", "application/json")
		})
	})
	// The test runner indents every output line, so the test finds each line
	// with its own call to strings.Contains.
	if !strings.Contains(out, "body:     line 0") || !strings.Contains(out, "line 1") ||
		strings.Contains(out, "line 2") {
		t.Errorf("failure dump does not show exactly the lines received so far:\n%s", out)
	}
	if !strings.Contains(out, "(streaming, 14 bytes received so far)") {
		t.Errorf("failure dump does not mark the body as partial:\n%s", out)
	}
}

// foreverServer writes 1 line and closes canceled when the request context
// ends.
func foreverServer(canceled chan<- struct{}) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /forever", func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		_, _ = fmt.Fprintln(w, "tick")
		_ = rc.Flush()
		<-r.Context().Done()
		close(canceled)
	})
	return mux
}

func TestStream_CloseCancelsHandler(t *testing.T) {
	t.Run("Close", func(t *testing.T) {
		canceled := make(chan struct{})
		httpenv.Run(t, foreverServer(canceled), func(s *httpenv.Session) {
			stream := s.App.GET("/forever").Stream().Status(http.StatusOK)
			for line := range stream.Lines() {
				if line == "tick" {
					break
				}
			}
			stream.Close()
			stream.Close() // A second call has no effect.
			select {
			case <-canceled:
			case <-time.After(5 * time.Second):
				t.Error("handler context was not canceled by Close")
			}
			if _, err := stream.Read(make([]byte, 1)); err == nil {
				t.Error("Read after Close did not report an error")
			}
		})
	})

	t.Run("end of the test", func(t *testing.T) {
		canceled := make(chan struct{})
		env, err := httpenv.New(func(*testing.T, *dokime.FactoryContext) http.Handler {
			return foreverServer(canceled)
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Run("abandons the stream", func(t *testing.T) {
			env.Run(t, func(s *httpenv.Session) {
				s.App.GET("/forever").Stream().Status(http.StatusOK)
			})
		})
		select {
		case <-canceled:
		case <-time.After(5 * time.Second):
			t.Error("an abandoned stream was not closed at the end of the test")
		}
	})
}

func TestStream_FakeClockAdvancesInBubble(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ticks", func(w http.ResponseWriter, _ *http.Request) {
		rc := http.NewResponseController(w)
		for i := range 3 {
			// In a bubble, a Read call that waits on the in-process network
			// is durably blocked. So the clock of the bubble goes to the end of
			// the sleep without help from the test.
			time.Sleep(time.Second)
			fmt.Fprintf(w, "tick %d\n", i)
			if err := rc.Flush(); err != nil {
				return
			}
		}
	})
	env, err := httpenv.New(func(*testing.T, *dokime.FactoryContext) http.Handler { return mux })
	if err != nil {
		t.Fatal(err)
	}
	env.RunInBubble(t, func(s *httpenv.Session) {
		start := time.Now()
		stream := s.App.GET("/ticks").Stream().Status(http.StatusOK)
		var got []string
		for line := range stream.Lines() {
			got = append(got, line)
		}
		if want := []string{"tick 0", "tick 1", "tick 2"}; !slices.Equal(got, want) {
			t.Errorf("lines = %q, want %q", got, want)
		}
		if elapsed := time.Since(start); elapsed != 3*time.Second {
			t.Errorf("fake clock advanced %s, want 3s", elapsed)
		}
	})
}

// streamProbe records the interceptor steps that ran for a send.
type streamProbe struct {
	httpenv.BaseSendOption

	phases []string
}

func (p *streamProbe) InterceptSend(*testing.T, *httpenv.SendContext) httpenv.SendSteps {
	p.phases = append(p.phases, "request")
	return httpenv.SendSteps{
		OnHeaders: func(*testing.T, *httpenv.Response) {
			p.phases = append(p.phases, "head")
		},
		OnComplete: func(*testing.T, *httpenv.Response) {
			p.phases = append(p.phases, "response")
		},
	}
}

func TestStream_ResponseHooksRunOnlyAtCollect(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /x", func(w http.ResponseWriter, r *http.Request) {
		// The WithBeforeRequest hook sets the header. The status assertions of
		// the sub-tests fail without it.
		if r.Header.Get("X-Hook") != "set" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte("a\nb\n"))
	})
	mux.HandleFunc("GET /cut", func(w http.ResponseWriter, _ *http.Request) {
		// The body ends before the length that the header declares.
		w.Header().Set("Content-Length", "100")
		_, _ = w.Write([]byte("partial"))
		_ = http.NewResponseController(w).Flush()
		panic(http.ErrAbortHandler)
	})
	run := func(t *testing.T, body func(s *httpenv.Session, probe *streamProbe)) (hooks, phases []string) {
		t.Helper()
		probe := &streamProbe{}
		httpenv.Run(t, mux, func(s *httpenv.Session) { body(s, probe) },
			httpenv.WithBeforeRequest(func(_ *httpenv.Session, r *http.Request) {
				hooks = append(hooks, "before")
				r.Header.Set("X-Hook", "set")
			}),
			httpenv.WithAfterRequest(func(_ *httpenv.Session, _ *http.Request, resp *httpenv.Response) {
				hooks = append(hooks, "after:"+string(resp.Body))
			}),
		)
		return hooks, probe.phases
	}

	t.Run("collect", func(t *testing.T) {
		hooks, phases := run(t, func(s *httpenv.Session, probe *streamProbe) {
			stream := s.App.GET("/x").Stream(probe).Status(http.StatusOK)
			for range stream.Lines() {
				break // Collect reads the rest of the body.
			}
			stream.Collect()
			stream.Collect()
		})
		if !slices.Equal(hooks, []string{"before", "after:a\nb\n"}) {
			t.Errorf("hooks = %q, want before, then after with the full body", hooks)
		}
		if !slices.Equal(phases, []string{"request", "head", "response"}) {
			t.Errorf("interceptor phases = %v, want [request head response]", phases)
		}
	})

	t.Run("cut off", func(t *testing.T) {
		// The hooks and the interceptors need the full body.
		hooks, phases := run(t, func(s *httpenv.Session, probe *streamProbe) {
			stream := s.App.GET("/cut").Stream(probe).Status(http.StatusOK)
			if _, err := io.ReadAll(stream); err == nil {
				t.Error("expected an error for the cut-off body")
			}
			stream.Collect()
		})
		if !slices.Equal(hooks, []string{"before"}) {
			t.Errorf("hooks = %q, want [before]", hooks)
		}
		if !slices.Equal(phases, []string{"request", "head"}) {
			t.Errorf("interceptor phases = %v, want [request head]", phases)
		}
	})

	t.Run("close", func(t *testing.T) {
		hooks, phases := run(t, func(s *httpenv.Session, probe *streamProbe) {
			s.App.GET("/x").Stream(probe).Status(http.StatusOK).Close()
		})
		if !slices.Equal(hooks, []string{"before"}) {
			t.Errorf("hooks = %v, want [before]", hooks)
		}
		if !slices.Equal(phases, []string{"request", "head"}) {
			t.Errorf("interceptor phases = %v, want [request head]", phases)
		}
	})
}

// headersStep is an interceptor with only an OnHeaders step.
type headersStep struct {
	httpenv.BaseSendOption

	fn func(t *testing.T, resp *httpenv.Response)
}

func (o *headersStep) InterceptSend(*testing.T, *httpenv.SendContext) httpenv.SendSteps {
	return httpenv.SendSteps{OnHeaders: o.fn}
}

// forEachNetwork calls fn for each network of forEachMode, with HTTP/1.1 and
// with [httpenv.WithTLS] and HTTP/2. The sub-tests run one after the other.
func forEachNetwork(t *testing.T, handler http.Handler, fn func(t *testing.T, run runFunc)) {
	t.Helper()
	t.Run("http1", func(t *testing.T) { forEachMode(t, handler, nil, fn) })
	t.Run("tls", func(t *testing.T) {
		forEachMode(t, handler, []dokime.EnvironmentOption{httpenv.WithTLS()}, fn)
	})
}

// sendKind is a kind of send. The function [sendKind.send] sends a GET request
// to the given path with the given send options and returns the body.
type sendKind struct {
	name string
	send func(s *httpenv.Session, path string, opts ...httpenv.SendOption) string
}

// sendKinds returns a normal send and a stream send that collects the body.
func sendKinds() []sendKind {
	return []sendKind{
		{"expect", func(s *httpenv.Session, path string, opts ...httpenv.SendOption) string {
			return s.App.GET(path).Expect(opts...).String()
		}},
		{"stream", func(s *httpenv.Session, path string, opts ...httpenv.SendOption) string {
			return s.App.GET(path).Stream(opts...).Collect().String()
		}},
	}
}

func TestSendSteps_HeadRunsBeforeBody(t *testing.T) {
	// Each send makes a new channel. Inside a bubble, the channel must belong
	// to the bubble, so the fake clock can advance.
	var release chan struct{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /slow", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Head", "yes")
		w.WriteHeader(http.StatusAccepted)
		_ = http.NewResponseController(w).Flush()
		// Only the OnHeaders step releases the body.
		select {
		case <-release:
			_, _ = w.Write([]byte("released"))
		case <-time.After(5 * time.Second):
			_, _ = w.Write([]byte("timeout"))
		}
	})
	for _, kind := range sendKinds() {
		t.Run(kind.name, func(t *testing.T) {
			forEachNetwork(t, mux, func(t *testing.T, run runFunc) {
				var status int
				var header string
				var streaming bool
				bodyLen := -1
				head := &headersStep{fn: func(_ *testing.T, resp *httpenv.Response) {
					status, header = resp.Raw.StatusCode, resp.Raw.Header.Get("X-Head")
					streaming, bodyLen = resp.Streaming(), len(resp.Body)
					close(release)
				}}
				run(t, func(s *httpenv.Session) {
					release = make(chan struct{})
					if body := kind.send(s, "/slow", head); body != "released" {
						t.Errorf("body = %q, want %q: the OnHeaders step did not run before the body", body, "released")
					}
				})
				if status != http.StatusAccepted || header != "yes" || !streaming || bodyLen != 0 {
					t.Errorf(
						"OnHeaders step saw status %d, X-Head %q, streaming %v, body length %d, want 202, yes, true, 0",
						status, header, streaming, bodyLen,
					)
				}
			})
		})
	}
}

func TestSendSteps_HeadThatStopsWorkerClosesBody(t *testing.T) {
	// FailNow stops only the worker of Concurrent. So the session continues.
	// The cleanup of the session does not close the stream. Each send makes a
	// new channel. Inside a bubble, the channel must belong to the bubble, so
	// the fake clock can advance.
	var canceled chan struct{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /forever", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintln(w, "tick")
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
		close(canceled)
	})
	stop := &headersStep{fn: func(t *testing.T, _ *httpenv.Response) { t.FailNow() }}
	for _, kind := range sendKinds() {
		t.Run(kind.name, func(t *testing.T) {
			forEachNetwork(t, mux, func(t *testing.T, run runFunc) {
				closed := false
				failed := dokimetest.Failed(func(t *testing.T) {
					run(t, func(s *httpenv.Session) {
						canceled = make(chan struct{})
						s.Concurrent(1, func(_ dokime.TestingT, s *httpenv.Session, _ int) int {
							kind.send(s, "/forever", stop)
							return 0
						})
						select {
						case <-canceled:
							closed = true
						case <-time.After(5 * time.Second):
						}
					})
				})
				if !failed {
					t.Fatal("the OnHeaders step did not fail the test")
				}
				if !closed {
					t.Error("the body stayed open after an OnHeaders step stopped the worker")
				}
			})
		})
	}
}

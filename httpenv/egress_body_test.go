package httpenv_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
)

// relayApp sends the bodies between its caller and an upstream, 1 line at a
// time in both directions. A test can thus show that bytes go through the
// egress when the writer writes them, not when the body ends.
func relayApp(client *http.Client) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /relay", func(w http.ResponseWriter, r *http.Request) {
		req, _ := http.NewRequestWithContext(r.Context(), http.MethodGet,
			"https://"+callerTargetHost+"/feed", nil)
		resp, err := client.Do(req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		rc := http.NewResponseController(w)
		w.WriteHeader(http.StatusOK)
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			fmt.Fprintf(w, "relayed %s\n", sc.Text())
			_ = rc.Flush()
		}
		if sc.Err() != nil {
			return
		}
	})
	mux.HandleFunc("POST /upload", func(w http.ResponseWriter, r *http.Request) {
		req, _ := http.NewRequestWithContext(r.Context(), http.MethodPost,
			"https://"+callerTargetHost+"/ingest", r.Body)
		resp, err := client.Do(req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(body)
	})
	mux.HandleFunc("GET /peek", func(w http.ResponseWriter, r *http.Request) {
		req, _ := http.NewRequestWithContext(r.Context(), http.MethodGet,
			"https://"+callerTargetHost+"/feed", nil)
		resp, err := client.Do(req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		line, _ := bufio.NewReader(resp.Body).ReadString('\n')
		_ = resp.Body.Close()
		_, _ = io.WriteString(w, line)
	})
	mux.HandleFunc("GET /ignore", func(w http.ResponseWriter, r *http.Request) {
		req, _ := http.NewRequestWithContext(r.Context(), http.MethodGet,
			"https://"+callerTargetHost+"/feed", nil)
		resp, err := client.Do(req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		_ = resp.Body.Close()
		w.WriteHeader(http.StatusOK)
	})
	return mux
}

// feedStub is a fake upstream. "GET /feed" writes the lines. "POST /ingest"
// reads the lines of the request body. After each line, the routes wait for a
// value on the release channel.
func feedStub(lines []string, release <-chan struct{}) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /feed", func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		for _, l := range lines {
			fmt.Fprintln(w, l)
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
	mux.HandleFunc("POST /ingest", func(w http.ResponseWriter, r *http.Request) {
		sc := bufio.NewScanner(r.Body)
		var n int
		for sc.Scan() {
			n++
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		if err := sc.Err(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		fmt.Fprintf(w, "%d lines", n)
	})
	return mux
}

func newRelayEnv(t *testing.T, opts ...dokime.EnvironmentOption) *httpenv.Environment {
	t.Helper()
	env, err := httpenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler { return relayApp(httpenv.EgressClientFor(s)) },
		opts...,
	)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestEgress_ResponseStreamsToApplication(t *testing.T) {
	release := make(chan struct{})
	env := newRelayEnv(t, httpenv.WithUpstream(callerTargetHost, feedStub([]string{"a", "b", "c"}, release)))
	env.Run(t, func(s *httpenv.Session) {
		stream := s.App.GET("/relay").Stream().Status(http.StatusOK)
		var got []string
		for line := range stream.Lines() {
			// The fake upstream still waits on the release channel, so the
			// line went through the egress before the upstream body ended.
			got = append(got, line)
			release <- struct{}{}
		}
		if want := []string{"relayed a", "relayed b", "relayed c"}; !slices.Equal(got, want) {
			t.Errorf("lines = %q, want %q", got, want)
		}
		sent := s.HTTPUpstream(callerTargetHost).Calls("GET /feed").Count(1).Last()
		if sent.String() != "a\nb\nc\n" {
			t.Errorf("recorded upstream body = %q", sent.String())
		}
	})
}

func TestEgress_RequestBodyStreamsToUpstream(t *testing.T) {
	release := make(chan struct{})
	env := newRelayEnv(t, httpenv.WithUpstream(callerTargetHost, feedStub(nil, release)))
	env.Run(t, func(s *httpenv.Session) {
		pr, pw := io.Pipe()
		done := make(chan struct{})
		go func() {
			defer close(done)
			defer pw.Close()
			for _, l := range []string{"one", "two"} {
				_, _ = fmt.Fprintln(pw, l)
				// The fake upstream takes the value only after it read the
				// line, so each line goes through the egress before the next.
				select {
				case release <- struct{}{}:
				case <-time.After(5 * time.Second):
					t.Error("upstream did not read the line as it was written")
					return
				}
			}
		}()
		s.App.POST("/upload").
			BodyStream(func() (io.Reader, error) { return pr, nil }).
			Expect().Status(http.StatusOK)
		<-done
		sent := s.HTTPUpstream(callerTargetHost).Calls("POST /ingest").Count(1).Last()
		if got := string(sent.Response.Request.BodyBytes()); got != "one\ntwo\n" {
			t.Errorf("recorded request body = %q", got)
		}
		if sent.String() != "2 lines" {
			t.Errorf("upstream answered %q", sent.String())
		}
	})
}

func TestEgress_DuplexReturnsAtResponseHead(t *testing.T) {
	// The upstream sends the response head at once. Then it writes each line of
	// the request body back. RoundTrip returns at the response head, while the
	// application still writes the request body.
	echo := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		_ = rc.EnableFullDuplex()
		w.WriteHeader(http.StatusOK)
		_ = rc.Flush()
		sc := bufio.NewScanner(r.Body)
		for sc.Scan() {
			_, _ = fmt.Fprintf(w, "echo %s\n", sc.Text())
			_ = rc.Flush()
		}
	})
	env := newCallerEnv(t, httpenv.WithUpstream(callerTargetHost, echo))
	env.Run(t, func(s *httpenv.Session) {
		pr, pw := io.Pipe()
		req, _ := http.NewRequestWithContext(s.Context(), http.MethodPost,
			"https://"+callerTargetHost+"/echo", pr)
		type result struct {
			resp *http.Response
			err  error
		}
		got := make(chan result, 1)
		go func() {
			resp, err := httpenv.EgressClientFor(s).Do(req)
			got <- result{resp, err}
		}()
		go func() { _, _ = io.WriteString(pw, "one\n") }()
		select {
		case r := <-got:
			if r.err != nil {
				t.Fatalf("Do: %v", r.err)
			}
			line, _ := bufio.NewReader(r.resp.Body).ReadString('\n')
			if line != "echo one\n" {
				t.Errorf("line = %q, want %q", line, "echo one\n")
			}
			_ = pw.Close()
			_ = r.resp.Body.Close()
		case <-time.After(2 * time.Second):
			_ = pw.Close()
			if r := <-got; r.resp != nil {
				_ = r.resp.Body.Close()
			}
			t.Fatal("RoundTrip did not return within 2s of the response head, " +
				"want a return while the request body is open")
		}
	})
}

func TestHTTPCall_EmptyResponseNeedsNoCloseForAssertions(t *testing.T) {
	// The application does not close a response without a body, as net/http
	// allows. The assertions on the call do not wait for that body.
	noContent := httpenv.WithUpstream(callerTargetHost, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	fallback := httpenv.WithEgressFallback(httpenv.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusNoContent, Status: "204 No Content",
			Header: http.Header{}, Body: http.NoBody, Request: r,
		}, nil
	}))
	for _, tc := range []struct {
		name   string
		method string
		opts   []dokime.EnvironmentOption
	}{
		{name: "http2", method: http.MethodGet, opts: []dokime.EnvironmentOption{noContent}},
		{name: "http1", method: http.MethodGet, opts: []dokime.EnvironmentOption{noContent, httpenv.WithoutUpstreamHTTP2()}},
		{name: "head", method: http.MethodHead, opts: []dokime.EnvironmentOption{noContent}},
		{name: "fallback", method: http.MethodGet, opts: []dokime.EnvironmentOption{fallback}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newCallerEnv(t, tc.opts...)
			env.Run(t, func(s *httpenv.Session) {
				req, _ := http.NewRequestWithContext(s.Context(), tc.method, "https://"+callerTargetHost+"/x", nil)
				resp, err := httpenv.EgressClientFor(s).Do(req)
				if err != nil {
					t.Fatal(err)
				}
				if resp.Body != http.NoBody {
					t.Errorf("response body = %T, want http.NoBody as from net/http", resp.Body)
				}
				done := make(chan []byte, 1)
				go func() {
					done <- s.Egress().Calls(tc.method + " /x").Last().Status(http.StatusNoContent).Body()
				}()
				select {
				case body := <-done:
					if len(body) != 0 {
						t.Errorf("recorded body = %q, want empty", body)
					}
				case <-time.After(2 * time.Second):
					t.Fatal("the assertion on the call waits for the empty response body")
				}
			})
		})
	}
}

func TestEgressRule_WrapReadsUploadAfterNoBodyResponse(t *testing.T) {
	env := newCallerEnv(t)
	env.Run(t, func(s *httpenv.Session) {
		s.Egress().On("POST "+uploadURL).Respond(http.StatusNoContent, "")
		read := make(chan string, 1)
		rule := s.Egress().On("POST " + uploadURL)
		rule.Wrap(func(r *http.Request, next httpenv.RoundTripFunc) (*http.Response, error) {
			downstream := r.Clone(r.Context())
			downstream.Body, downstream.GetBody, downstream.ContentLength = http.NoBody, nil, 0
			resp, err := next(downstream)
			if err != nil {
				_ = r.Body.Close()
				return nil, err
			}
			go func() {
				b, _ := io.ReadAll(r.Body)
				_ = r.Body.Close()
				read <- string(b)
			}()
			return resp, nil
		})

		pr, pw := io.Pipe()
		defer pr.Close()
		defer pw.Close()
		req, _ := http.NewRequestWithContext(s.Context(), http.MethodPost, uploadURL, pr)
		resp, err := doWithin(t, s.EgressClient(), req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent || resp.Body != http.NoBody {
			t.Fatalf("got %s with body %T, want 204 with http.NoBody", resp.Status, resp.Body)
		}
		call := dokime.MustExchangeOf[*httpenv.HTTPCall](s.Egress().Calls("POST /v1/upload").Calls().Last())
		if got := bodyWithin(t, call); got != "" {
			t.Errorf("recorded response body = %q, want empty", got)
		}
		// No upload bytes are available until the application has the response.
		if _, err = io.WriteString(pw, "payload"); err != nil {
			t.Fatal(err)
		}
		_ = pw.Close()
		if got := <-read; got != "payload" {
			t.Errorf("Wrap read %q, want payload", got)
		}
		checkRecordedBodyWithin(t, call, "payload")
	})
}

func TestHTTPCall_RecordsSentBodyAfterEarlyResponse(t *testing.T) {
	// The upstream answers after the first byte of the request body. The
	// application gets the response while it still writes the body. The
	// recorded request body holds exactly the bytes that the application
	// could send.
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadFull(r.Body, make([]byte, 1))
		w.WriteHeader(http.StatusRequestEntityTooLarge)
	})
	env := newCallerEnv(t, httpenv.WithUpstream(callerTargetHost, upstream))
	env.Run(t, func(s *httpenv.Session) {
		pr, pw := io.Pipe()
		req, _ := http.NewRequestWithContext(s.Context(), http.MethodPost,
			"https://"+callerTargetHost+"/upload", pr)
		var sent strings.Builder
		written := make(chan struct{})
		go func() {
			defer close(written)
			for _, chunk := range []string{"a", "b", "c"} {
				if _, err := io.WriteString(pw, chunk); err != nil {
					return
				}
				sent.WriteString(chunk)
				time.Sleep(50 * time.Millisecond)
			}
			_ = pw.Close()
		}()
		resp, err := httpenv.EgressClientFor(s).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		call := s.HTTPUpstream(callerTargetHost).Calls("POST /upload").Last()
		got := string(call.Response.Request.BodyBytes())
		<-written
		if got == "" || got != sent.String() {
			t.Errorf("recorded request body = %q, want the sent bytes %q", got, sent.String())
		}
	})
}

func TestHTTPCall_UnreadUploadEndsAfterResponse(t *testing.T) {
	// The upstream answers without a read of the body. A real transport stops
	// the upload and closes the body, so the writer of the application gets an
	// error instead of a copy without end.
	upstream := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	})
	for _, tc := range []struct {
		name string
		opts []dokime.EnvironmentOption
		rule bool
	}{
		{name: "http2"},
		{name: "http1", opts: []dokime.EnvironmentOption{httpenv.WithoutUpstreamHTTP2()}},
		{name: "rule", rule: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := append([]dokime.EnvironmentOption{httpenv.WithUpstream(callerTargetHost, upstream)}, tc.opts...)
			env := newCallerEnv(t, opts...)
			env.Run(t, func(s *httpenv.Session) {
				if tc.rule {
					s.Egress().On("POST /upload").Respond(http.StatusUnauthorized, "")
				}
				uploadUntilClosed(t, s)
			})
		})
	}
}

// uploadUntilClosed sends a body without end to the upstream and checks that
// the write of the application fails soon after the response.
func uploadUntilClosed(t *testing.T, s *httpenv.Session) {
	t.Helper()
	pr, pw := io.Pipe()
	req, _ := http.NewRequestWithContext(context.WithoutCancel(s.Context()), http.MethodPost,
		"https://"+callerTargetHost+"/upload", pr)
	writeErr := make(chan error, 1)
	var total atomic.Int64
	go func() {
		chunk := make([]byte, 32<<10)
		for {
			n, err := pw.Write(chunk)
			total.Add(int64(n))
			if err != nil {
				writeErr <- err
				return
			}
		}
	}()
	resp, err := httpenv.EgressClientFor(s).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	select {
	case werr := <-writeErr:
		if !errors.Is(werr, io.ErrClosedPipe) {
			t.Errorf("write error = %v, want %v", werr, io.ErrClosedPipe)
		}
	case <-time.After(2 * time.Second):
		_ = pr.CloseWithError(errors.New("test end"))
		t.Fatalf("the upload did not end within 2s, %d bytes copied", total.Load())
	}
}

func TestHTTPCall_RecordsWhatApplicationReceived(t *testing.T) {
	// The upstream sends the whole body in 1 write and returns. The call
	// holds what reached the application, as a capture of the traffic on
	// the side of the client would show.
	mux := http.NewServeMux()
	mux.HandleFunc("GET /feed", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "a\nb\nc\n")
	})
	for _, tc := range []struct {
		path string
		want string
		note string
	}{
		// The buffered reader of the application reads the whole body,
		// though the application uses only the first line.
		{path: "/peek", want: "a\nb\nc\n"},
		// The application closes the body unread, so the client hangs up.
		{path: "/ignore", want: "", note: "closed the body after 0 of 6 bytes"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			env := newRelayEnv(t, httpenv.WithUpstream(callerTargetHost, mux))
			env.Run(t, func(s *httpenv.Session) {
				s.App.GET(tc.path).Expect().Status(http.StatusOK)
				calls := s.HTTPUpstream(callerTargetHost).Calls("GET /feed").Calls()
				call := dokime.MustExchangeOf[*httpenv.HTTPCall](calls.Last())
				if got := bodyWithin(t, call); got != tc.want {
					t.Errorf("Body() = %q, want %q", got, tc.want)
				}
				recorded, _ := io.ReadAll(call.Response.Body)
				if string(recorded) != tc.want {
					t.Errorf("Response.Body = %q, want %q", recorded, tc.want)
				}
				dump := call.DescribeDetail(true)
				if tc.note != "" && !strings.Contains(dump, tc.note) {
					t.Errorf("the dump does not say %q:\n%s", tc.note, dump)
				}
				if tc.note == "" && strings.Contains(dump, "closed the body") {
					t.Errorf("the dump marks the full body as cut:\n%s", dump)
				}
			})
		})
	}
}

func TestHTTPCall_EarlyCloseHangsUp(t *testing.T) {
	// The handler sends 10 of 20 bytes and waits. The application reads 4
	// bytes and closes the body. As over a real network, the handler sees
	// the hang-up, and the call holds the 4 bytes.
	for _, tc := range hangUpCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			handler, hungUp := halfSentBody()
			env := newCallerEnv(t, tc.opts(handler)...)
			env.Run(t, func(s *httpenv.Session) {
				if tc.rule {
					s.Egress().On("GET /v1/x").Handle(handler)
				}
				call := readAndClose(t, s, 4)
				waitHungUp(t, hungUp)
				checkCutCall(t, call, "0123", "closed the body after 4 of 20 bytes")
			})
		})
	}
}

func TestHTTPCall_ObserverWaitsForApplication(t *testing.T) {
	// The handler sent 10 bytes, the application read 4. The test reads the
	// recorded response and gets only the bytes that the application read.
	// So the test does not take the backpressure off the upstream.
	for _, tc := range hangUpCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			handler, _ := halfSentBody()
			env := newCallerEnv(t, tc.opts(handler)...)
			env.Run(t, func(s *httpenv.Session) {
				if tc.rule {
					s.Egress().On("GET /v1/x").Handle(handler)
				}
				resp, _ := openBody(t, s)
				defer resp.Body.Close()
				readN(t, resp.Body, 4)
				call := lastCall(s)

				observed := make(chan string, 1)
				go func() {
					buf := make([]byte, 64)
					n, _ := io.ReadAtLeast(call.Response.Body, buf, 6)
					observed <- string(buf[:n])
				}()
				body := make(chan []byte, 1)
				go func() { body <- call.Body() }()
				select {
				case got := <-observed:
					t.Fatalf("the observer read %q before the application", got)
				case got := <-body:
					t.Fatalf("Body() returned %q while the application reads", got)
				case <-time.After(50 * time.Millisecond):
				}
				readN(t, resp.Body, 2)
				if got := <-observed; got != "012345" {
					t.Errorf("observer = %q, want %q", got, "012345")
				}
				_ = resp.Body.Close()
				if got := string(<-body); got != "012345" {
					t.Errorf("Body() = %q, want %q", got, "012345")
				}
			})
		})
	}
}

func TestHTTPCall_ContextEndHangsUp(t *testing.T) {
	// The context of the request ends while the application reads the body.
	// As with a real transport, the handler sees the hang-up, and the next
	// read of the application returns the error of the context.
	for _, tc := range hangUpCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			handler, hungUp := halfSentBody()
			env := newCallerEnv(t, tc.opts(handler)...)
			env.Run(t, func(s *httpenv.Session) {
				if tc.rule {
					s.Egress().On("GET /v1/x").Handle(handler)
				}
				resp, cancel := openBody(t, s)
				defer resp.Body.Close()
				readN(t, resp.Body, 4)
				// The read waits for the rest when the context ends.
				if err := readDuring(resp.Body, cancel); !errors.Is(err, context.Canceled) {
					t.Errorf("read during the end of the context: %v, want %v", err, context.Canceled)
				}
				waitHungUp(t, hungUp)
				if _, err := resp.Body.Read(make([]byte, 8)); !errors.Is(err, context.Canceled) {
					t.Errorf("read after the end of the context: %v, want %v", err, context.Canceled)
				}
				checkCutCall(t, lastCall(s), "0123456789", "the context of the request ended after 10 of 20 bytes")
			})
		})
	}
}

// halfSentBody returns a handler that sends 10 of 20 bytes and waits for the
// hang-up of the client. The channel closes at the hang-up.
func halfSentBody() (http.Handler, <-chan struct{}) {
	hungUp := make(chan struct{})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "20")
		_, _ = io.WriteString(w, "0123456789")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
			close(hungUp)
		case <-time.After(5 * time.Second):
		}
	}), hungUp
}

// hangUpCase is a way for the test to reach the handler of an upstream.
type hangUpCase struct {
	name string
	opts func(h http.Handler) []dokime.EnvironmentOption
	// rule is true if the test adds the handler with an egress rule.
	rule bool
}

func hangUpCases(t *testing.T) []hangUpCase {
	t.Helper()
	upstream := func(extra ...dokime.EnvironmentOption) func(http.Handler) []dokime.EnvironmentOption {
		return func(h http.Handler) []dokime.EnvironmentOption {
			return append(extra, httpenv.WithUpstream("api.payments.example", h))
		}
	}
	return []hangUpCase{
		{name: "upstream", opts: upstream()},
		{name: "upstream http1", opts: upstream(httpenv.WithoutUpstreamHTTP2())},
		{name: "upstream plain http", opts: upstream(httpenv.WithoutUpstreamTLS())},
		{name: "Handle rule", opts: upstream(), rule: true},
		{name: "fallback", opts: func(h http.Handler) []dokime.EnvironmentOption {
			srv := httptest.NewServer(h)
			t.Cleanup(srv.Close)
			addr := srv.Listener.Addr().String()
			fallback := httpenv.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
				r = r.Clone(r.Context())
				r.URL.Scheme, r.URL.Host, r.Host = "http", addr, addr
				return srv.Client().Transport.RoundTrip(r)
			})
			return []dokime.EnvironmentOption{httpenv.WithEgressFallback(fallback)}
		}},
	}
}

// openBody sends GET /v1/x to api.payments.example and returns the response
// and the cancel function of the context of the request.
func openBody(t *testing.T, s *httpenv.Session) (*http.Response, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(s.Context())
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.payments.example/v1/x", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := s.EgressClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp, cancel
}

// bodyWithin returns the recorded body of call. It fails the test if
// [httpenv.HTTPCall.Body] blocks for 2s.
func bodyWithin(t *testing.T, call *httpenv.HTTPCall) string {
	t.Helper()
	got := make(chan []byte, 1)
	go func() { got <- call.Body() }()
	select {
	case b := <-got:
		return string(b)
	case <-time.After(2 * time.Second):
		t.Fatal("Body() blocked for 2s")
		return ""
	}
}

// checkCutCall checks the recorded body of a call that ended before the end of
// its body, and the note of the dump.
func checkCutCall(t *testing.T, call *httpenv.HTTPCall, want, note string) {
	t.Helper()
	if got := bodyWithin(t, call); got != want {
		t.Errorf("Body() = %q, want %q", got, want)
	}
	if dump := call.DescribeDetail(true); !strings.Contains(dump, note) {
		t.Errorf("the dump does not say %q:\n%s", note, dump)
	}
}

// readDuring reads r to its end and calls end while the read waits. It
// returns the error of the read.
func readDuring(r io.Reader, end func()) error {
	blocked := make(chan error, 1)
	go func() {
		_, err := io.ReadAll(r)
		blocked <- err
	}()
	time.Sleep(10 * time.Millisecond)
	end()
	return <-blocked
}

// waitHungUp waits until the handler saw the hang-up of the client.
func waitHungUp(t *testing.T, hungUp <-chan struct{}) {
	t.Helper()
	select {
	case <-hungUp:
	case <-time.After(2 * time.Second):
		t.Fatal("the handler did not see the hang-up within 2s")
	}
}

// readN reads exactly n bytes from r.
func readN(t *testing.T, r io.Reader, n int) {
	t.Helper()
	if _, err := io.ReadFull(r, make([]byte, n)); err != nil {
		t.Fatal(err)
	}
}

// lastCall returns the last recorded call of GET /v1/x.
func lastCall(s *httpenv.Session) *httpenv.HTTPCall {
	return dokime.MustExchangeOf[*httpenv.HTTPCall](s.Egress().Calls("GET /v1/x").Calls().Last())
}

// readAndClose sends GET /v1/x to api.payments.example, reads n bytes of the
// response body, and closes the body. Close must return at once. It returns
// the recorded call.
func readAndClose(t *testing.T, s *httpenv.Session, n int) *httpenv.HTTPCall {
	t.Helper()
	resp, _ := openBody(t, s)
	if n > 0 {
		readN(t, resp.Body, n)
	}
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		_ = resp.Body.Close()
	}()
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("Close waited for the upstream")
	}
	return lastCall(s)
}

// endlessBody returns a request body that never ends. The writer stops when
// the egress closes the body. The channel receives the error of the writer.
func endlessBody() (io.Reader, <-chan error) {
	pr, pw := io.Pipe()
	stopped := make(chan error, 1)
	go func() {
		chunk := []byte(strings.Repeat("x", 1024))
		for {
			if _, err := pw.Write(chunk); err != nil {
				stopped <- err
				return
			}
		}
	}()
	return pr, stopped
}

const uploadURL = "https://api.payments.example/v1/upload"

// doWithin sends the request and fails the test if Do does not return in time.
func doWithin(t *testing.T, client *http.Client, req *http.Request) (*http.Response, error) {
	t.Helper()
	type result struct {
		resp *http.Response
		err  error
	}
	done := make(chan result, 1)
	go func() {
		resp, err := client.Do(req)
		done <- result{resp, err}
	}()
	select {
	case r := <-done:
		return r.resp, r.err
	case <-time.After(5 * time.Second):
		t.Fatal("Do did not return")
		return nil, errors.New("unreachable")
	}
}

func TestEgress_TransportErrorClosesRequestBody(t *testing.T) {
	// A real transport closes the request body after an error. The egress
	// must not read the rest of a body that never ends.
	sentinel := errors.New("connection refused")
	env := newCallerEnv(t)
	env.Run(t, func(s *httpenv.Session) {
		s.Egress().On("POST " + uploadURL).ReturnError(sentinel)
		body, stopped := endlessBody()
		req, err := http.NewRequestWithContext(s.Context(), http.MethodPost, uploadURL, body)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = doWithin(t, s.EgressClient(), req); !errors.Is(err, sentinel) {
			t.Fatalf("Do: got %v, want %v", err, sentinel)
		}
		if writeErr := <-stopped; !errors.Is(writeErr, io.ErrClosedPipe) {
			t.Errorf("the writer of the body got %v, want io.ErrClosedPipe", writeErr)
		}
		if e := s.Egress().Calls("POST /v1/upload").Count(1).Err(0); !errors.Is(e, sentinel) {
			t.Errorf("recorded error: got %v, want %v", e, sentinel)
		}
	})
}

func TestEgress_EndOfRequestContextStopsDuplexUpload(t *testing.T) {
	// The rule answers 200 at once and reads the request body without end.
	// So only the end of the context of the request stops the upload.
	env := newCallerEnv(t)
	env.Run(t, func(s *httpenv.Session) {
		received := make(chan struct{})
		s.Egress().On("POST " + uploadURL).Handle(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			if _, err := io.ReadFull(r.Body, make([]byte, 1)); err != nil {
				return
			}
			close(received)
			_, _ = io.Copy(io.Discard, r.Body)
		}))
		body, stopped := endlessBody()
		ctx, cancel := context.WithCancel(s.Context())
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, uploadURL, body)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := doWithin(t, s.EgressClient(), req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		select {
		case <-received:
		case <-time.After(5 * time.Second):
			t.Fatal("the upstream did not receive the upload")
		}
		select {
		case writeErr := <-stopped:
			t.Fatalf("the upload stopped before the end of the context: %v", writeErr)
		default:
		}
		cancel()
		select {
		case writeErr := <-stopped:
			if !errors.Is(writeErr, io.ErrClosedPipe) {
				t.Errorf("the writer of the body got %v, want io.ErrClosedPipe", writeErr)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the end of the context did not stop the upload")
		}
	})
}

func TestEgress_BodyEndsWhereApplicationHungUp(t *testing.T) {
	// The upstream body never ends. The application reads 1 line and closes
	// the body. The copy in the call ends there, so the test does not block.
	env := newRelayEnv(t, httpenv.WithUpstream(callerTargetHost, feedStub([]string{"a", "b"}, nil)))
	env.Run(t, func(s *httpenv.Session) {
		resp := s.App.GET("/peek").Expect().Status(http.StatusOK)
		if resp.String() != "a\n" {
			t.Errorf("application relayed %q", resp.String())
		}
		sent := s.HTTPUpstream(callerTargetHost).Calls("GET /feed").Count(1).Last()
		if sent.String() != "a\n" {
			t.Errorf("recorded upstream body = %q, want the line the application read", sent.String())
		}
	})
}

func TestEgressRule_HandleStreamsResponse(t *testing.T) {
	release := make(chan struct{})
	env := newRelayEnv(t)
	env.Run(t, func(s *httpenv.Session) {
		s.Egress().On("GET /feed").Handle(feedStub([]string{"x", "y"}, release))
		stream := s.App.GET("/relay").Stream().Status(http.StatusOK)
		var got []string
		for line := range stream.Lines() {
			got = append(got, line)
			release <- struct{}{}
		}
		if want := []string{"relayed x", "relayed y"}; !slices.Equal(got, want) {
			t.Errorf("lines = %q, want %q", got, want)
		}
	})
}

func TestHTTPCallSet_FailureDoesNotWaitForOpenStream(t *testing.T) {
	// The upstream body does not end while the application reads it. A failed
	// assertion on the call set must not block on that body.
	release := make(chan struct{})
	env := newRelayEnv(t, httpenv.WithUpstream(callerTargetHost, feedStub([]string{"a", "b"}, release)))
	done := make(chan string, 1)
	go func() {
		_, out := dokimetest.FailedOutput(func(t *testing.T) {
			env.Run(t, func(s *httpenv.Session) {
				stream := s.App.GET("/relay").Stream().Status(http.StatusOK)
				for line := range stream.Lines() {
					if line == "relayed a" {
						break
					}
				}
				s.HTTPUpstream(callerTargetHost).Calls("GET /feed").Count(2)
			})
		})
		done <- out
	}()
	select {
	case out := <-done:
		if !strings.Contains(out, "expected 2") || !strings.Contains(out, "(streaming, 2 bytes received so far)") {
			t.Errorf("unexpected failure output:\n%s", out)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the call set assertion blocked on a body the application is still reading")
	}
}

func TestEgress_StreamAdvancesFakeClockInBubble(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /feed", func(w http.ResponseWriter, _ *http.Request) {
		rc := http.NewResponseController(w)
		for i := range 2 {
			time.Sleep(time.Second)
			fmt.Fprintf(w, "tick %d\n", i)
			_ = rc.Flush()
		}
	})
	env := newRelayEnv(t, httpenv.WithUpstream(callerTargetHost, mux))
	env.RunInBubble(t, func(s *httpenv.Session) {
		start := time.Now()
		var got []string
		for line := range s.App.GET("/relay").Stream().Status(http.StatusOK).Lines() {
			got = append(got, line)
		}
		if want := []string{"relayed tick 0", "relayed tick 1"}; !slices.Equal(got, want) {
			t.Errorf("lines = %q, want %q", got, want)
		}
		if elapsed := time.Since(start); elapsed != 2*time.Second {
			t.Errorf("fake clock advanced %s, want 2s", elapsed)
		}
	})
}

func TestEgress_ApplicationCancelReachesUpstream(t *testing.T) {
	checkApplicationCancel(t, context.Canceled)
}

func TestEgress_HTTP1ApplicationCancelCauseReachesTransport(t *testing.T) {
	checkApplicationCancel(t, errors.New("application stopped the request"), httpenv.WithoutUpstreamHTTP2())
}

func checkApplicationCancel(t *testing.T, cause error, opts ...dokime.EnvironmentOption) {
	t.Helper()
	started := make(chan struct{})
	handlerCanceled := make(chan struct{})
	upstream := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
		close(handlerCanceled)
	})
	var appErr error
	env, err := httpenv.New(func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
		client := httpenv.EgressClientFor(s)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx, cancel := context.WithCancelCause(r.Context())
			defer cancel(nil)
			// The application cancels while the handler of the upstream runs.
			go func() {
				select {
				case <-started:
				case <-time.After(5 * time.Second):
				}
				cancel(cause)
			}()
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.example/slow", nil)
			resp, err := client.Do(req)
			if err == nil {
				resp.Body.Close()
			}
			appErr = err
			w.WriteHeader(http.StatusOK)
		})
	}, append(opts, httpenv.WithUpstream("api.example", upstream))...)
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *httpenv.Session) {
		s.App.GET("/").Expect().Status(http.StatusOK)
		if !errors.Is(appErr, cause) {
			t.Errorf("the application got %v, want %v", appErr, cause)
		}
		if got := s.Egress().Calls("GET /slow").Err(0); !errors.Is(got, cause) {
			t.Errorf("recorded error = %v, want %v", got, cause)
		}
		select {
		case <-handlerCanceled:
		case <-time.After(5 * time.Second):
			t.Error("the handler of the fake upstream did not see the end of the context")
		}
	})
}

func TestEgress_ApplicationDeadlineIsTheErrorOfTheCall(t *testing.T) {
	upstream := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	})
	var appErr error
	env, err := httpenv.New(func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
		client := httpenv.EgressClientFor(s)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx, cancel := context.WithTimeout(r.Context(), 50*time.Millisecond)
			defer cancel()
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.example/slow", nil)
			resp, err := client.Do(req)
			if err == nil {
				resp.Body.Close()
			}
			appErr = err
			w.WriteHeader(http.StatusOK)
		})
	}, httpenv.WithUpstream("api.example", upstream))
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *httpenv.Session) {
		s.App.GET("/").Expect().Status(http.StatusOK)
		if !errors.Is(appErr, context.DeadlineExceeded) {
			t.Errorf("the application got %v, want its deadline", appErr)
		}
	})
}

func TestEgress_DuplexUploadReachesEveryLayer(t *testing.T) {
	// The upstream sends the response head before it reads the request body.
	// Every layer that forwards the request must keep the upload open until
	// the upstream read it, also after the head arrived.
	const size = 1 << 20
	countBody := func(w http.ResponseWriter, r *http.Request) {
		// HTTP/1 needs full duplex for a read of the body after the head.
		_ = http.NewResponseController(w).EnableFullDuplex()
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		n, _ := io.Copy(io.Discard, r.Body)
		_, _ = io.WriteString(w, strconv.FormatInt(n, 10))
	}
	forward := func(r *http.Request, next httpenv.RoundTripFunc) (*http.Response, error) {
		return next(r.WithContext(context.WithoutCancel(r.Context())))
	}
	decorate := func(r *http.Request, next httpenv.RoundTripFunc) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.Body = struct{ io.ReadCloser }{r.Body}
		return next(r)
	}
	fallback := httpenv.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		pr, pw := io.Pipe()
		go func() {
			n, err := io.Copy(io.Discard, r.Body)
			_ = r.Body.Close()
			_, _ = io.WriteString(pw, strconv.FormatInt(n, 10))
			_ = pw.CloseWithError(err)
		}()
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: pr, Request: r}, nil
	})

	for _, tc := range []struct {
		name     string
		upstream http.Handler
		opts     []dokime.EnvironmentOption
		rule     func(*httpenv.EgressRule)
		// recorded is false for the fallback, which has no upstream that
		// records the call.
		recorded bool
	}{
		{name: "upstream", upstream: http.HandlerFunc(countBody), recorded: true},
		{
			name: "upstream http1", upstream: http.HandlerFunc(countBody), recorded: true,
			opts: []dokime.EnvironmentOption{httpenv.WithoutUpstreamHTTP2()},
		},
		{
			name: "Handle rule", upstream: http.NotFoundHandler(), recorded: true,
			rule: func(r *httpenv.EgressRule) { r.Handle(http.HandlerFunc(countBody)) },
		},
		{
			name: "Wrap rule with a copy of the request", upstream: http.HandlerFunc(countBody), recorded: true,
			rule: func(r *httpenv.EgressRule) { r.Wrap(forward) },
		},
		{
			name: "Wrap rule with a decorated body", upstream: http.HandlerFunc(countBody), recorded: true,
			rule: func(r *httpenv.EgressRule) { r.Wrap(decorate) },
		},
		{name: "fallback", opts: []dokime.EnvironmentOption{httpenv.WithEgressFallback(fallback)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := tc.opts
			if tc.upstream != nil {
				opts = append(opts, httpenv.WithUpstream(callerTargetHost, tc.upstream))
			}
			env := newCallerEnv(t, opts...)
			env.Run(t, func(s *httpenv.Session) {
				if tc.rule != nil {
					tc.rule(s.Egress().On("POST /upload"))
				}
				uploadAndCount(t, s, size, tc.recorded)
			})
		})
	}
}

func TestEgressRule_WrapRetryWithGetBodyRecordsBody(t *testing.T) {
	// With Expect: 100-continue, the first attempt gets its answer before the
	// transport sent any of the body. The retry sends the body of GetBody, so
	// the record holds that body.
	var attempts atomic.Int32
	var got atomic.Value
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		b, _ := io.ReadAll(r.Body)
		got.Store(string(b))
	})
	retry := func(r *http.Request, next httpenv.RoundTripFunc) (*http.Response, error) {
		resp, err := next(r)
		if err != nil || resp.StatusCode != http.StatusServiceUnavailable {
			return resp, err
		}
		_ = resp.Body.Close()
		body, err := r.GetBody()
		if err != nil {
			return nil, err
		}
		r = r.Clone(r.Context())
		r.Body = body
		return next(r)
	}
	env := newCallerEnv(t, httpenv.WithUpstream(callerTargetHost, upstream))
	env.Run(t, func(s *httpenv.Session) {
		s.Egress().On("POST /upload").Wrap(retry)
		req, _ := http.NewRequestWithContext(s.Context(), http.MethodPost,
			"https://"+callerTargetHost+"/upload", strings.NewReader("payload"))
		req.Header.Set("Expect", "100-continue")
		resp, err := httpenv.EgressClientFor(s).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusOK)
		}
		if got.Load() != "payload" {
			t.Errorf("the upstream read %q, want %q", got.Load(), "payload")
		}
		calls := s.HTTPUpstream(callerTargetHost).Calls("POST /upload").Calls()
		call := dokime.MustExchangeOf[*httpenv.HTTPCall](calls.Last())
		if body := string(call.Request.BodyBytes()); body != "payload" {
			t.Errorf("recorded request body %q, want %q", body, "payload")
		}
	})
}

// uploadAndCount streams size bytes to the upstream, which answers with the
// number of bytes that it read. If recorded is true, the upstream also
// recorded the call.
func uploadAndCount(t *testing.T, s *httpenv.Session, size int, recorded bool) {
	t.Helper()
	pr, pw := io.Pipe()
	go func() {
		_, err := io.Copy(pw, strings.NewReader(strings.Repeat("x", size)))
		_ = pw.CloseWithError(err)
	}()
	req, _ := http.NewRequestWithContext(s.Context(), http.MethodPost,
		"https://"+callerTargetHost+"/upload", pr)
	resp, err := httpenv.EgressClientFor(s).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(got) != strconv.Itoa(size) {
		t.Errorf("the upstream read %s bytes, want %d", got, size)
	}
	if !recorded {
		return
	}
	calls := s.HTTPUpstream(callerTargetHost).Calls("POST /upload").Calls()
	call := dokime.MustExchangeOf[*httpenv.HTTPCall](calls.Last())
	if n := len(call.Request.BodyBytes()); n != size {
		t.Errorf("recorded %d bytes of the request body, want %d", n, size)
	}
}

func TestHTTPCall_RequestBodyBytesDoesNotWaitForResponse(t *testing.T) {
	// The upstream reads the whole request body after the response head and
	// keeps the response open. The recorded request body is complete at the
	// end of the request body.
	release := make(chan struct{})
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		_, _ = io.Copy(io.Discard, r.Body)
		<-release
	})
	env := newCallerEnv(t, httpenv.WithUpstream(callerTargetHost, upstream))
	env.Run(t, func(s *httpenv.Session) {
		defer close(release)
		pr, pw := io.Pipe()
		req, _ := http.NewRequestWithContext(s.Context(), http.MethodPost,
			"https://"+callerTargetHost+"/upload", pr)
		go func() {
			time.Sleep(20 * time.Millisecond)
			_, _ = io.WriteString(pw, "payload")
			_ = pw.Close()
		}()
		resp, err := httpenv.EgressClientFor(s).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		calls := s.HTTPUpstream(callerTargetHost).Calls("POST /upload").Calls()
		call := dokime.MustExchangeOf[*httpenv.HTTPCall](calls.Last())
		got := make(chan string, 1)
		go func() { got <- string(call.Request.BodyBytes()) }()
		select {
		case body := <-got:
			if body != "payload" {
				t.Errorf("recorded request body = %q, want %q", body, "payload")
			}
		case <-time.After(2 * time.Second):
			t.Error("BodyBytes waited for the end of the response, " +
				"want a return at the end of the request body")
		}
	})
}

func TestEgress_TransportRetryWithGetBodySendsWholeBody(t *testing.T) {
	// The fallback reads a part of the body, then sends the request again
	// with a body of GetBody. It reads that body after the response head, as
	// a transport that retries does.
	start := make(chan struct{})
	got := make(chan string, 1)
	fallback := httpenv.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		_, _ = io.ReadFull(r.Body, make([]byte, 3))
		_ = r.Body.Close()
		body, err := r.GetBody()
		if err != nil {
			return nil, err
		}
		pr, pw := io.Pipe()
		go func() {
			<-start
			b, readErr := io.ReadAll(body)
			_ = body.Close()
			got <- string(b)
			_ = pw.CloseWithError(readErr)
		}()
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: pr, Request: r}, nil
	})
	env := newCallerEnv(t, httpenv.WithEgressFallback(fallback))
	env.Run(t, func(s *httpenv.Session) {
		req, _ := http.NewRequestWithContext(s.Context(), http.MethodPost,
			"https://"+callerTargetHost+"/upload", strings.NewReader("payload"))
		getBody := req.GetBody
		var calls atomic.Int32
		req.GetBody = func() (io.ReadCloser, error) {
			calls.Add(1)
			return getBody()
		}
		resp, err := httpenv.EgressClientFor(s).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		close(start)
		if _, readErr := io.ReadAll(resp.Body); readErr != nil {
			t.Errorf("response body: %v", readErr)
		}
		_ = resp.Body.Close()
		if retried := <-got; retried != "payload" {
			t.Errorf("the retry sent %q, want %q", retried, "payload")
		}
		if n := calls.Load(); n != 1 {
			t.Errorf("GetBody of the application ran %d times, want 1", n)
		}
		call := dokime.MustExchangeOf[*httpenv.HTTPCall](s.Egress().Calls("POST /upload").Calls().Last())
		if body := string(call.Request.BodyBytes()); body != "payload" {
			t.Errorf("recorded request body %q, want %q", body, "payload")
		}
	})
}

func TestHTTPCall_RequestBodyIsApplicationBodyAsRead(t *testing.T) {
	// A Wrap function changes the body that the upstream gets. The record
	// stays the body of the application as the layers read it.
	limit := func(r *http.Request, next httpenv.RoundTripFunc) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.Body = struct {
			io.Reader
			io.Closer
		}{io.LimitReader(r.Body, 3), r.Body}
		return next(r)
	}
	replace := func(r *http.Request, next httpenv.RoundTripFunc) (*http.Response, error) {
		_ = r.Body.Close()
		r = r.Clone(r.Context())
		r.Body = io.NopCloser(strings.NewReader("payload"))
		return next(r)
	}
	replaceInPlace := func(r *http.Request, next httpenv.RoundTripFunc) (*http.Response, error) {
		_ = r.Body.Close()
		r.Body = io.NopCloser(strings.NewReader("payload"))
		return next(r)
	}
	dropBody := func(r *http.Request, next httpenv.RoundTripFunc) (*http.Response, error) {
		_ = r.Body.Close()
		r = r.Clone(r.Context())
		r.Body, r.ContentLength = http.NoBody, 0
		return next(r)
	}
	for _, tc := range []struct {
		name     string
		wrap     func(*http.Request, httpenv.RoundTripFunc) (*http.Response, error)
		received string
		recorded string
	}{
		{name: "decorated body", wrap: limit, received: "ori", recorded: "ori"},
		{name: "replaced body", wrap: replace, received: "payload", recorded: ""},
		{name: "body replaced in place", wrap: replaceInPlace, received: "payload", recorded: ""},
		{name: "body dropped", wrap: dropBody, received: "", recorded: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			received := make(chan string, 1)
			upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				received <- string(b)
				w.WriteHeader(http.StatusOK)
			})
			env := newCallerEnv(t, httpenv.WithUpstream(callerTargetHost, upstream))
			env.Run(t, func(s *httpenv.Session) {
				s.Egress().On("POST /upload").Wrap(tc.wrap)
				// The application streams a body of unknown length, which it
				// does not end.
				pr, pw := io.Pipe()
				written := make(chan error, 1)
				go func() {
					_, err := io.WriteString(pw, "original")
					if err == nil {
						_, err = io.WriteString(pw, "more")
					}
					written <- err
				}()
				req, _ := http.NewRequestWithContext(s.Context(), http.MethodPost,
					"https://"+callerTargetHost+"/upload", pr)
				resp, err := httpenv.EgressClientFor(s).Do(req)
				if err != nil {
					t.Fatal(err)
				}
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
				if got := <-received; got != tc.received {
					t.Errorf("the upstream received %q, want %q", got, tc.received)
				}
				call := dokime.MustExchangeOf[*httpenv.HTTPCall](
					s.HTTPUpstream(callerTargetHost).Calls("POST /upload").Calls().Last())
				checkRecordedBodyWithin(t, call, tc.recorded)
				// Either the rule closed the original body or it forwarded the
				// closer to the transport.
				if werr := <-written; !errors.Is(werr, io.ErrClosedPipe) {
					t.Errorf("write error = %v, want %v", werr, io.ErrClosedPipe)
				}
			})
		})
	}
}

func TestEgress_FallbackCopyForLoggingIsNotTheRecord(t *testing.T) {
	// The fallback logs the start of a copy from GetBody and then sends the
	// body of the request.
	got := make(chan string, 1)
	fallback := httpenv.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		copied, err := r.GetBody()
		if err != nil {
			return nil, err
		}
		_, _ = io.ReadFull(copied, make([]byte, 3))
		_ = copied.Close()
		b, err := io.ReadAll(r.Body)
		_ = r.Body.Close()
		got <- string(b)
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: http.NoBody, Request: r}, err
	})
	env := newCallerEnv(t, httpenv.WithEgressFallback(fallback))
	env.Run(t, func(s *httpenv.Session) {
		req, _ := http.NewRequestWithContext(s.Context(), http.MethodPost,
			"https://"+callerTargetHost+"/upload", strings.NewReader("payload"))
		resp, err := httpenv.EgressClientFor(s).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if sent := <-got; sent != "payload" {
			t.Fatalf("the fallback read %q, want %q", sent, "payload")
		}
		call := dokime.MustExchangeOf[*httpenv.HTTPCall](s.Egress().Calls("POST /upload").Calls().Last())
		checkRecordedBodyWithin(t, call, "payload")
	})
}

// checkRecordedBodyWithin checks the recorded request body of call. It fails
// the test if the record is not complete within 2s.
func checkRecordedBodyWithin(t *testing.T, call *httpenv.HTTPCall, want string) {
	t.Helper()
	recorded := make(chan string, 1)
	go func() { recorded <- string(call.Request.BodyBytes()) }()
	select {
	case body := <-recorded:
		if body != want {
			t.Errorf("recorded request body %q, want %q", body, want)
		}
	case <-time.After(2 * time.Second):
		t.Error("the record of the request body waits for the response")
	}
}

func TestHTTPCall_BodiesAreCopiesThatTheCallerOwns(t *testing.T) {
	echo := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(w, r.Body)
	})
	env := newCallerEnv(t, httpenv.WithUpstream(callerTargetHost, echo))
	env.Run(t, func(s *httpenv.Session) {
		req, _ := http.NewRequestWithContext(s.Context(), http.MethodPost,
			"https://"+callerTargetHost+"/echo", strings.NewReader("ping"))
		resp, err := httpenv.EgressClientFor(s).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		call := dokime.MustExchangeOf[*httpenv.HTTPCall](
			s.HTTPUpstream(callerTargetHost).Calls("POST /echo").Calls().Last())
		copy(call.Body(), "XX")
		copy(call.Request.BodyBytes(), "XX")
		if got := string(call.Body()); got != "ping" {
			t.Errorf("response body = %q after a change of a returned slice, want %q", got, "ping")
		}
		if got := string(call.Request.BodyBytes()); got != "ping" {
			t.Errorf("request body = %q after a change of a returned slice, want %q", got, "ping")
		}
	})
}

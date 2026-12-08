package httpenv_test

import (
	"bufio"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
)

// echoUpgrade returns a handler that switches protocols on GET /echo and writes
// each line back with a prefix, after the delay. Without the Upgrade header,
// the handler answers 426 Upgrade Required with a JSON body.
func echoUpgrade(delay time.Duration) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /echo", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") != "echo" {
			http.Error(w, `{"error":"upgrade required"}`, http.StatusUpgradeRequired)
			return
		}
		w.Header().Set("Upgrade", "echo")
		w.Header().Set("Connection", "Upgrade")
		w.WriteHeader(http.StatusSwitchingProtocols)
		conn, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		for {
			line, readErr := rw.ReadString('\n')
			if readErr != nil {
				return
			}
			time.Sleep(delay)
			_, _ = rw.WriteString("echo:" + line)
			if flushErr := rw.Flush(); flushErr != nil {
				return
			}
		}
	})
	return mux
}

func readLine(t *testing.T, r *bufio.Reader) string {
	t.Helper()
	line, err := r.ReadString('\n')
	if err != nil {
		t.Fatalf("read line: %v", err)
	}
	return line
}

func TestUpgrade_ConnCarriesBytesAndRecordsTranscript(t *testing.T) {
	httpenv.Run(t, echoUpgrade(0), func(s *httpenv.Session) {
		up := s.App.GET("/echo").
			Header("Connection", "Upgrade").
			Header("Upgrade", "echo").
			Upgrade().
			Status(http.StatusSwitchingProtocols).
			Header("Upgrade", "echo")
		conn := up.Conn()
		r := bufio.NewReader(conn)
		for i := range 3 {
			fmt.Fprintf(conn, "msg %d\n", i)
			if got, want := readLine(t, r), fmt.Sprintf("echo:msg %d\n", i); got != want {
				t.Errorf("line %d = %q, want %q", i, got, want)
			}
		}
		up.Close()

		want := ">> msg 0\n<< echo:msg 0\n>> msg 1\n<< echo:msg 1\n>> msg 2\n<< echo:msg 2\n"
		if got := string(up.Transcript()); got != want {
			t.Errorf("Transcript() = %q, want %q", got, want)
		}
	})
}

func TestUpgrade_FakeClockAdvancesInBubble(t *testing.T) {
	// Inside a bubble, the connection is in memory, so the bubble counts the
	// read of the test as durably blocked. The fake clock then moves to the
	// end of the sleep of 1 hour without a call to Advance.
	httpenv.RunInBubble(t, echoUpgrade(time.Hour), func(s *httpenv.Session) {
		conn := s.App.GET("/echo").
			Header("Connection", "Upgrade").
			Header("Upgrade", "echo").
			Upgrade().Status(http.StatusSwitchingProtocols).Conn()
		start := time.Now()
		_, _ = io.WriteString(conn, "ping\n")
		if got := readLine(t, bufio.NewReader(conn)); got != "echo:ping\n" {
			t.Errorf("line = %q, want %q", got, "echo:ping\n")
		}
		if elapsed := time.Since(start); elapsed != time.Hour {
			t.Errorf("fake clock moved by %s, want %s", elapsed, time.Hour)
		}
		// dokime closes the connection at the end of the test.
	})
}

func TestUpgrade_StatusFailureShowsBody(t *testing.T) {
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		httpenv.Run(t, echoUpgrade(0), func(s *httpenv.Session) {
			s.App.GET("/echo").Upgrade().Status(http.StatusSwitchingProtocols)
		})
	})
	if !failed {
		t.Fatal("expected the test to fail")
	}
	for _, want := range []string{"426 Upgrade Required", `"upgrade required"`} {
		if !strings.Contains(out, want) {
			t.Errorf("output does not contain %q:\n%s", want, out)
		}
	}
}

func TestUpgrade_ConnWithoutSwitchStopsTest(t *testing.T) {
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		httpenv.Run(t, echoUpgrade(0), func(s *httpenv.Session) {
			s.App.GET("/echo").Upgrade().Conn()
			t.Error("Conn returned although the server did not switch protocols")
		})
	})
	if !failed {
		t.Fatal("expected the test to fail")
	}
	if !strings.Contains(out, "did not switch protocols") {
		t.Errorf("output does not name the cause:\n%s", out)
	}
	if strings.Contains(out, "Conn returned") {
		t.Errorf("Conn did not stop the test:\n%s", out)
	}
}

func TestUpgrade_HooksSeeHandshakeAndTranscript(t *testing.T) {
	var (
		hookStatus int
		hookBody   string
	)
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return echoUpgrade(0) },
		httpenv.WithBeforeRequest(func(_ *httpenv.Session, r *http.Request) {
			r.Header.Set("Connection", "Upgrade")
			r.Header.Set("Upgrade", "echo")
		}),
		httpenv.WithAfterRequest(func(_ *httpenv.Session, _ *http.Request, resp *httpenv.Response) {
			hookStatus = resp.Raw.StatusCode
			hookBody = resp.String()
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *httpenv.Session) {
		up := s.App.GET("/echo").Upgrade().Status(http.StatusSwitchingProtocols)
		conn := up.Conn()
		_, _ = io.WriteString(conn, "hi\n")
		if got := readLine(t, bufio.NewReader(conn)); got != "echo:hi\n" {
			t.Errorf("line = %q, want %q", got, "echo:hi\n")
		}
		if hookStatus != 0 {
			t.Error("the WithAfterRequest hook ran before Close")
		}
		up.Close()
		if hookStatus != http.StatusSwitchingProtocols {
			t.Errorf("the WithAfterRequest hook saw status %d, want 101", hookStatus)
		}
		if want := ">> hi\n<< echo:hi\n"; hookBody != want {
			t.Errorf("the WithAfterRequest hook saw body %q, want the transcript %q", hookBody, want)
		}
	})
}

func TestUpgrade_FailureOutputShowsTranscript(t *testing.T) {
	_, out := dokimetest.FailedOutput(func(t *testing.T) {
		httpenv.Run(t, echoUpgrade(0), func(s *httpenv.Session) {
			up := s.App.GET("/echo").
				Header("Connection", "Upgrade").
				Header("Upgrade", "echo").
				Upgrade()
			conn := up.Conn()
			_, _ = io.WriteString(conn, "hi\n")
			readLine(t, bufio.NewReader(conn))
			up.Header("X-Missing", "1")
		})
	})
	for _, want := range []string{">> hi\n", "<< echo:hi\n", "(upgraded connection"} {
		if !strings.Contains(out, want) {
			t.Errorf("output does not contain %q:\n%s", want, out)
		}
	}
}

func TestHooks_RawClientUpgradeIsNotBuffered(t *testing.T) {
	// With a WithAfterRequest hook, the transport of the client buffers the body
	// of a request from an external library. After a 101 response, the body
	// is the connection, so the transport must not read it to its end.
	var hookStatus int
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return echoUpgrade(0) },
		httpenv.WithAfterRequest(func(_ *httpenv.Session, _ *http.Request, resp *httpenv.Response) {
			hookStatus = resp.Raw.StatusCode
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *httpenv.Session) {
		req, reqErr := http.NewRequestWithContext(s.Context(), http.MethodGet, s.App.BaseURL()+"/echo", nil)
		if reqErr != nil {
			t.Fatal(reqErr)
		}
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Upgrade", "echo")
		res, doErr := s.App.Client().Do(req)
		if doErr != nil {
			t.Fatal(doErr)
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusSwitchingProtocols {
			t.Fatalf("status = %d, want 101", res.StatusCode)
		}
		rw, ok := res.Body.(io.ReadWriteCloser)
		if !ok {
			t.Fatalf("body is a %T, not the connection", res.Body)
		}
		_, _ = io.WriteString(rw, "hi\n")
		if got := readLine(t, bufio.NewReader(rw)); got != "echo:hi\n" {
			t.Errorf("line = %q, want %q", got, "echo:hi\n")
		}
	})
	if hookStatus != http.StatusSwitchingProtocols {
		t.Errorf("the WithAfterRequest hook saw status %d, want 101", hookStatus)
	}
}

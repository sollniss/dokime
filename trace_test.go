package dokime_test

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"runtime/trace"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
)

func TestTrace_HasTheTasksAndRegionsOfDokime(t *testing.T) {
	if trace.IsEnabled() {
		t.Skip("a trace runs, so the test cannot read its own trace")
	}
	var buf bytes.Buffer
	if err := trace.Start(&buf); err != nil {
		t.Fatal(err)
	}
	stopped := false
	stop := func() {
		if !stopped {
			stopped = true
			trace.Stop()
		}
	}
	t.Cleanup(stop)

	upstream := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	})
	env, err := httpenv.New(func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
		client := httpenv.EgressClientFor(s)
		logger := slog.New(dokime.NewSlogHandler(s)).With("svc", "api")
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// A region of the application nests under the task of the request.
			defer trace.StartRegion(r.Context(), "app.handle").End()
			// A record with the context goes into the task of the request. A
			// record without a context gets a log without a task.
			logger.WarnContext(r.Context(), "retry charge", "status", 503)
			logger.WithGroup("charge").InfoContext(r.Context(), "charged", "amount", 3600)
			logger.Info("cache warm") //nolint:sloglint // The test needs a record without a context.
			// The call to the upstream gets a task below the task of the
			// request.
			req, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, "https://audit.example/log", nil)
			if resp, callErr := client.Do(req); callErr == nil {
				_ = resp.Body.Close()
			}
			w.WriteHeader(http.StatusNoContent)
		})
	}, httpenv.WithUpstream("audit.example", upstream, dokime.WithName("audit")))
	if err != nil {
		t.Fatal(err)
	}
	t.Run("traced", func(t *testing.T) {
		env.Run(t, func(s *httpenv.Session) {
			s.App.GET("/").Expect().Status(http.StatusNoContent)
			s.Invoke("job", func(context.Context) error { return nil }).OK()
			s.Eventually(func() bool { return true })
			s.Concurrent(2, func(_ dokime.TestingT, s *httpenv.Session, _ int) int {
				s.App.GET("/").Expect().Status(http.StatusNoContent)
				return 0
			})
		})
	})
	stop()

	for _, want := range []string{
		"dokime.Session", "TestTrace_HasTheTasksAndRegionsOfDokime/traced",
		"dokime.test", "dokime.span",
		"dokime.Request", "Request(GET /)", "app.handle", "dokime.Handler",
		"dokime.exchange", "request:  GET /",
		"dokime.status", "204 No Content",
		"dokime.Call audit", "dokime.op", "POST", "dokime.target", "audit.example/log",
		"dokime.protocol", "http", "202 Accepted",
		"dokime.Invoke", "Invoke(job)",
		"dokime.Eventually",
		"dokime.Concurrent", "Concurrent(2)", "dokime.Worker", "Worker 0", "Worker 1",
		"slog.WARN", `{"msg":"retry charge","svc":"api","status":503}`, "slog.INFO", `{"msg":"cache warm","svc":"api"}`,
		`{"msg":"charged","svc":"api","charge":{"amount":3600}}`,
	} {
		if !bytes.Contains(buf.Bytes(), []byte(want)) {
			t.Errorf("the trace has no %q", want)
		}
	}
}

// TestTrace_ExchangeOfBinaryBodyCompletes checks that, during an execution
// trace, a request with a response body that is not UTF-8 text completes. An
// example is 8-bit audio of silence, which has only bytes 0x80. The trace log
// of the exchange splits such a body into parts.
func TestTrace_ExchangeOfBinaryBodyCompletes(t *testing.T) {
	if trace.IsEnabled() {
		t.Skip("a trace runs, so the test cannot start its own trace")
	}
	if err := trace.Start(io.Discard); err != nil {
		t.Fatal(err)
	}
	defer trace.Stop()
	silence := bytes.Repeat([]byte{0x80}, 2048)
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "audio/wav")
		_, _ = w.Write(silence)
	})
	httpenv.Run(t, handler, func(s *httpenv.Session) {
		s.App.GET("/silence.wav").Expect().Status(http.StatusOK)
	})
}

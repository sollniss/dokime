package dokime_test

import (
	"context"
	"io"
	"log" //nolint:depguard // A test of the restore of the log package.
	"log/slog"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
)

func TestOutput_WritesToTestOutput(t *testing.T) {
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		httpenv.Run(t, nil, func(s *httpenv.Session) {
			_, _ = io.WriteString(s.Output(), "output-line\n")
			t.Error("boom")
		})
	})
	if !failed {
		t.Fatal("expected the probe to fail")
	}
	if !strings.Contains(out, "output-line") {
		t.Errorf("expected Output write in test output, got:\n%s", out)
	}
}

func TestOutput_WriteAfterTestEndsGoesToStderr(t *testing.T) {
	t.Run("Output", func(t *testing.T) {
		var w io.Writer
		_ = dokimetest.Failed(func(t *testing.T) {
			httpenv.Run(t, nil, func(s *httpenv.Session) {
				w = s.Output()
			})
		})

		// The separate test is complete. The call to Write must not cause a
		// panic in the test binary.
		stderr := captureStderr(t, func() {
			n, err := w.Write([]byte("late-output-line\n"))
			if err != nil || n == 0 {
				t.Errorf("late write: n=%d err=%v", n, err)
			}
		})
		if !strings.Contains(stderr, "late-output-line") {
			t.Errorf("late write should fall back to stderr, got:\n%s", stderr)
		}
	})
	t.Run("slog handler", func(t *testing.T) {
		// t.Output is valid until the test and all its parent tests return.
		var logger *slog.Logger
		var childCtx context.Context
		_ = dokimetest.Failed(func(t *testing.T) {
			httpenv.Run(t, nil, func(s *httpenv.Session) {
				logger = slog.New(dokime.NewSlogHandler(s))
				s.Run("child", func(_ *testing.T, child *httpenv.Session) {
					childCtx = child.Context() //nolint:fatcontext // Keeps the context of the sub-test on purpose.
				})
			})
		})

		// The slog handler still finds the child session in the context, but
		// that session is complete.
		stderr := captureStderr(t, func() { logger.InfoContext(childCtx, "late-child-msg") })
		if !strings.Contains(stderr, "msg=late-child-msg") {
			t.Errorf("record for a completed session should fall back to stderr, got:\n%s", stderr)
		}
	})
}

// captureStderr returns what fn wrote to the stderr of the process.
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	orig := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w //nolint:reassign // The test reads what goes to stderr.
	// If fn stops the goroutine, the stderr is still correct after the test.
	defer func() { os.Stderr = orig }() //nolint:reassign // Restores the old stderr.
	var buf strings.Builder
	done := make(chan struct{})
	go func() { defer close(done); _, _ = io.Copy(&buf, r) }()
	fn()
	os.Stderr = orig //nolint:reassign // Restores the old stderr.
	_ = w.Close()
	<-done
	_ = r.Close()
	return buf.String()
}

// attribution returns the test that the line with the given string belongs to
// in the output of a separate test run:
//   - With -v, the "=== RUN" and "=== NAME" lines change the test.
//   - Without -v, a "--- FAIL" line starts the block of a test.
func attribution(out, needle string) string {
	current := ""
	for line := range strings.Lines(out) {
		trimmed := strings.TrimLeft(line, " ")
		switch {
		case strings.HasPrefix(trimmed, "=== RUN"),
			strings.HasPrefix(trimmed, "=== NAME"),
			strings.HasPrefix(trimmed, "--- FAIL:"):
			current = strings.Fields(trimmed)[2]
		case strings.Contains(line, needle):
			return current
		}
	}
	return ""
}

func TestNewSlogHandler_KeepsAttrsAndGroups(t *testing.T) {
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		httpenv.Run(t, nil, func(s *httpenv.Session) {
			logger := slog.New(dokime.NewSlogHandler(s)).
				With("app", "demo").
				WithGroup("req")
			logger.Info("grouped", "id", 7)
			t.Error("boom")
		})
	})
	if !failed {
		t.Fatal("expected the probe to fail")
	}
	if !strings.Contains(out, "app=demo") || !strings.Contains(out, "req.id=7") {
		t.Errorf("expected attrs and group in output, got:\n%s", out)
	}
}

func TestWithSlogHandler_ReplacesRecordHandler(t *testing.T) {
	jsonWarn := dokime.WithSlogHandler(func(w io.Writer) slog.Handler {
		return slog.NewJSONHandler(w, &slog.HandlerOptions{Level: slog.LevelWarn})
	})
	for _, tc := range []struct {
		name string
		run  func(t *testing.T, log func(logger *slog.Logger))
	}{
		{"NewSlogHandler", func(t *testing.T, log func(*slog.Logger)) {
			httpenv.Run(t, nil, func(s *httpenv.Session) {
				log(slog.New(dokime.NewSlogHandler(s, jsonWarn)))
			})
		}},
		{"WithSlogDefault", func(t *testing.T, log func(*slog.Logger)) {
			httpenv.Run(t, nil, func(*httpenv.Session) {
				log(slog.Default())
			}, dokime.WithSlogDefault(jsonWarn))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failed, out := dokimetest.FailedOutput(func(t *testing.T) {
				tc.run(t, func(logger *slog.Logger) {
					logger.Info("suppressed-info")
					logger.Warn("json-warning")
					t.Error("boom")
				})
			})
			if !failed {
				t.Fatal("expected the probe to fail")
			}
			if !strings.Contains(out, `"msg":"json-warning"`) {
				t.Errorf("expected JSON-formatted warning in output, got:\n%s", out)
			}
			if strings.Contains(out, "suppressed-info") {
				t.Errorf("Info record should be filtered by the custom handler's level:\n%s", out)
			}
		})
	}
}

func TestWithSlogDefault_RoutesDefaultLoggerToTestOutput(t *testing.T) {
	prev := slog.Default()

	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		env, err := httpenv.New(func(*testing.T, *dokime.FactoryContext) http.Handler {
			mux := http.NewServeMux()
			mux.HandleFunc("GET /work", func(w http.ResponseWriter, r *http.Request) {
				slog.InfoContext(r.Context(), "default-logger-msg") //nolint:sloglint // A test of WithSlogDefault.
				w.WriteHeader(http.StatusOK)
			})
			return mux
		}, dokime.WithSlogDefault())
		if err != nil {
			t.Fatal(err)
		}
		env.Run(t, func(s *httpenv.Session) {
			s.App.GET("/work").Expect().Status(http.StatusOK)
			t.Error("boom")
		})
	})

	if !failed {
		t.Fatal("expected the probe to fail")
	}
	if !strings.Contains(out, "msg=default-logger-msg") {
		t.Errorf("expected default-logger record in test output, got:\n%s", out)
	}
	if slog.Default() != prev {
		t.Error("the previous default logger was not restored after the test")
	}
}

func TestWithSlogDefault_RestoresLogPackage(t *testing.T) {
	// slog.SetDefault also sends the output of the log package to the new
	// handler. The restore of the default slog logger does not undo that.
	var buf strings.Builder
	prevWriter, prevFlags := log.Writer(), log.Flags()
	t.Cleanup(func() {
		log.SetOutput(prevWriter)
		log.SetFlags(prevFlags)
	})
	log.SetOutput(&buf)
	log.SetFlags(log.Lshortfile)

	t.Run("probe", func(t *testing.T) {
		httpenv.Run(t, nil, func(*httpenv.Session) {}, dokime.WithSlogDefault())
	})

	if log.Writer() != &buf {
		t.Errorf("log.Writer() = %T after the test, want the writer from before the test", log.Writer())
	}
	if log.Flags() != log.Lshortfile {
		t.Errorf("log.Flags() = %d after the test, want %d", log.Flags(), log.Lshortfile)
	}
	log.Print("after-the-test")
	if !strings.Contains(buf.String(), "after-the-test") {
		t.Errorf("a log line after the test did not reach the writer, got %q", buf.String())
	}
}

func TestWithSlogDefault_RejectsNilHandler(t *testing.T) {
	_, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return nil },
		dokime.WithSlogDefault(dokime.WithSlogHandler(nil)),
	)
	if err == nil || !strings.Contains(err.Error(), "must not be nil") {
		t.Errorf("expected a nil-factory error from httpenv.New, got %v", err)
	}
}

func TestWithSlogDefault_PanicsOnParallelTest(t *testing.T) {
	t.Parallel()

	defer func() {
		r := recover()
		if r == nil {
			t.Error("expected WithSlogDefault to panic in a parallel test")
			return
		}
		msg, ok := r.(string)
		if !ok || !strings.Contains(msg, "dokime: WithSlogDefault") {
			t.Errorf("panic did not name the option: %v", r)
		}
	}()

	httpenv.Run(t, nil, func(*httpenv.Session) {}, dokime.WithSlogDefault())
}

// destinationRecorder is a WithSlogHandler factory. The router calls the
// factory once per test that receives records, so each buffer is 1 test.
type destinationRecorder struct {
	bufs []*strings.Builder
}

func (d *destinationRecorder) factory(w io.Writer) slog.Handler {
	if w == io.Discard {
		// The router creates a handler for Enabled that is not dependent on a
		// writer. This handler receives no records.
		return slog.NewTextHandler(w, nil)
	}
	buf := &strings.Builder{}
	d.bufs = append(d.bufs, buf)
	return slog.NewTextHandler(buf, nil)
}

func TestNewSlogHandler_RoutesRecordsToTestOfSession(t *testing.T) {
	rec := &destinationRecorder{}

	httpenv.Run(t, nil, func(s *httpenv.Session) {
		logger := slog.New(dokime.NewSlogHandler(s,
			dokime.WithSlogHandler(rec.factory)))
		parentCtx := s.Context()

		logger.Info("p1")

		s.Run("child", func(*testing.T, *httpenv.Session) {
			logger.Info("c1")
			logger.InfoContext(parentCtx, "p-from-child")
		})

		logger.Info("p2")
	})

	if len(rec.bufs) != 2 {
		t.Fatalf("expected exactly 2 destinations (parent, child), got %d", len(rec.bufs))
	}
	parent, child := rec.bufs[0].String(), rec.bufs[1].String()
	for _, want := range []string{"msg=p1", "msg=p-from-child", "msg=p2"} {
		if !strings.Contains(parent, want) {
			t.Errorf("parent destination missing %q:\n%s", want, parent)
		}
	}
	if strings.Contains(parent, "msg=c1") {
		t.Errorf("child record leaked into the parent destination:\n%s", parent)
	}
	if !strings.Contains(child, "msg=c1") || strings.Contains(child, "msg=p") {
		t.Errorf("child destination should hold exactly the child record:\n%s", child)
	}
}

func TestWithSlogDefault_RoutesRecordsToRunningTest(t *testing.T) {
	rec := &destinationRecorder{}
	prev := slog.Default()

	// The test registers this cleanup before httpenv.Run, so it runs after the
	// cleanup of dokime that restores the logger.
	t.Cleanup(func() {
		if slog.Default() != prev {
			t.Error("the previous default logger was not restored after a passing test")
		}
	})

	httpenv.Run(t, nil, func(s *httpenv.Session) {
		slog.Info("parent-msg") //nolint:sloglint // A test of WithSlogDefault.
		s.Run("child", func(*testing.T, *httpenv.Session) {
			slog.Info("child-msg") //nolint:sloglint // A test of WithSlogDefault.
		})
	}, dokime.WithSlogDefault(dokime.WithSlogHandler(rec.factory)))
	if len(rec.bufs) != 2 {
		t.Fatalf("expected exactly 2 destinations (parent, child), got %d", len(rec.bufs))
	}
	if !strings.Contains(rec.bufs[0].String(), "msg=parent-msg") {
		t.Errorf("parent destination missing parent record:\n%s", rec.bufs[0].String())
	}
	if !strings.Contains(rec.bufs[1].String(), "msg=child-msg") {
		t.Errorf("child destination missing child record:\n%s", rec.bufs[1].String())
	}
}

func TestNewSlogHandler_PassingTestShowsRecordsOnlyWithVerbose(t *testing.T) {
	// The records of a test that passes must not go to stderr.
	var failed bool
	var out string
	stderr := captureStderr(t, func() {
		failed, out = dokimetest.FailedOutput(func(t *testing.T) {
			httpenv.Run(t, nil, func(s *httpenv.Session) {
				logger := slog.New(dokime.NewSlogHandler(s))
				logger.Info("passing-msg")
				_, _ = io.WriteString(s.Output(), "passing-output-line\n")
			})
		})
	})

	if failed {
		t.Fatal("the probe was expected to pass")
	}
	if strings.Contains(stderr, "passing-msg") || strings.Contains(stderr, "passing-output-line") {
		t.Errorf("records from a running test leaked to stderr:\n%s", stderr)
	}
	if testing.Verbose() {
		// With -v, the test output shows the output of a test that passes,
		// below that test.
		for _, want := range []string{"msg=passing-msg", "passing-output-line"} {
			if !strings.Contains(out, want) {
				t.Errorf("verbose run should show %q from the passing test, got:\n%s", want, out)
			}
		}
	} else {
		// Without -v, a test that passes shows nothing.
		for _, leak := range []string{"passing-msg", "passing-output-line"} {
			if strings.Contains(out, leak) {
				t.Errorf("passing test leaked %q to output:\n%s", leak, out)
			}
		}
	}
}

func TestNewSlogHandler_HandlerRecordGoesToSendingSubTest(t *testing.T) {
	// Through the session header, the r.Context() of the handler holds the
	// session that sent the request.
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		env, err := httpenv.New(func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			logger := slog.New(dokime.NewSlogHandler(s))
			mux := http.NewServeMux()
			mux.HandleFunc("GET /work", func(w http.ResponseWriter, r *http.Request) {
				logger.InfoContext(r.Context(), "handler-msg")
				w.WriteHeader(http.StatusOK)
			})
			return mux
		})
		if err != nil {
			t.Fatal(err)
		}
		env.Run(t, func(s *httpenv.Session) {
			s.Run("child", func(t *testing.T, s *httpenv.Session) {
				s.App.GET("/work").Expect().Status(http.StatusOK)
				t.Error("child boom")
			})
		})
	})
	if !failed {
		t.Fatal("expected the probe to fail")
	}
	if got := attribution(out, "msg=handler-msg"); got != "dokimetest/child" {
		t.Errorf("server-handler record attributed to %q, want dokimetest/child:\n%s", got, out)
	}
}

func TestNewSlogHandler_ParallelSubTestsGetOwnRecords(t *testing.T) {
	// The rule for the sub-test that runs now cannot attribute the records of
	// parallel sub-tests. The context of the handler must give the session.
	rec := &destinationRecorder{}

	env, err := httpenv.New(func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
		logger := slog.New(dokime.NewSlogHandler(s, dokime.WithSlogHandler(rec.factory)))
		mux := http.NewServeMux()
		mux.HandleFunc("GET /{name}", func(w http.ResponseWriter, r *http.Request) {
			logger.InfoContext(r.Context(), "handled", "name", r.PathValue("name"))
			w.WriteHeader(http.StatusOK)
		})
		return mux
	})
	if err != nil {
		t.Fatal(err)
	}

	t.Run("group", func(t *testing.T) {
		env.Run(t, func(s *httpenv.Session) {
			for _, name := range []string{"alpha", "beta"} {
				s.Run(name, func(t *testing.T, s *httpenv.Session) {
					t.Parallel()
					s.App.GET("/" + name).Expect().Status(http.StatusOK)
				})
			}
		})
	})
	// t.Run returns only after the parallel sub-tests end.

	if len(rec.bufs) != 2 {
		t.Fatalf("expected exactly 2 destinations (one per child), got %d", len(rec.bufs))
	}
	alphaBuf, betaBuf := -1, -1
	for i, buf := range rec.bufs {
		s := buf.String()
		if strings.Contains(s, "name=alpha") {
			alphaBuf = i
		}
		if strings.Contains(s, "name=beta") {
			betaBuf = i
		}
	}
	if alphaBuf == -1 || betaBuf == -1 {
		t.Fatalf("missing a child's record: %q, %q", rec.bufs[0].String(), rec.bufs[1].String())
	}
	if alphaBuf == betaBuf {
		t.Errorf("both children's records landed in the same destination: %q", rec.bufs[alphaBuf].String())
	}
}

func TestSlogHandler_RecordAfterParallelSubTestGoesToParent(t *testing.T) {
	// The parallel sub-test waits in t.Parallel while the parent test continues.
	// A record without a session context then belongs to the parent test.
	_, out := dokimetest.FailedOutput(func(t *testing.T) {
		httpenv.Run(t, nil, func(s *httpenv.Session) {
			logger := slog.New(dokime.NewSlogHandler(s))
			s.Run("par", func(t *testing.T, _ *httpenv.Session) {
				t.Parallel()
			})
			logger.InfoContext(t.Context(), "parent-record")
			t.Error("boom")
		})
	})
	// Without -v, the output has only the logs of the failed parent test.
	before, _, found := strings.Cut(out, "parent-record")
	if !found {
		t.Fatalf("the record is not in the output of the parent test:\n%s", out)
	}
	// With -v, a "=== " line names the test of the lines after it.
	if i := strings.LastIndex(before, "=== "); i >= 0 {
		header, _, _ := strings.Cut(before[i:], "\n")
		if strings.Contains(header, "dokimetest/par") {
			t.Errorf("the record went to the parallel sub-test (%q):\n%s", header, out)
		}
	}
}

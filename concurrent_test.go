package dokime_test

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
)

func TestConcurrent_ReturnsResultsInIndexOrder(t *testing.T) {
	httpenv.Run(t, nil, func(s *httpenv.Session) {
		results := s.Concurrent(5, func(_ dokime.TestingT, _ *httpenv.Session, i int) int { return i * 2 })
		if len(results) != 5 {
			t.Fatalf("expected 5 results, got %d", len(results))
		}
		for i, v := range results {
			if v != i*2 {
				t.Errorf("results[%d]: expected %d, got %d", i, i*2, v)
			}
		}
	})
}

func TestConcurrent_ZeroWorkersReturnsEmptySlice(t *testing.T) {
	httpenv.Run(t, nil, func(s *httpenv.Session) {
		results := s.Concurrent(0, func(_ dokime.TestingT, _ *httpenv.Session, i int) int { return i })
		if len(results) != 0 {
			t.Errorf("expected empty slice, got len %d", len(results))
		}
	})
}

func TestConcurrent_WorkerPanicReachesCaller(t *testing.T) {
	httpenv.Run(t, nil, func(s *httpenv.Session) {
		var recovered any
		func() {
			defer func() {
				recovered = recover()
			}()
			_ = s.Concurrent(3, func(_ dokime.TestingT, _ *httpenv.Session, i int) int {
				switch i {
				case 0:
					panic("string")
				case 1:
					panic(123)
				}
				return i
			})
		}()
		// Workers 0 and 1 both panic. Either panic can come first, so the panic
		// value that the test gets must be 1 of the 2 panic values.
		if recovered != "string" && recovered != 123 {
			t.Errorf("expected panic value \"string\" or 123, got %v (%T)", recovered, recovered)
		}
	})
}

func TestConcurrent_WorkersShareFakeClockInBubble(t *testing.T) {
	const delay = 100 * time.Millisecond
	mux := http.NewServeMux()
	mux.HandleFunc("GET /slow", func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(delay)
		w.WriteHeader(http.StatusOK)
	})

	for _, tc := range []struct {
		name   string
		work   func(s *httpenv.Session)
		wantAt time.Duration
	}{
		{"Advance", func(s *httpenv.Session) { s.Advance(time.Second) }, time.Second},
		{"handler Sleep", func(s *httpenv.Session) {
			s.App.GET("/slow").Expect().Status(http.StatusOK)
		}, delay},
		{"Eventually", func(s *httpenv.Session) {
			deadline := time.Now().Add(200 * time.Millisecond)
			s.Eventually(func() bool { return !time.Now().Before(deadline) }, dokime.Interval(50*time.Millisecond))
		}, 200 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			httpenv.RunInBubble(t, mux, func(s *httpenv.Session) {
				start := time.Now()
				s.Concurrent(4, func(_ dokime.TestingT, s *httpenv.Session, _ int) bool {
					tc.work(s)
					return true
				})
				// The waits of the workers occur concurrently, so the fake
				// clock of the bubble goes forward only once.
				if elapsed := time.Since(start); elapsed != tc.wantAt {
					t.Errorf("the fake clock advanced by %s, want %s", elapsed, tc.wantAt)
				}
			})
		})
	}
}

func TestConcurrent_WorkerFailureStopsOnlyWorker(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ok", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("GET /error", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	mux.HandleFunc("GET /text", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("not-json")) })

	for _, tc := range []struct {
		name string
		stop func(t dokime.TestingT, w *httpenv.Session)
	}{
		{"handle Fatal", func(t dokime.TestingT, _ *httpenv.Session) { t.Fatal("worker failure") }},
		{"handle FailNow", func(t dokime.TestingT, _ *httpenv.Session) { t.FailNow() }},
		{"reporter Fatal", func(_ dokime.TestingT, w *httpenv.Session) { w.Reporter().Fatal("worker failure") }},
		{"reporter Fatalf", func(_ dokime.TestingT, w *httpenv.Session) { w.Reporter().Fatalf("worker %s", "failure") }},
		{"reporter FailNow", func(_ dokime.TestingT, w *httpenv.Session) { w.Reporter().FailNow() }},
		{"failed chain assertion", func(_ dokime.TestingT, w *httpenv.Session) {
			// The Status assertion fails, so the As method stops the worker.
			var v map[string]any
			w.App.GET("/error").Expect().Status(http.StatusOK).As(&v)
		}},
		{"decode failure", func(_ dokime.TestingT, w *httpenv.Session) {
			var v map[string]any
			w.App.GET("/text").Expect().As(&v)
		}},
		{"upstream open error", func(_ dokime.TestingT, w *httpenv.Session) {
			_ = w.Upstream[*fakeConn]("broken")
		}},
		{"FailNow on response T", func(_ dokime.TestingT, w *httpenv.Session) {
			// FailNow without an Error before it must still fail the test, as
			// testing.T.FailNow does.
			w.App.GET("/ok").Expect().Status(http.StatusOK).Response.T.FailNow()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var afterConcurrent, afterRun bool
			failed, out := dokimetest.FailedOutput(func(nested *testing.T) {
				httpenv.Run(nested, mux, func(s *httpenv.Session) {
					checkWorkerFailure(t, s, tc.stop)
					s.Run("child", func(_ *testing.T, s *httpenv.Session) {
						checkWorkerFailure(t, s, tc.stop)
						afterConcurrent = true
					})
				}, dokime.WithUpstream("broken", func(*testing.T, *dokime.UpstreamContext) (*fakeConn, error) {
					return nil, errors.New("boom")
				}))
				afterRun = true
			})
			if !failed {
				t.Errorf("expected the worker failure to fail the test:\n%s", out)
			}
			if !afterConcurrent {
				t.Errorf("the sub-test body did not continue after Concurrent:\n%s", out)
			}
			if !afterRun {
				t.Errorf("the test body did not continue after the worker failure:\n%s", out)
			}
			if strings.Contains(out, "panic") {
				t.Errorf("the worker failure caused a panic:\n%s", out)
			}
		})
	}
}

// checkWorkerFailure runs 3 workers. Worker 0 calls stop. The test checks
// that only this worker stops.
func checkWorkerFailure(t *testing.T, s *httpenv.Session, stop func(t dokime.TestingT, w *httpenv.Session)) {
	t.Helper()
	stopped := make(chan struct{})
	var invoked, returned bool
	const workers = 3
	// The worker handle is wt, so that t stays the handle of the checks.
	results := s.Concurrent(workers, func(wt dokime.TestingT, worker *httpenv.Session, i int) int {
		checkReporterBinding(t, worker, s.T())
		if any(wt) != any(worker.Reporter()) {
			t.Error("the worker got another test handle than the Reporter of its session")
		}
		if i == 0 {
			defer close(stopped)
			invoked = true
			stop(wt, worker)
			returned = true
			return -1
		}
		// The other workers must still complete after the failed worker stops.
		<-stopped
		return i
	})
	if !invoked {
		t.Error("the failing worker did not run")
	}
	if returned {
		t.Error("the worker continued after its failure")
	}
	if !s.T().Failed() {
		t.Error("the worker failure did not fail the current test")
	}
	if len(results) != workers {
		t.Errorf("Concurrent returned %d results, want %d", len(results), workers)
	}
	for i, got := range results {
		if got != i {
			t.Errorf("worker %d result = %d, want %d", i, got, i)
		}
	}
}

func TestConcurrent_PanicLogsWorkerStack(t *testing.T) {
	_, out := dokimetest.FailedOutput(func(t *testing.T) {
		httpenv.Run(t, nil, func(s *httpenv.Session) {
			defer func() {
				if recover() == nil {
					t.Error("Concurrent did not panic")
				}
				t.Fail()
			}()
			s.Concurrent(1, func(dokime.TestingT, *httpenv.Session, int) int { panic("worker exploded") })
		})
	})
	if !strings.Contains(out, "worker 0 panicked: worker exploded") || !strings.Contains(out, "concurrent_test.go") {
		t.Errorf("the output lost the stack of the worker:\n%s", out)
	}
}

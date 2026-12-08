package httpenv_test

import (
	"fmt"
	"net/http"
	"runtime"
	"strings"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
)

func okHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
}

func TestUnsentRequest_FailsWithSourceLine(t *testing.T) {
	cases := []struct {
		name         string
		method, path string
		build        func(s *httpenv.Session) int
	}{
		{"builder", "GET", "/never", func(s *httpenv.Session) int {
			_, _, line, _ := runtime.Caller(0)
			s.App.GET("/never")
			return line + 1
		}},
		{"Send of a template", "POST", "/tpl", func(s *httpenv.Session) int {
			tpl := httpenv.NewRequest().POST("/tpl")
			_, _, line, _ := runtime.Caller(0)
			s.App.Send(tpl)
			return line + 1
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var line int
			failed, out := dokimetest.FailedOutput(func(t *testing.T) {
				httpenv.Run(t, okHandler(), func(s *httpenv.Session) {
					line = c.build(s)
				})
			})
			if !failed {
				t.Fatal("expected the test to fail")
			}
			want := fmt.Sprintf("the request %s %s from unsent_test.go:%d was never sent", c.method, c.path, line)
			if !strings.Contains(out, want) {
				t.Errorf("output does not contain %q:\n%s", want, out)
			}
		})
	}
}

func TestUnsentRequest_OnlyUnsentOneIsReported(t *testing.T) {
	// 1 request in the middle of many sent requests stays unsent. Only that
	// request fails the test, exactly once.
	var line int
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		httpenv.Run(t, okHandler(), func(s *httpenv.Session) {
			for range 500 {
				s.App.GET("/sent").Expect().Status(http.StatusOK)
			}
			_, _, line, _ = runtime.Caller(0)
			s.App.GET("/forgotten")
			for range 500 {
				s.App.GET("/sent").Expect().Status(http.StatusOK)
			}
		})
	})
	if !failed {
		t.Fatal("expected the test to fail")
	}
	// The test runner runs the inner test once per -test.count.
	if n, runs := strings.Count(out, "was never sent"), strings.Count(out, "--- FAIL: dokimetest ("); n != runs {
		t.Errorf("got %d unsent reports in %d runs, want 1 per run:\n%s", n, runs, out)
	}
	want := fmt.Sprintf("the request %s %s from unsent_test.go:%d was never sent", "GET", "/forgotten", line+1)
	if !strings.Contains(out, want) {
		t.Errorf("output does not contain %q:\n%s", want, out)
	}
}

func TestUnsentRequest_SentRequestsPass(t *testing.T) {
	httpenv.Run(t, okHandler(), func(s *httpenv.Session) {
		for range 100 {
			s.App.GET("/a").Expect().Status(http.StatusOK)
		}
		// A builder that a test sends later also counts as sent.
		later := s.App.GET("/later")
		s.App.GET("/b").Expect()
		later.Expect().Status(http.StatusOK)
		// A stream also counts as sent.
		s.App.GET("/s").Stream().Close()

		s.Concurrent(8, func(_ dokime.TestingT, s *httpenv.Session, _ int) struct{} {
			for range 20 {
				s.App.GET("/c").Expect().Status(http.StatusOK)
			}
			return struct{}{}
		})
		s.Run("child", func(_ *testing.T, s *httpenv.Session) {
			s.App.GET("/d").Expect().Status(http.StatusOK)
		})
	})
}

func TestUnsentRequest_FailsSubTest(t *testing.T) {
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		httpenv.Run(t, okHandler(), func(s *httpenv.Session) {
			s.Run("child", func(_ *testing.T, s *httpenv.Session) {
				s.App.DELETE("/child")
			})
		})
	})
	if !failed {
		t.Fatal("expected the test to fail")
	}
	if !strings.Contains(out, "--- FAIL: dokimetest/child") || !strings.Contains(out, "DELETE /child") {
		t.Errorf("the sub-test must report the unsent builder:\n%s", out)
	}
}

func TestUnsentRequest_IsReportedOnceForWorker(t *testing.T) {
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		httpenv.Run(t, okHandler(), func(s *httpenv.Session) {
			s.Concurrent(4, func(_ dokime.TestingT, s *httpenv.Session, i int) struct{} {
				if i == 2 {
					s.App.PUT("/worker")
				}
				return struct{}{}
			})
		})
	})
	if !failed {
		t.Fatal("expected the test to fail")
	}
	if n, runs := strings.Count(out, "PUT /worker"), strings.Count(out, "--- FAIL: dokimetest ("); n != runs {
		t.Errorf("got %d reports of the unsent worker builder in %d runs, want 1 per run:\n%s", n, runs, out)
	}
}

package httpenv_test

import (
	"fmt"
	"net/http"
	"runtime"
	"strings"
	"testing"

	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
)

// TestAssertion_FailurePointsToCaller checks that a failed assertion reports
// the line of the test that called it, also after a passed assertion of the
// same kind.
func TestAssertion_FailurePointsToCaller(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("X-Probe", "a")
		w.WriteHeader(http.StatusTeapot)
		_, _ = w.Write([]byte("body\n"))
	})
	cases := []struct {
		name string
		fail func(s *httpenv.Session) int
	}{
		{"Status", func(s *httpenv.Session) int {
			s.App.GET("/").Expect().Status(http.StatusTeapot)
			_, _, line, _ := runtime.Caller(0)
			s.App.GET("/").Expect().Status(http.StatusOK)
			return line + 1
		}},
		{"Header", func(s *httpenv.Session) int {
			s.App.GET("/").Expect().Header("X-Probe", "a")
			_, _, line, _ := runtime.Caller(0)
			s.App.GET("/").Expect().Header("X-Probe", "b")
			return line + 1
		}},
		{"ContentType", func(s *httpenv.Session) int {
			s.App.GET("/").Expect().ContentType("text/plain")
			_, _, line, _ := runtime.Caller(0)
			s.App.GET("/").Expect().ContentType("application/json")
			return line + 1
		}},
		{"Stream Status", func(s *httpenv.Session) int {
			_, _, line, _ := runtime.Caller(0)
			s.App.GET("/").Stream().Status(http.StatusOK).Close()
			return line + 1
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var line int
			failed, out := dokimetest.FailedOutput(func(t *testing.T) {
				httpenv.Run(t, handler, func(s *httpenv.Session) {
					line = c.fail(s)
				})
			})
			if !failed {
				t.Fatal("expected the test to fail")
			}
			if want := fmt.Sprintf("helper_line_test.go:%d: ", line); !strings.Contains(out, want) {
				t.Errorf("output does not contain %q:\n%s", want, out)
			}
		})
	}
}

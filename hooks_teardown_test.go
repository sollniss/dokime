package dokime_test

import (
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
)

// teardownCase is a test body with AfterEach hooks that fail, skip, or panic.
// want holds the parts of the output of the failed test.
type teardownCase struct {
	name  string
	body  func(*httpenv.Session)
	hooks []func(*httpenv.Session)
	want  []string
}

func panickingBody(*httpenv.Session)  { panic("body exploded") }
func panickingHook(*httpenv.Session)  { panic("hook exploded") }
func failingHook(s *httpenv.Session)  { s.T().FailNow() }
func skippingHook(s *httpenv.Session) { s.T().SkipNow() }
func loggingHook(s *httpenv.Session)  { s.T().Log("later hook ran") }

func teardownCases() []teardownCase {
	bodyPanic := []string{"panic: body exploded", "dokime_test.panickingBody("}
	// In a cleanup, package testing can drop the panic, so the probe checks the
	// failure message of dokime.
	hookPanic := []string{"AfterEach hook panicked: hook exploded", "dokime_test.panickingHook("}
	return []teardownCase{
		{"body panics, hook fails", panickingBody, []func(*httpenv.Session){failingHook}, bodyPanic},
		{"body panics, hook skips", panickingBody, []func(*httpenv.Session){skippingHook}, bodyPanic},
		{"hook panics, later hook fails", nil, []func(*httpenv.Session){panickingHook, failingHook}, hookPanic},
		{"hook panics, later hook skips", nil, []func(*httpenv.Session){panickingHook, skippingHook}, hookPanic},
		{"hook panics, later hook runs", nil, []func(*httpenv.Session){panickingHook, loggingHook},
			append(hookPanic, "later hook ran")},
		{"hook fails, later hook runs", nil, []func(*httpenv.Session){failingHook, loggingHook},
			[]string{"later hook ran"}},
	}
}

func TestTeardownProbe(t *testing.T) {
	// TestAfterEach_KeepsFailuresAndPanics runs this test in a new process,
	// because a panic ends the process.
	name, mode := os.Getenv("DOKIME_TEARDOWN_PROBE"), os.Getenv("DOKIME_TEARDOWN_MODE")
	if name == "" {
		t.Skip("only runs in the process of TestAfterEach_KeepsFailuresAndPanics")
	}
	for _, tc := range teardownCases() {
		if tc.name != name {
			continue
		}
		opts := make([]dokime.EnvironmentOption, 0, len(tc.hooks))
		for _, hook := range tc.hooks {
			var hookOpts []dokime.HookOption
			if mode == "sub" {
				hookOpts = append(hookOpts, dokime.EverySession())
			}
			opts = append(opts, dokime.WithAfterEach(hook, hookOpts...))
		}
		env, err := httpenv.New(func(*testing.T, *dokime.FactoryContext) http.Handler { return nil }, opts...)
		if err != nil {
			t.Fatal(err)
		}
		body := tc.body
		if body == nil {
			body = func(*httpenv.Session) {}
		}
		env.Run(t, func(s *httpenv.Session) {
			switch mode {
			case "sub":
				s.Run("sub", func(_ *testing.T, c *httpenv.Session) { body(c) })
			case "parallel":
				// The parallel sub-session moves the hooks into a cleanup.
				s.Run("parallel", func(t *testing.T, _ *httpenv.Session) { t.Parallel() })
				body(s)
			default:
				body(s)
			}
		})
		return
	}
	t.Fatalf("no teardown case %q", name)
}

func TestAfterEach_KeepsFailuresAndPanics(t *testing.T) {
	for _, tc := range teardownCases() {
		for _, mode := range []string{"", "sub", "parallel"} {
			name := tc.name
			switch mode {
			case "sub":
				name += " in sub-session"
			case "parallel":
				name += " with parallel sub-session"
			}
			t.Run(name, func(t *testing.T) { checkTeardownProbe(t, tc, mode) })
		}
	}
}

// checkTeardownProbe runs TestTeardownProbe for tc in a new process and
// checks its output.
func checkTeardownProbe(t *testing.T, tc teardownCase, mode string) {
	t.Helper()
	// Without -test.v, Go prints only the output of a failed test, so the
	// failure must reach the report of the test.
	cmd := exec.Command(os.Args[0], "-test.run=^TestTeardownProbe$")
	cmd.Env = append(os.Environ(), "DOKIME_TEARDOWN_PROBE="+tc.name, "DOKIME_TEARDOWN_MODE="+mode)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Errorf("the probe passed, want a failure:\n%s", out)
	}
	for _, want := range append(tc.want, "--- FAIL: TestTeardownProbe") {
		if !strings.Contains(string(out), want) {
			t.Errorf("the output has no %q:\n%s", want, out)
		}
	}
}

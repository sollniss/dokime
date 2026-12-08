package dokime_test

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/assertion"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
)

func TestReporter_ReportsToTestOfSession(t *testing.T) {
	failed := dokimetest.Failed(func(root *testing.T) {
		httpenv.Run(root, nil, func(s *httpenv.Session) {
			checkReporterBinding(t, s, root)
			s.Reporter().Error("root reporter failure")
			if !root.Failed() {
				t.Error("reporter did not fail the root test")
			}

			s.Run("child", func(child *testing.T, s *httpenv.Session) {
				checkReporterBinding(t, s, child)
				if child.Failed() {
					t.Error("child must start without failures")
				}
				s.Reporter().Errorf("%s reporter failure", "child")
				if !child.Failed() {
					t.Error("reporter did not fail the child test")
				}
			})
		})
	})
	if !failed {
		t.Error("expected reporter errors to fail the nested test")
	}
}

func TestReporter_FatalStopsTest(t *testing.T) {
	for _, tc := range []struct {
		name string
		stop func(dokime.TestingT)
	}{
		{"Fatal", func(r dokime.TestingT) { r.Fatal("reporter failure") }},
		{"Fatalf", func(r dokime.TestingT) { r.Fatalf("reporter %s", "failure") }},
		{"FailNow", dokime.TestingT.FailNow},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var invoked, returned, afterRun bool
			failed := dokimetest.Failed(func(nested *testing.T) {
				httpenv.Run(nested, nil, func(s *httpenv.Session) {
					invoked = true
					tc.stop(s.Reporter())
					returned = true
				})
				afterRun = true
			})
			if !invoked {
				t.Error("reporter was not invoked")
			}
			if !failed {
				t.Error("expected reporter to fail the nested test")
			}
			if returned {
				t.Error("reporter's fatal method returned")
			}
			if afterRun {
				t.Error("nested test body continued after reporter's fatal method")
			}
		})
	}
}

func checkReporterBinding(t *testing.T, s dokime.Session, want *testing.T) {
	core := dokime.CoreOf(s)
	t.Helper()
	if core.T() != want {
		t.Error("T must return the raw test for the current session")
	}
	if got := core.Reporter().Name(); got != want.Name() {
		t.Errorf("reporter name = %q, want %q", got, want.Name())
	}
}

// TestReporter_IsTestingT checks that the test handles of a session have the
// type Reporter. A function that takes a TestingT accepts a Reporter and a
// [testing.T].
func TestReporter_IsTestingT(t *testing.T) {
	httpenv.Run(t, nil, func(s *httpenv.Session) {
		core := dokime.CoreOf(s)
		calls := core.CallsMatching("calls", dokime.MatcherFunc("all", func(*dokime.Call) bool { return true }))
		for name, r := range map[string]dokime.Reporter{
			"SessionBase.Reporter": s.Reporter(),
			"Core.Reporter":        core.Reporter(),
			"CallSet.Reporter":     calls.Reporter(),
		} {
			if got := r.Name(); got != t.Name() {
				t.Errorf("%s: name = %q, want %q", name, got, t.Name())
			}
			if chain := assertion.NewChain(r, "value"); chain.Failed() {
				t.Errorf("%s: a new chain must not start as failed", name)
			}
		}
		if chain := assertion.NewChain(t, "value"); chain.Failed() {
			t.Error("a new chain of a *testing.T must not start as failed")
		}
	})
}

func TestReporter_WorksAfterEndOfTest(t *testing.T) {
	var sub, top dokime.Reporter
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		httpenv.Run(t, nil, func(s *httpenv.Session) {
			s.Run("sub", func(_ *testing.T, c *httpenv.Session) { sub = c.Reporter() })
			sub.Errorf("late failure of %s", "sub")
			sub.Log("late log of sub")
			top = s.Reporter()
		})
	})
	if !failed || !strings.Contains(out, "late failure of sub") || !strings.Contains(out, "late log of sub") {
		t.Errorf("a report to the ended sub-session must reach the parent test, output:\n%s", out)
	}
	// No test of the session runs now, so the message goes to stderr.
	stderr := captureStderr(t, func() { top.Logf("late log of %s", "top") })
	if !strings.Contains(stderr, "late log of top\n(reported after the end of the test)") {
		t.Errorf("a log after the end of the session tree must go to stderr, got:\n%s", stderr)
	}
}

// lateCase is a message to a Reporter after the end of the test of the
// Reporter.
type lateCase struct {
	name string
	// where selects the Reporter and the goroutine of the call:
	//
	//   - sub: a goroutine calls the Reporter of an ended sub-session.
	//   - parent: the parent test calls the Reporter of an ended sub-session.
	//   - worker: the parent test calls the Reporter of an ended worker.
	//   - cleanup: a cleanup that the test registered before env.Run calls
	//     the Reporter.
	//   - top: TestLateProbeB calls the Reporter of TestLateProbeA.
	//   - across: the call starts in TestLateProbeA, and its argument formats
	//     in TestLateProbeB.
	where    string
	call     lateCall
	wantFail bool
	// wantPanic is true for a failure after the end of the top-level
	// session. No session test runs that the failure can fail.
	wantPanic bool
	// wantStderr is true for a log after the end of the top-level session.
	wantStderr bool
}

// lateCall is the call of a Reporter method in a lateCase.
type lateCall struct {
	fn func(r dokime.Reporter, arg any)
	// line is the line of the function in this file. A message that reaches
	// a test names this line.
	line int
}

// callerLine returns the line of its caller.
func callerLine() int {
	_, _, line, _ := runtime.Caller(1)
	return line
}

func lateCases() []lateCase {
	// Each function is on the line of its call of callerLine.
	report := lateCall{func(r dokime.Reporter, arg any) { r.Errorf("late %v", arg) }, callerLine()}
	log := lateCall{func(r dokime.Reporter, arg any) { r.Logf("late %v", arg) }, callerLine()}
	fatal := lateCall{func(r dokime.Reporter, arg any) { r.Fatalf("late %v", arg) }, callerLine()}
	return []lateCase{
		{name: "error after sub-session end", where: "sub", call: report, wantFail: true},
		{name: "log after sub-session end", where: "sub", call: log},
		{name: "fatal after sub-session end", where: "sub", call: fatal, wantFail: true},
		{name: "fatal on parent after sub-session end", where: "parent", call: fatal, wantFail: true},
		{name: "fatal on parent after worker end", where: "worker", call: fatal, wantFail: true},
		{name: "error in earlier cleanup", where: "cleanup", call: report, wantFail: true, wantPanic: true},
		{name: "log in earlier cleanup", where: "cleanup", call: log, wantStderr: true},
		{name: "fatal in earlier cleanup", where: "cleanup", call: fatal, wantFail: true, wantPanic: true},
		{name: "error after top-level end", where: "top", call: report, wantFail: true, wantPanic: true},
		{name: "log after top-level end", where: "top", call: log, wantStderr: true},
		{name: "fatal after top-level end", where: "top", call: fatal, wantFail: true, wantPanic: true},
		{name: "error across top-level end", where: "across", call: report, wantFail: true, wantPanic: true},
		{name: "log across top-level end", where: "across", call: log, wantStderr: true},
	}
}

//nolint:gochecknoglobals // TestLateProbeA hands the Reporter or the call to TestLateProbeB.
var (
	lateKept dokime.Reporter
	// lateFormat blocks the formatting of the argument of an across case
	// until TestLateProbeB runs.
	lateFormat   = make(chan struct{})
	lateFormatOn = make(chan struct{})
	lateDone     = make(chan struct{})
)

// lateArg formats as "message" after lateFormat is closed.
type lateArg struct{}

func (lateArg) String() string {
	close(lateFormatOn)
	<-lateFormat
	return "message"
}

func lateProbe(t *testing.T) lateCase {
	name := os.Getenv("DOKIME_LATE_PROBE")
	for _, tc := range lateCases() {
		if tc.name == name {
			return tc
		}
	}
	t.Skip("only runs in the process of TestReporter_MessageAfterEndOfTestIsVisible")
	return lateCase{}
}

// callLate runs the call of tc on a goroutine of the application, because
// Fatalf stops the goroutine.
func callLate(tc lateCase, r dokime.Reporter, arg any) {
	go func() {
		defer close(lateDone)
		tc.call.fn(r, arg)
	}()
}

func TestLateProbeA(t *testing.T) {
	tc := lateProbe(t)
	var kept dokime.Reporter
	if tc.where == "cleanup" {
		// This cleanup runs after the cleanups of the session.
		t.Cleanup(func() { tc.call.fn(kept, "message") })
	}
	httpenv.Run(t, nil, func(s *httpenv.Session) {
		switch tc.where {
		case "sub", "parent":
			s.Run("sub", func(_ *testing.T, c *httpenv.Session) { kept = c.Reporter() })
		case "worker":
			s.Concurrent(1, func(w dokime.TestingT, _ *httpenv.Session, _ int) int {
				kept, _ = w.(dokime.Reporter)
				return 0
			})
		case "across":
			callLate(tc, s.Reporter(), lateArg{})
			<-lateFormatOn
			return
		default:
			kept = s.Reporter()
			lateKept = kept
			return
		}
		if tc.where == "sub" {
			callLate(tc, kept, "message")
			<-lateDone
			return
		}
		tc.call.fn(kept, "message")
		t.Log("parent continued")
	})
}

func TestLateProbeB(t *testing.T) {
	tc := lateProbe(t)
	switch tc.where {
	case "across":
		close(lateFormat)
	case "top":
		callLate(tc, lateKept, "message")
	default:
		return
	}
	<-lateDone
}

func TestReporter_MessageAfterEndOfTestIsVisible(t *testing.T) {
	for _, tc := range lateCases() {
		t.Run(tc.name, func(t *testing.T) { checkLateProbe(t, tc) })
	}
}

// checkLateProbe runs TestLateProbeA and TestLateProbeB for tc in a new
// process and checks their output.
func checkLateProbe(t *testing.T, tc lateCase) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestLateProbe[AB]$", "-test.v")
	cmd.Env = append(os.Environ(), "DOKIME_LATE_PROBE="+tc.name)
	raw, err := cmd.CombinedOutput()
	out := string(raw)
	if failed := err != nil; failed != tc.wantFail {
		t.Errorf("probe failed = %v, want %v, output:\n%s", failed, tc.wantFail, out)
	}
	if !strings.Contains(out, "late message") {
		t.Errorf("the output has no message:\n%s", out)
	}
	const wantPanic = "panic: dokime: failure after the end of the session of TestLateProbeA " +
		"(use the test handle in scope after the session ends): late message"
	if late := strings.Contains(out, "late message\n(reported after the end of the test)"); late != tc.wantStderr {
		t.Errorf("message on stderr = %v, want %v, output:\n%s", late, tc.wantStderr, out)
	}
	// A message that reaches a test names the line of its caller.
	wantLine := fmt.Sprintf("reporter_test.go:%d: late message", tc.call.line)
	if !tc.wantPanic && !tc.wantStderr && !strings.Contains(out, wantLine) {
		t.Errorf("the message does not name the line of its caller %q:\n%s", wantLine, out)
	}
	switch {
	case tc.wantPanic:
		if !strings.Contains(out, wantPanic) {
			t.Errorf("the failure did not panic:\n%s", out)
		}
	case strings.Contains(out, "panic:"):
		t.Errorf("the message panicked:\n%s", out)
	case !strings.Contains(out, "--- PASS: TestLateProbeB"):
		t.Errorf("the next test did not pass:\n%s", out)
	case strings.Contains(out, "parent continued"):
		t.Errorf("Fatal did not stop the parent test:\n%s", out)
	}
}

func TestReporter_ErrorWhileSubSessionEndsReachesParent(t *testing.T) {
	done := make(chan struct{})
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		httpenv.Run(t, nil, func(s *httpenv.Session) {
			s.Run("sub", func(t *testing.T, c *httpenv.Session) {
				r := c.Reporter()
				release := make(chan struct{})
				go func() {
					defer close(done)
					<-release
					// Report while Go finishes the sub-test, without
					// synchronization with it. The race detector fails the
					// test if the Reporter touches the finishing sub-test.
					time.Sleep(10 * time.Millisecond)
					r.Errorf("late %s", "failure")
				}()
				t.Cleanup(func() { close(release) })
				// With a sub-test, Go takes no lock of the test after it marks
				// the test as done.
				t.Run("inner", func(*testing.T) {})
			})
			<-done
		})
	})
	if !failed || !strings.Contains(out, "late failure") {
		t.Errorf("the late failure must fail the parent test, failed = %v, output:\n%s", failed, out)
	}
}

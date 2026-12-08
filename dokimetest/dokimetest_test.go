package dokimetest_test

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/sollniss/dokime/dokimetest"
)

func TestFailed_ReportsResult(t *testing.T) {
	if dokimetest.Failed(func(t *testing.T) { t.Log("quiet") }) {
		t.Error("expected a passing body to report failed=false")
	}
	if !dokimetest.Failed(func(t *testing.T) { t.Error("boom") }) {
		t.Error("expected t.Error to report failed=true")
	}
}

func TestFailed_FatalStopsBody(t *testing.T) {
	reachedAfterFatal := false
	failed := dokimetest.Failed(func(t *testing.T) {
		t.Fatal("boom") //nolint:revive // The next line must not run, because t.Fatal stops the body.
		reachedAfterFatal = true
	})
	if !failed {
		t.Error("expected t.Fatal to report failed=true")
	}
	if reachedAfterFatal {
		t.Error("expected t.Fatal to stop the body")
	}
}

func TestFailed_TestHasContextAndCleanups(t *testing.T) {
	// As with a normal test, the context ends just before the cleanups run.
	var liveInBody, doneInCleanup, cleanupRan bool
	dokimetest.Failed(func(t *testing.T) {
		ctx := t.Context()
		liveInBody = ctx != nil && ctx.Err() == nil
		t.Cleanup(func() {
			cleanupRan = true
			doneInCleanup = ctx != nil && ctx.Err() != nil
		})
	})
	if !liveInBody {
		t.Error("expected the nested T to have a live context in the body")
	}
	if !cleanupRan || !doneInCleanup {
		t.Errorf("cleanup ran %v, context done in cleanup %v, want both", cleanupRan, doneInCleanup)
	}
}

func TestFailedOutput_CapturesLogAndSubTestOutput(t *testing.T) {
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		t.Log("log-line")
		t.Run("child", func(t *testing.T) {
			t.Error("child-error")
		})
	})
	if !failed {
		t.Error("expected the nested test to fail")
	}
	for _, want := range []string{"--- FAIL", "log-line", "child-error"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

func TestFailedOutput_RestoresStdout(t *testing.T) {
	before := os.Stdout
	_, _ = dokimetest.FailedOutput(func(t *testing.T) { t.Error("x") })
	if os.Stdout != before {
		t.Error("os.Stdout was not restored")
	}
}

// childEnv marks a run of the test binary that a test started as a child
// process. The test then runs its body with the flags of the child.
const childEnv = "DOKIMETEST_CHILD"

func runChild(t *testing.T, test string, flags ...string) (string, error) {
	t.Helper()
	args := append([]string{"-test.run=^" + test + "$"}, flags...)
	cmd := exec.CommandContext(t.Context(), os.Args[0], args...)
	cmd.Env = append(os.Environ(), childEnv+"=1")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestFailed_RunsFnOnceWithAnyFlags(t *testing.T) {
	if os.Getenv(childEnv) != "" {
		calls := 0
		failed := dokimetest.Failed(func(t *testing.T) {
			calls++
			t.Error("on purpose")
		})
		if !failed || calls != 1 {
			t.Errorf("failed = %v, calls = %d, want true, 1", failed, calls)
		}
		return
	}
	for _, flags := range [][]string{
		{"-test.count=3"},
		{"-test.cpu=1,2"},
		{"-test.skip=Nothing"},
	} {
		t.Run(strings.Join(flags, " "), func(t *testing.T) {
			out, err := runChild(t, "TestFailed_RunsFnOnceWithAnyFlags", flags...)
			if err != nil {
				t.Errorf("child failed: %v\n%s", err, out)
			}
		})
	}
}

func TestFailed_PanicsWithFailfast(t *testing.T) {
	if os.Getenv(childEnv) != "" {
		dokimetest.Failed(func(t *testing.T) { t.Error("on purpose") })
		return
	}
	out, err := runChild(t, "TestFailed_PanicsWithFailfast", "-test.failfast")
	if err == nil {
		t.Fatalf("child passed, want a panic:\n%s", out)
	}
	if !strings.Contains(out, "-failfast is not supported") {
		t.Errorf("output does not explain the panic:\n%s", out)
	}
}

func TestFailed_IndentsVerboseOutput(t *testing.T) {
	if os.Getenv(childEnv) != "" {
		dokimetest.Failed(func(t *testing.T) { t.Error("on purpose") })
		return
	}
	// go test -json runs the test binary with -test.v=test2json. Then the test
	// runner starts each line of a test result with the control byte 22.
	out, err := runChild(t, "TestFailed_IndentsVerboseOutput", "-test.v=test2json")
	if err != nil {
		t.Fatalf("child failed: %v\n%s", err, out)
	}
	if strings.Contains(out, "\x16--- FAIL: dokimetest") {
		t.Errorf("output has a test result for the inner test:\n%q", out)
	}
	if !strings.Contains(out, "    --- FAIL: dokimetest") {
		t.Errorf("output does not show the indented inner result:\n%q", out)
	}
}

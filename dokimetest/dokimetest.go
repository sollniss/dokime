package dokimetest

import (
	"flag"
	"io"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
)

// Failed runs fn as a real test in isolation and reports whether that test
// failed. The [*testing.T] of that test has a context and runs its cleanups.
// A call of t.FailNow stops only fn. The name of that test is always
// "dokimetest". fn runs once, because Failed ignores -run, -skip, -count, and
// -cpu. With -v, Failed writes the output of fn indented to stdout.
//
// Failed panics with -failfast. Concurrent calls of Failed and [FailedOutput]
// run one after the other.
func Failed(fn func(t *testing.T)) bool {
	failed, output := FailedOutput(fn)
	if testing.Verbose() && output != "" {
		_, _ = io.WriteString(os.Stdout, indent(output))
	}
	return failed
}

// FailedOutput runs fn like [Failed] and also returns all output that the test
// runner wrote. If fn passes, the output is present only with -v.
//
// While fn runs, FailedOutput replaces the process-global [os.Stdout]. The
// output thus also contains other output to stdout from parallel tests.
func FailedOutput(fn func(t *testing.T)) (failed bool, output string) {
	runMu.Lock()
	defer runMu.Unlock()

	if f := flag.Lookup("test.failfast"); f != nil && f.Value.String() == "true" {
		panic("dokimetest: -failfast is not supported. The test runner counts the failure of fn " +
			"as a test failure, starts no later test, and still reports the package as passed. " +
			"Run the tests without -failfast.")
	}
	defer isolateFlags()()

	orig := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		panic("dokimetest: stdout capture: " + err.Error())
	}
	os.Stdout = w //nolint:reassign // The test runner writes to os.Stdout. FailedOutput records that output.

	var buf strings.Builder
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(&buf, r)
	}()

	// Restore the stdout in a deferred function. If fn panics, the stdout is
	// then correct again while the panic continues.
	defer func() {
		os.Stdout = orig //nolint:reassign // Restores the old stdout.
		_ = w.Close()
		<-done
		_ = r.Close()
		// With go test -json, the test runner marks its own lines with a
		// control byte. The record is plain text without these bytes.
		output = strings.ReplaceAll(buf.String(), "\x16", "")
	}()

	ran := false
	ok := testing.RunTests(
		func(string, string) (bool, error) { return true, nil },
		[]testing.InternalTest{{Name: "dokimetest", F: func(t *testing.T) {
			// With -cpu, the test runner runs the tests once for each value.
			if ran {
				return
			}
			ran = true
			fn(t)
		}}},
	)
	return !ok, output
}

// runMu guards the process-global [os.Stdout] and the flags of the test
// binary.
var runMu sync.Mutex //nolint:gochecknoglobals // Only 1 call at a time can replace the process-global stdout and flags.

// isolateFlags sets the flags that [testing.RunTests] reads, so the test
// runner runs the function once and does not filter it. The returned function
// also restores GOMAXPROCS, because the test runner sets it for each -cpu
// value.
func isolateFlags() (restore func()) {
	procs := runtime.GOMAXPROCS(0)
	saved := make(map[string]string, 3)
	for name, value := range map[string]string{"test.run": "", "test.skip": "", "test.count": "1"} {
		f := flag.Lookup(name)
		if f == nil {
			continue
		}
		saved[name] = f.Value.String()
		_ = f.Value.Set(value)
	}
	return func() {
		for name, value := range saved {
			_ = flag.Lookup(name).Value.Set(value)
		}
		runtime.GOMAXPROCS(procs)
	}
}

// indent indents each line of the output. Thus go test -json does not read the
// lines of the inner test runner as the result of a test.
func indent(output string) string {
	var b strings.Builder
	for line := range strings.Lines(output) {
		b.WriteString("    ")
		b.WriteString(line)
	}
	return b.String()
}

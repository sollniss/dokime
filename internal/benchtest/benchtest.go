// Package benchtest runs benchmarks that need a *[testing.T].
//
// A session needs the *[testing.T] of a test. A benchmark function has only
// a *[testing.B]. The benchmarks of the module are therefore tests with the
// bench build tag. Each test calls [Run]. Run measures a function with
// [testing.Benchmark] and prints the result in the format of go test -bench.
// So the benchstat tool can compare 2 runs:
//
//	go test -tags bench -run '^TestBench_' -count 6 > new.txt
//
// The go command prints the output of a test that passes only in local
// directory mode, so the command has no package arguments. Run it in each
// directory, or with the -C flag.
package benchtest

import (
	"fmt"
	"runtime"
	"testing"
)

// Run measures fn and prints the result as the benchmark Benchmark<name>.
// fn runs in another goroutine. A failure of fn fails t.
func Run(t *testing.T, name string, fn func(b *testing.B)) {
	t.Helper()
	if raceEnabled {
		t.Skip("the race detector changes the measurement")
	}
	r := testing.Benchmark(func(b *testing.B) {
		b.ReportAllocs()
		fn(b)
	})
	if t.Failed() {
		return
	}
	if r.N == 0 {
		t.Fatalf("benchmark %s did not run, see the output of the benchmark", name)
	}
	fmt.Printf("Benchmark%s-%d\t%s\t%s\n", name, runtime.GOMAXPROCS(0), r.String(), r.MemString())
}

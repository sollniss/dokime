package dokime_test

import (
	"bytes"
	cryptorand "crypto/rand"
	"fmt"
	"maps"
	"math"
	"math/bits"
	"math/rand/v2"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
)

func TestRand_SameTestNameGivesSameSequence(t *testing.T) {
	var seq1, seq2 string

	httpenv.Run(t, nil, func(s *httpenv.Session) {
		seq1 = s.Rand().String(10)
	})

	// Run again with the same test name. The seed and the result are the same.
	httpenv.Run(t, nil, func(s *httpenv.Session) {
		seq2 = s.Rand().String(10)
	})

	if seq1 != seq2 {
		t.Errorf("expected deterministic output, got %q and %q", seq1, seq2)
	}
}

func TestRand_SubTestsWithOtherNamesGetOtherSequences(t *testing.T) {
	// The test reads 16 bytes, so 2 different seeds almost never give the same
	// string.
	var alpha, beta string
	httpenv.Run(t, nil, func(s *httpenv.Session) {
		s.Run("alpha", func(_ *testing.T, child *httpenv.Session) { alpha = child.Rand().String(16) })
		s.Run("beta", func(_ *testing.T, child *httpenv.Session) { beta = child.Rand().String(16) })
	})

	if alpha == beta {
		t.Errorf("differently-named sub-tests should draw different sequences, both got %q", alpha)
	}
}

func TestRand_ValuesStayInRequestedRange(t *testing.T) {
	for _, tc := range []struct {
		name  string
		check func(t *testing.T, r *dokime.Rand)
	}{
		{"Pick", func(t *testing.T, r *dokime.Rand) {
			items := []string{"a", "b", "c"}
			if picked := r.Pick(items...); !slices.Contains(items, picked) {
				t.Errorf("Pick returned %q which is not in items", picked)
			}
		}},
		{"IntRange", func(t *testing.T, r *dokime.Rand) {
			if v := r.IntRange(5, 10); v < 5 || v > 10 {
				t.Errorf("IntRange(5, 10) returned %d", v)
			}
		}},
		{"IntRange with equal bounds", func(t *testing.T, r *dokime.Rand) {
			if v := r.IntRange(7, 7); v != 7 {
				t.Errorf("IntRange(7, 7) returned %d", v)
			}
		}},
		{"Float64Range", func(t *testing.T, r *dokime.Rand) {
			if v := r.Float64Range(1.0, 2.0); v < 1.0 || v >= 2.0 {
				t.Errorf("Float64Range(1.0, 2.0) returned %f", v)
			}
		}},
		{"Bytes", func(t *testing.T, r *dokime.Rand) {
			if b := r.Bytes(16); len(b) != 16 {
				t.Errorf("expected 16 bytes, got %d", len(b))
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			httpenv.Run(t, nil, func(s *httpenv.Session) {
				for range 100 {
					tc.check(t, s.Rand())
				}
			})
		})
	}
}

func TestRand_StringHasLengthAndAlphabet(t *testing.T) {
	httpenv.Run(t, nil, func(s *httpenv.Session) {
		for range 100 {
			str := s.Rand().String(20)
			if len(str) != 20 {
				t.Errorf("expected length 20, got %d", len(str))
			}
			for _, c := range str {
				if (c < 'a' || c > 'z') && (c < '0' || c > '9') {
					t.Errorf("unexpected character %q in string", c)
				}
			}
		}
	})
}

func TestRand_BoolGivesBothValues(t *testing.T) {
	httpenv.Run(t, nil, func(s *httpenv.Session) {
		var sawTrue, sawFalse bool
		for range 100 {
			if s.Rand().Bool() {
				sawTrue = true
			} else {
				sawFalse = true
			}
		}
		if !sawTrue || !sawFalse {
			t.Errorf("expected both true and false over 100 draws, got true=%v false=%v", sawTrue, sawFalse)
		}
	})
}

func TestRand_PanicsOnInvalidArguments(t *testing.T) {
	for _, tc := range []struct {
		name string
		draw func(r *dokime.Rand)
	}{
		{"Float64Range with lo > hi", func(r *dokime.Rand) { _ = r.Float64Range(5, 3) }},
		{"IntRange with lo > hi", func(r *dokime.Rand) { _ = r.IntRange(5, 3) }},
		{"Pick without items", func(r *dokime.Rand) { _ = r.Pick() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if r := recover(); r == nil {
					t.Fatal("expected a panic")
				}
			}()
			httpenv.Run(t, nil, func(s *httpenv.Session) {
				tc.draw(s.Rand())
			})
		})
	}
}

func TestRand_WorkerDrawsAreReproducible(t *testing.T) {
	for _, tc := range []struct {
		name string
		draw func(s *httpenv.Session) [][]int64
	}{
		{"flat", func(s *httpenv.Session) [][]int64 {
			return s.Concurrent(8, func(_ dokime.TestingT, s *httpenv.Session, i int) []int64 {
				// Each worker reads a different number of values, so the
				// workers read in a more mixed order.
				vals := make([]int64, 50+i*10)
				for j := range vals {
					vals[j] = s.Rand().Int64N(1 << 40)
				}
				return vals
			})
		}},
		{"nested", func(s *httpenv.Session) [][]int64 {
			return s.Concurrent(4, func(_ dokime.TestingT, s *httpenv.Session, _ int) []int64 {
				inner := s.Concurrent(3, func(_ dokime.TestingT, s *httpenv.Session, _ int) int64 {
					return s.Rand().Int64N(1 << 40)
				})
				return append(inner, s.Rand().Int64N(1<<40)) // The worker reads 1 more value after Concurrent.
			})
		}},
		{"as source", func(s *httpenv.Session) [][]int64 {
			// An external fake data package uses s.Rand() only as a rand.Source,
			// for example gofakeit.NewFaker(s.Rand()).
			return s.Concurrent(8, func(_ dokime.TestingT, s *httpenv.Session, _ int) []int64 {
				var src interface{ Uint64() uint64 } = s.Rand()
				return []int64{int64(src.Uint64())}
			})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			collect := func() [][]int64 {
				var out [][]int64
				httpenv.Run(t, nil, func(s *httpenv.Session) { out = tc.draw(s) })
				return out
			}
			if a, b := collect(), collect(); !slices.EqualFunc(a, b, slices.Equal[[]int64]) {
				t.Fatalf("worker draws not reproducible:\n%v\n%v", a, b)
			}
		})
	}
}

func TestRand_IsSafeForConcurrentGoroutines(t *testing.T) {
	// The race detector must find no data race. The order of the reads is not
	// deterministic.
	draw := func(r *dokime.Rand) {
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				for range 100 {
					_ = r.IntN(1000)
					_ = r.String(5)
				}
			})
		}
		wg.Wait()
	}
	t.Run("session", func(t *testing.T) {
		httpenv.Run(t, nil, func(s *httpenv.Session) { draw(s.Rand()) })
	})
	t.Run("worker", func(t *testing.T) {
		httpenv.Run(t, nil, func(s *httpenv.Session) {
			s.Concurrent(8, func(_ dokime.TestingT, s *httpenv.Session, _ int) bool {
				draw(s.Rand())
				return true
			})
		})
	})
}

func TestRand_FailedTestLogsSeed(t *testing.T) {
	// dokime logs the seed only for a test that failed. FailedOutput runs the
	// test with the name "dokimetest".
	failed, output := dokimetest.FailedOutput(func(t *testing.T) {
		env, err := httpenv.New(
			func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
		)
		if err != nil {
			t.Fatal(err)
		}
		env.Run(t, func(s *httpenv.Session) {
			_ = s.Rand().String(8) // Use the Rand of the top-level test, so that dokime logs its seed.
			s.Run("create_user", func(t *testing.T, s *httpenv.Session) {
				_ = s.Rand().String(8) // Use the Rand of the sub-test, so that dokime logs its seed.
				t.Error("intentional sub-test failure")
			})
			t.Error("intentional top-level failure")
		})
	})

	if !failed {
		t.Fatalf("expected the probe to fail, but it passed\n%s", output)
	}
	if !strings.Contains(output, `from test name "dokimetest"`) {
		t.Errorf("expected top-level seed log line, got:\n%s", output)
	}
	if !strings.Contains(output, `from test name "dokimetest/create_user"`) {
		t.Errorf("expected sub-test seed log line, got:\n%s", output)
	}
}

func TestRandFor_SameTestNameGivesSameSequence(t *testing.T) {
	// FailedOutput runs each function as a new test with the name
	// "dokimetest".
	draw := func() (v string) {
		dokimetest.Failed(func(t *testing.T) { v = dokime.RandFor(t).String(16) })
		return v
	}
	if a, b := draw(), draw(); a != b {
		t.Errorf("expected deterministic output, got %q and %q", a, b)
	}
}

func TestRandFor_ReturnsOneRandForEachTest(t *testing.T) {
	r := dokime.RandFor(t)
	if dokime.RandFor(t) != r {
		t.Error("a second call returned another Rand")
	}
	t.Run("sub", func(t *testing.T) {
		if dokime.RandFor(t) == r {
			t.Error("the sub-test got the Rand of its parent")
		}
	})
}

func TestRandFor_IsIndependentOfSessionRand(t *testing.T) {
	draw := func(useRandFor bool) (fromSession, fromRandFor string) {
		dokimetest.Failed(func(t *testing.T) {
			if useRandFor {
				fromRandFor = dokime.RandFor(t).String(16)
			}
			httpenv.Run(t, nil, func(s *httpenv.Session) { fromSession = s.Rand().String(16) })
		})
		return fromSession, fromRandFor
	}
	without, _ := draw(false)
	with, fromRandFor := draw(true)
	if with != without {
		t.Errorf("RandFor changed the values of the session: %q, want %q", with, without)
	}
	if fromRandFor == with {
		t.Errorf("RandFor and the session gave the same values %q", with)
	}
}

func TestRandFor_FailedTestLogsSeed(t *testing.T) {
	failed, output := dokimetest.FailedOutput(func(t *testing.T) {
		_ = dokime.RandFor(t).String(8)
		t.Error("intentional failure")
	})
	if !failed {
		t.Fatalf("expected the probe to fail, but it passed\n%s", output)
	}
	if !strings.Contains(output, `dokime: RandFor seed was`) ||
		!strings.Contains(output, `from test name "dokimetest"`) {
		t.Errorf("expected the seed log line of RandFor, got:\n%s", output)
	}
}

const cryptoDrawLen = 32

// drawCrypto reads from the global random source of crypto/rand.
func drawCrypto() []byte {
	b := make([]byte, cryptoDrawLen)
	cryptorand.Read(b) // crypto/rand.Read never returns an error.
	return b
}

func TestWithDeterministicCrypto_ReplaysSameStream(t *testing.T) {
	run := func() []byte {
		var got []byte
		httpenv.Run(t, http.NewServeMux(), func(*httpenv.Session) {
			got = drawCrypto()
		}, dokime.WithDeterministicCrypto())
		return got
	}

	first, second := run(), run()
	if !bytes.Equal(first, second) {
		t.Errorf("crypto/rand output differed between runs: %x vs %x", first, second)
	}
	if bytes.Equal(first, make([]byte, cryptoDrawLen)) {
		t.Error("crypto/rand returned all zeros; the source was not read")
	}
}

func TestWithDeterministicCrypto_RandomWithoutOption(t *testing.T) {
	run := func() []byte {
		var got []byte
		httpenv.Run(t, http.NewServeMux(), func(*httpenv.Session) {
			got = drawCrypto()
		})
		return got
	}

	if first, second := run(), run(); bytes.Equal(first, second) {
		t.Errorf("crypto/rand repeated %x without WithDeterministicCrypto", first)
	}
}

func TestWithDeterministicCrypto_RestoresSourceAfterTest(t *testing.T) {
	var inside []byte
	// The cleanups of the separate test end before the rest of this test reads
	// again.
	dokimetest.Failed(func(t *testing.T) {
		httpenv.Run(t, http.NewServeMux(), func(*httpenv.Session) {
			inside = drawCrypto()
		}, dokime.WithDeterministicCrypto())
	})

	if after := drawCrypto(); bytes.Equal(inside, after) {
		t.Errorf("crypto/rand still seeded after the test returned: %x", after)
	}
}

func TestWithDeterministicCrypto_SubTestContinuesStream(t *testing.T) {
	run := func() (parent, child []byte) {
		httpenv.Run(t, http.NewServeMux(), func(s *httpenv.Session) {
			parent = drawCrypto()
			s.Run("child", func(*testing.T, *httpenv.Session) {
				child = drawCrypto()
			})
		}, dokime.WithDeterministicCrypto())
		return parent, child
	}

	parent1, child1 := run()
	parent2, child2 := run()
	if !bytes.Equal(parent1, parent2) || !bytes.Equal(child1, child2) {
		t.Errorf("stream not reproducible:\nrun 1 %x / %x\nrun 2 %x / %x",
			parent1, child1, parent2, child2)
	}
	if bytes.Equal(parent1, child1) {
		t.Error("sub-test reseeded the crypto source instead of continuing the parent's stream")
	}
}

func TestWithDeterministicCrypto_ParallelSubTestFailsTest(t *testing.T) {
	failed := dokimetest.Failed(func(t *testing.T) {
		httpenv.Run(t, http.NewServeMux(), func(s *httpenv.Session) {
			s.Run("child", func(t *testing.T, _ *httpenv.Session) {
				t.Parallel()
			})
		}, dokime.WithDeterministicCrypto())
	})
	if !failed {
		t.Error("expected a parallel sub-test under WithDeterministicCrypto to fail the test")
	}
}

func TestWithDeterministicCrypto_PanicsOnParallelTest(t *testing.T) {
	t.Parallel()

	defer func() {
		r := recover()
		if r == nil {
			t.Error("expected WithDeterministicCrypto to panic in a parallel test")
			return
		}
		msg, ok := r.(string)
		if !ok || !strings.Contains(msg, "dokime: WithDeterministicCrypto") {
			t.Errorf("panic did not name the option: %v", r)
		}
	}()

	httpenv.Run(t, http.NewServeMux(), func(*httpenv.Session) {}, dokime.WithDeterministicCrypto())
}

func TestSeedProbe(t *testing.T) {
	// TestDokimeSeed_ReplaysEachTest runs this test in a new process with
	// DOKIME_SEED, because dokime reads DOKIME_SEED once when the process
	// starts.
	mode := os.Getenv("DOKIME_SEED_PROBE")
	if mode == "" {
		t.Skip("only runs in the process of TestDokimeSeed_ReplaysEachTest")
	}
	env, err := httpenv.New(func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() })
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a", "b"} {
		t.Run(name, func(t *testing.T) {
			env.Run(t, func(s *httpenv.Session) {
				fmt.Printf("probe %s %s\n", t.Name(), s.Rand().String(16))
				s.Run("sub", func(t *testing.T, s *httpenv.Session) {
					fmt.Printf("probe %s %s\n", t.Name(), s.Rand().String(16))
					if mode == "fail" {
						t.Error("intentional failure")
					}
				})
			})
		})
	}
}

// runSeedProbe runs TestSeedProbe in a new process with the DOKIME_SEED value
// seed, or without DOKIME_SEED if seed is "". It returns the random values of
// each test and the output of the process.
func runSeedProbe(t *testing.T, seed, mode, run string) (map[string]string, string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run="+run, "-test.v")
	cmd.Env = append(slices.DeleteFunc(os.Environ(), func(kv string) bool {
		return strings.HasPrefix(kv, "DOKIME_SEED=")
	}), "DOKIME_SEED_PROBE="+mode)
	if seed != "" {
		cmd.Env = append(cmd.Env, "DOKIME_SEED="+seed)
	}
	out, err := cmd.CombinedOutput()
	if mode != "fail" && err != nil {
		t.Fatalf("probe: %v\n%s", err, out)
	}
	values := map[string]string{}
	for line := range strings.Lines(string(out)) {
		if f := strings.Fields(line); len(f) == 3 && f[0] == "probe" {
			values[f[1]] = f[2]
		}
	}
	return values, string(out)
}

func TestDokimeSeed_ReplaysEachTest(t *testing.T) {
	const all = "^TestSeedProbe$"

	full, _ := runSeedProbe(t, "7", "pass", all)
	if len(full) != 4 {
		t.Fatalf("got values for %d tests, want 4: %v", len(full), full)
	}
	again, _ := runSeedProbe(t, "7", "pass", all)
	if !maps.Equal(full, again) {
		t.Errorf("the same DOKIME_SEED gave other values:\n%v\n%v", full, again)
	}
	seen := map[string]string{}
	for name, v := range full {
		if other, ok := seen[v]; ok {
			t.Errorf("tests %s and %s got the same values with 1 DOKIME_SEED", name, other)
		}
		seen[v] = name
	}

	// A run of 1 test gives that test the values of the full run.
	only, _ := runSeedProbe(t, "7", "pass", all+"/^b$")
	if only["TestSeedProbe/b/sub"] != full["TestSeedProbe/b/sub"] ||
		only["TestSeedProbe/b"] != full["TestSeedProbe/b"] {
		t.Errorf("a run of only b gave other values: %v, full run %v", only, full)
	}

	// Without DOKIME_SEED, the values are the values of DOKIME_SEED=0.
	unset, _ := runSeedProbe(t, "", "pass", all)
	zero, _ := runSeedProbe(t, "0", "pass", all)
	if !maps.Equal(unset, zero) {
		t.Errorf("no DOKIME_SEED and DOKIME_SEED=0 differ:\n%v\n%v", unset, zero)
	}
	if maps.Equal(unset, full) {
		t.Error("DOKIME_SEED=7 gave the values of a run without DOKIME_SEED")
	}

	// The failure message names the DOKIME_SEED value that gives the values
	// again.
	failed, out := runSeedProbe(t, "7", "fail", all)
	if !strings.Contains(out, "To get it again, run with DOKIME_SEED=7.") {
		t.Errorf("the failure message does not name DOKIME_SEED=7:\n%s", out)
	}
	if !maps.Equal(failed, full) {
		t.Errorf("the failed run gave other values:\n%v\n%v", failed, full)
	}
}

func TestDeriveSeed_DependsOnLabelAndSubTest(t *testing.T) {
	var first, second []uint64
	for _, out := range []*[]uint64{&first, &second} {
		httpenv.Run(t, nil, func(s *httpenv.Session) {
			*out = append(*out, s.DeriveSeed("a"), s.DeriveSeed("b"), s.DeriveSeed("a"))
			if s.Rand().Used() {
				t.Error("DeriveSeed read from Rand")
			}
			s.Run("sub", func(_ *testing.T, sub *httpenv.Session) {
				if sub.DeriveSeed("a") == s.DeriveSeed("a") {
					t.Error("a sub-test got the seed of its parent")
				}
			})
		})
	}
	if !slices.Equal(first, second) {
		t.Errorf("the runs differ: %v and %v", first, second)
	}
	if first[0] != first[2] || first[0] == first[1] {
		t.Errorf("seeds %v: want the same seed for the same label and another for another label", first)
	}
	// Similar labels give unrelated seeds: about half of the 64 bits differ.
	if diff := bits.OnesCount64(first[0] ^ first[1]); diff < 16 {
		t.Errorf("the seeds of the labels a and b differ in only %d bits", diff)
	}
}

func TestIntRange_WideRanges(t *testing.T) {
	// IntRange accepts every valid range. The valid ranges include ranges
	// with more values than an int can count.
	r := &dokime.Rand{Rand: rand.New(rand.NewPCG(1, 2))}
	for _, tc := range []struct{ lo, hi int }{
		{0, math.MaxInt},
		{math.MinInt, math.MaxInt},
		{-1, math.MaxInt},
	} {
		func() {
			defer func() {
				if p := recover(); p != nil {
					t.Errorf("IntRange(%d, %d) panicked: %v", tc.lo, tc.hi, p)
				}
			}()
			_ = r.IntRange(tc.lo, tc.hi)
		}()
	}
}

// maxSource is a [rand.Source] that always returns the largest value.
type maxSource struct{}

func (maxSource) Uint64() uint64 { return math.MaxUint64 }

func TestFloat64Range_StaysBelowHi(t *testing.T) {
	// Float64Range returns a value below the upper limit, also for the largest
	// value of the source. Here the range is small compared to its lower limit.
	r := &dokime.Rand{Rand: rand.New(maxSource{})}
	lo := 1.0
	hi := 1 + 3*math.Pow(2, -52)
	if got := r.Float64Range(lo, hi); got >= hi {
		t.Errorf("Float64Range(%v, %v) = %v, want < hi", lo, hi, got)
	}
}

// TestFloat64RangeSpreadsOverAWideRange checks that Float64Range spreads its
// values over the whole range, also for a range that is wider than the largest
// float64.
func TestFloat64RangeSpreadsOverAWideRange(t *testing.T) {
	r := &dokime.Rand{Rand: rand.New(rand.NewPCG(1, 2))}
	lo, hi := -math.MaxFloat64, math.MaxFloat64
	top := math.Nextafter(hi, lo)
	const n = 1000
	atTop, positive := 0, 0
	for range n {
		v := r.Float64Range(lo, hi)
		if v < lo || v >= hi {
			t.Fatalf("Float64Range(%v, %v) = %v, want a value in [lo, hi)", lo, hi, v)
		}
		if v == top {
			atTop++
		}
		if v > 0 {
			positive++
		}
	}
	// Each float64 in the range has a very small chance, so no value repeats.
	if atTop > 1 {
		t.Errorf("%d of %d values are %v, the largest value below hi; %d values are positive", atTop, n, top, positive)
	}
}

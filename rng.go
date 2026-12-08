package dokime

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"hash/fnv"
	"math"
	"math/rand/v2"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/cryptotest"
)

// Rand returns the deterministic random generator of the session. Its seed
// comes from the package of the test, the test name, and the DOKIME_SEED
// environment variable. To get a failure again, run with the DOKIME_SEED value
// from the failure message. Each sub-session and each [SessionBase.Concurrent]
// worker has its own generator. Each call returns the same value.
func (api sessionAPI) Rand() *Rand {
	s := api.c
	return s.rng
}

// DeriveSeed returns a seed for a part of the test with the given label. The
// seed comes from the seed of [Core.Rand] and the label. DeriveSeed does not
// read from Rand, so it does not change the values that Rand gives. 2 similar
// labels give unrelated seeds.
//
// If the test fails, a cleanup logs the seed, as for a test that used Rand.
func (api sessionAPI) DeriveSeed(label string) uint64 {
	s := api.c
	s.rng.derived.Store(true)
	return deriveSeed(s.rng.seed, label)
}

// WithDeterministicCrypto seeds crypto/rand with the same seed as
// [Core.Rand]. Thus the values that the application gets from crypto/rand are
// the same on each run. Sub-sessions continue the sequence of the parent test.
//
// The source is process-global, so the test and its parent tests must not
// call t.Parallel. Such a call panics. The seeded output can change with the
// Go version. The option does not work with Go Cryptographic Module v1.0.0.
// See [cryptotest.SetGlobalRandom].
func WithDeterministicCrypto() EnvironmentOption {
	return EnvironmentOptionFunc(func(c *EnvironmentConfig) error {
		c.base.deterministicCrypto = true
		return nil
	})
}

// Rand is a deterministic random generator. Its seed comes from the package
// of the test, the test name, and DOKIME_SEED. Rand embeds [rand.Rand] and adds
// methods for data that tests usually need.
//
// The values are the same only on the same code with the same versions of
// dokime, Go, and each library that reads from the Rand. Goroutines can use a
// Rand concurrently, but the scheduler then decides the order of the values.
type Rand struct {
	*rand.Rand

	src lockedSource
	// own is the value of the Rand field that newRNGFromSeed created. The test can
	// replace the Rand field. String and Bytes then use the new value.
	own  *rand.Rand
	seed uint64
	// derived is true after [Core.DeriveSeed]. A failed test then
	// logs the seed, also if it read no value from Rand.
	derived atomic.Bool
}

// RandFor returns the Rand of the test t, for code that has no session. Each
// call for the same t returns the same Rand. A sub-test gets its own Rand.
// The seed comes from the package of the test, the test name, and
// DOKIME_SEED, as for a session. The values differ from those of the Rand
// field of a session of t. RandFor needs no environment.
func RandFor(t testing.TB) *Rand {
	if r, ok := testRands.Load(t); ok {
		return r.(*Rand) //nolint:errcheck // The map holds only *Rand values.
	}
	r, loaded := testRands.LoadOrStore(t, newRNGFromSeed(deriveSeed(seedFor(t.Name()), "RandFor")))
	rng := r.(*Rand) //nolint:errcheck // The map holds only *Rand values.
	if !loaded {
		t.Cleanup(func() { testRands.Delete(t) })
		logSeedOnFailure(t, "RandFor", rng)
	}
	return rng
}

func newRNGFromSeed(seed uint64) *Rand {
	r := &Rand{seed: seed}
	r.src.pcg.Seed(seed, seed)
	r.src.raw = rand.New(&r.src.pcg) //nolint:gosec // Tests need deterministic values.
	r.own = rand.New(&r.src)         //nolint:gosec // Tests need deterministic values.
	r.Rand = r.own
	return r
}

// String returns a random string of n bytes. Each byte is a letter from a to z
// or a digit from 0 to 9. All 36 characters have the same chance.
func (r *Rand) String(n int) string {
	b := make([]byte, n)
	src, locked := r.batch(n)
	for i := 0; i < n; {
		v := src.Uint64N(alphanumericSpan)
		for end := min(i+alphanumericPerValue, n); i < end; i++ {
			b[i] = alphanumeric[v%uint64(len(alphanumeric))]
			v /= uint64(len(alphanumeric))
		}
	}
	if locked {
		r.src.mu.Unlock()
	}
	return string(b)
}

// Pick returns a random element of items. If items is empty, Pick panics.
func (r *Rand) Pick(items ...string) string {
	if len(items) == 0 {
		panic("dokime: RNG.Pick called with no items")
	}
	return items[r.IntN(len(items))]
}

// IntRange returns a random int in the range [lo, hi]. The range includes lo
// and hi. If lo > hi, IntRange panics.
func (r *Rand) IntRange(lo, hi int) int {
	if lo > hi {
		panic(fmt.Sprintf("dokime: IntRange: lo (%d) must be <= hi (%d)", lo, hi))
	}
	// The difference in uint64 is correct for any range. For the same bound,
	// Uint64N gives the same values as IntN.
	span := uint64(hi) - uint64(lo) //nolint:gosec // The conversion wraps on purpose.
	if span == math.MaxUint64 {
		return int(r.Uint64()) //nolint:gosec // Every int is in the range.
	}
	return lo + int(r.Uint64N(span+1)) //nolint:gosec // The sum wraps into the range.
}

// Float64Range returns a random float64 in [lo, hi). If lo > hi, Float64Range
// panics.
func (r *Rand) Float64Range(lo, hi float64) float64 {
	if lo > hi {
		panic(fmt.Sprintf("dokime: Float64Range: lo (%v) must be <= hi (%v)", lo, hi))
	}
	f := r.Float64()
	v := lo + f*(hi-lo)
	if math.IsInf(hi-lo, 0) {
		// For a very wide range, the difference is infinite. lo and hi then
		// have different signs, so the sum of the 2 products cannot be infinite.
		v = lo*(1-f) + hi*f
	}
	if v >= hi && lo < hi {
		// After the addition, the sum can be equal to hi. The result must be
		// below hi.
		v = math.Nextafter(hi, lo)
	}
	return v
}

// Bool returns true or false. The 2 results have the same chance.
func (r *Rand) Bool() bool {
	return r.IntN(2) == 1 //nolint:mnd // 2 is the number of possible results of Bool.
}

// Bytes returns n random bytes.
func (r *Rand) Bytes(n int) []byte {
	b := make([]byte, n)
	src, locked := r.batch(n)
	i := 0
	for ; i+8 <= n; i += 8 {
		binary.LittleEndian.PutUint64(b[i:], src.Uint64())
	}
	if i < n {
		for v := src.Uint64(); i < n; i++ {
			b[i] = byte(v)
			v >>= 8
		}
	}
	if locked {
		r.src.mu.Unlock()
	}
	return b
}

// Used reports whether a caller got at least 1 value from the random generator.
func (r *Rand) Used() bool { return r.src.used.Load() }

// batch returns the generator for 1 call of String or Bytes. If batch returns
// true, batch holds the lock of the source. The caller must then unlock it.
// For n = 0, or if the test replaced the Rand field, batch returns the Rand
// field.
func (r *Rand) batch(n int) (*rand.Rand, bool) {
	if n <= 0 || r.Rand != r.own || r.own == nil {
		return r.Rand, false
	}
	r.src.markUsed()
	r.src.mu.Lock()
	return r.src.raw, true
}

const alphanumeric = "abcdefghijklmnopqrstuvwxyz0123456789"

// [Rand.String] takes alphanumericPerValue characters from 1 value below
// alphanumericSpan, 1 base-36 digit for each character. 36^12 also fits into
// a uint64, but Uint64N then rejects about 23% of the random values and reads
// again. For 36^11, Uint64N rejects less than 1%.
const (
	alphanumericPerValue        = 11
	alphanumericSpan     uint64 = 131621703842267136 // 36^11
)

// lockedSource wraps a [rand.PCG] with a mutex, so goroutines can call the
// methods of [rand.Rand] concurrently.
type lockedSource struct {
	mu  sync.Mutex
	pcg rand.PCG
	// raw reads the PCG without the lock. Use raw only while you hold the
	// mutex.
	raw  *rand.Rand
	used atomic.Bool
}

func (s *lockedSource) Uint64() uint64 {
	s.markUsed()
	s.mu.Lock()
	v := s.pcg.Uint64()
	s.mu.Unlock()
	return v
}

// markUsed records that a caller got a value. Most calls find the mark
// already set, so they only read it.
func (s *lockedSource) markUsed() {
	if !s.used.Load() {
		s.used.Store(true)
	}
}

// testRands holds the Rand of [RandFor] for each test. The cleanup of a test
// removes its entry.
//
//nolint:gochecknoglobals // A test can call RandFor from any package.
var testRands sync.Map // testing.TB -> *Rand

// deriveSeed returns the seed for the label from the given seed. SHA-256
// changes about half of the bits of the result for each changed bit of the
// input, so similar labels give unrelated seeds.
func deriveSeed(seed uint64, label string) uint64 {
	var buf [64]byte
	b := binary.LittleEndian.AppendUint64(buf[:0], seed)
	sum := sha256.Sum256(append(b, label...))
	return binary.LittleEndian.Uint64(sum[:8])
}

// seedFor returns the seed of a test. The same DOKIME_SEED gives each test the
// same seed again, in every order and with every -run pattern.
func seedFor(testName string) uint64 {
	return mixSeed(envSeed, testPackage(), testName)
}

// testPackage returns the import path of the package that the test binary
// tests. The go command runs the test binaries of different packages at the
// same time. With the package in the seed, the rows of 2 tests with the same
// name in a shared database do not collide. The import path is the same on
// every computer.
//
//nolint:gochecknoglobals // The package of the binary does not change.
var testPackage = sync.OnceValue(func() string {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	return strings.TrimSuffix(bi.Path, ".test")
})

func mixSeed(base uint64, pkg, testName string) uint64 {
	h := fnv.New64a()
	var b [8]byte
	binary.LittleEndian.PutUint64(b[:], base)
	// The 0 byte separates the package from the name.
	_, _ = h.Write(b[:])
	_, _ = h.Write([]byte(pkg))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(testName))
	return h.Sum64()
}

// envSeed is the value of DOKIME_SEED, or 0.
var envSeed, envSeedSet = parseEnvSeed() //nolint:gochecknoglobals // The package reads DOKIME_SEED once when it starts.

func parseEnvSeed() (uint64, bool) {
	s := os.Getenv("DOKIME_SEED")
	if s == "" {
		return 0, false
	}
	v, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		panic(fmt.Sprintf("dokime: invalid DOKIME_SEED %q: %v", s, err))
	}
	return v, true
}

// seedGlobalCrypto sets the seeded global random source of crypto/rand while
// the test runs. It must run before the stores open, so the store cleanups
// also read from the seeded sequence. The deferred function names the option
// WithDeterministicCrypto in the panic, because the test itself never names
// cryptotest.
func seedGlobalCrypto(t *testing.T, seed uint64) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			panic(fmt.Sprintf("dokime: WithDeterministicCrypto: %v\n\t"+
				"WithDeterministicCrypto seeds process-global crypto randomness, so the test "+
				"and all of its ancestors must not call t.Parallel, and the binary must not be "+
				"built against Go Cryptographic Module v1.0.0. Drop the t.Parallel call or the "+
				"option.", r))
		}
	}()
	cryptotest.SetGlobalRandom(t, seed)
}

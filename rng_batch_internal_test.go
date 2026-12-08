package dokime

import (
	"encoding/binary"
	"math"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The tests in this file check String and Bytes. Both must give the values of
// a reference implementation that reads each value from the Rand field.

// stringReference is String without the lock, with [strconv.FormatUint]. Each
// value below 36^11 gives 11 characters: the digits in base 36, from the
// lowest digit to the highest digit.
func stringReference(r *rand.Rand, n int) string {
	var sb strings.Builder
	for sb.Len() < n {
		digits := strconv.FormatUint(r.Uint64N(alphanumericSpan), 36)
		digits = strings.Repeat("0", alphanumericPerValue-len(digits)) + digits
		for i := len(digits) - 1; i >= 0 && sb.Len() < n; i-- {
			d, _ := strconv.ParseUint(digits[i:i+1], 36, 8)
			sb.WriteByte(alphanumeric[d])
		}
	}
	return sb.String()
}

// bytesReference is Bytes without the lock: 8 bytes for each value, from the
// lowest byte to the highest byte.
func bytesReference(r *rand.Rand, n int) []byte {
	var b []byte
	for len(b) < n {
		b = binary.LittleEndian.AppendUint64(b, r.Uint64())
	}
	return b[:n]
}

func TestRand_AlphanumericSpanRejectsFewDraws(t *testing.T) {
	p := uint64(1)
	for range alphanumericPerValue {
		p *= uint64(len(alphanumeric))
	}
	if p != alphanumericSpan {
		t.Errorf("36^%d = %d, want alphanumericSpan %d", alphanumericPerValue, p, alphanumericSpan)
	}
	// Uint64N rejects a value with the chance (2^64 % n) / 2^64.
	if rate := float64(-p%p) / math.Exp2(64); rate >= 0.01 {
		t.Errorf("Uint64N(%d) rejects %.2f%% of the draws, want less than 1%%", p, 100*rate)
	}
}

func FuzzRand_StringAndBytesMatchReference(f *testing.F) {
	for _, seed := range []uint64{0, 1, 42, 1 << 63} {
		f.Add(seed, []byte{0, 1, 16, 255, 3, 70, 48, 49, 50})
	}
	f.Fuzz(func(t *testing.T, seed uint64, ops []byte) {
		got, want := newRNGFromSeed(seed), newRNGFromSeed(seed)
		for i, op := range ops {
			checkRandOp(t, i, op, got, want)
		}
	})
}

// checkRandOp runs 1 operation on got. It runs the same operation on want
// through the reference implementation. The low 2 bits of op select the
// operation. The other bits are the size.
func checkRandOp(t *testing.T, i int, op byte, got, want *Rand) {
	t.Helper()
	n := int(op >> 2)
	switch op & 3 {
	case 0:
		w := ""
		if n > 0 {
			w = stringReference(want.Rand, n)
		}
		if g := got.String(n); g != w {
			t.Fatalf("op %d: String(%d) = %q, want %q", i, n, g, w)
		}
	case 1:
		w := []byte{}
		if n > 0 {
			w = bytesReference(want.Rand, n)
		}
		if g := got.Bytes(n); !slices.Equal(g, w) {
			t.Fatalf("op %d: Bytes(%d) = %v, want %v", i, n, g, w)
		}
	case 2:
		if g, w := got.Uint64(), want.Uint64(); g != w {
			t.Fatalf("op %d: Uint64 = %d, want %d", i, g, w)
		}
	default:
		if g, w := got.IntN(n+1), want.IntN(n+1); g != w {
			t.Fatalf("op %d: IntN(%d) = %d, want %d", i, n+1, g, w)
		}
	}
	if got.Used() != want.Used() {
		t.Fatalf("op %d: Used = %v, want %v", i, got.Used(), want.Used())
	}
}

// chiSquare compares each count with the mean of the counts. For each count,
// it multiplies the difference by itself and divides the result by the mean.
// chiSquare returns the sum of these results. If some values come more often
// than others, the sum is large.
func chiSquare(counts []int) float64 {
	total := 0
	for _, c := range counts {
		total += c
	}
	expected := float64(total) / float64(len(counts))
	var sum float64
	for _, c := range counts {
		d := float64(c) - expected
		sum += d * d / expected
	}
	return sum
}

// The limits of chiSquare for the tests below. If all values have the same
// chance, the mean of the result is the number of counts minus 1. The limits
// are far above that mean. The tests use fixed seeds, so they are
// deterministic.
const (
	chiLimitAlphanumeric = 100 // 36 counts
	chiLimitByte         = 400 // 256 counts
)

func TestRand_StringIsUniformAtEachPosition(t *testing.T) {
	r := newRNGFromSeed(7)
	const draws = 3000
	// 1 string of 11 characters uses exactly 1 value, so each position of
	// the string is 1 digit of the value.
	perPos := make([][]int, alphanumericPerValue)
	for i := range perPos {
		perPos[i] = make([]int, len(alphanumeric))
	}
	all := make([]int, len(alphanumeric))
	for range draws {
		for pos, c := range []byte(r.String(alphanumericPerValue)) {
			idx := strings.IndexByte(alphanumeric, c)
			perPos[pos][idx]++
			all[idx]++
		}
	}
	if x := chiSquare(all); x > chiLimitAlphanumeric/3 {
		t.Errorf("all positions: chi-square %.1f, want at most %d", x, chiLimitAlphanumeric/3)
	}
	for pos, counts := range perPos {
		if x := chiSquare(counts); x > chiLimitAlphanumeric {
			t.Errorf("position %d: chi-square %.1f, want at most %d", pos, x, chiLimitAlphanumeric)
		}
	}
}

func TestRand_BytesAreUniform(t *testing.T) {
	r := newRNGFromSeed(7)
	counts := make([]int, 256)
	for range 1000 {
		// 13 bytes use 1 full value and 5 bytes of a second value.
		for _, c := range r.Bytes(13) {
			counts[c]++
		}
	}
	if x := chiSquare(counts); x > chiLimitByte {
		t.Errorf("chi-square %.1f, want at most %d", x, chiLimitByte)
	}
}

func TestRand_StringOfZeroDoesNotMarkUsed(t *testing.T) {
	r := newRNGFromSeed(1)
	if r.String(0) != "" || len(r.Bytes(0)) != 0 || r.Used() {
		t.Errorf("String(0) and Bytes(0) must return empty values and leave Used false")
	}
}

func TestRand_StringUsesReplacedRandField(t *testing.T) {
	r := newRNGFromSeed(1)
	r.Rand = rand.New(rand.NewPCG(7, 7))
	ref := rand.New(rand.NewPCG(7, 7))
	if g, w := r.String(20), stringReference(ref, 20); g != w {
		t.Errorf("String = %q, want %q from the replaced field", g, w)
	}
	if g, w := r.Bytes(20), bytesReference(ref, 20); !slices.Equal(g, w) {
		t.Errorf("Bytes = %v, want %v from the replaced field", g, w)
	}
	if r.Used() {
		t.Error("the replaced field does not read the source of dokime, so Used must stay false")
	}
}

func TestRand_StringWorksOnRandWithoutSource(t *testing.T) {
	r := &Rand{Rand: rand.New(rand.NewPCG(3, 3))}
	ref := rand.New(rand.NewPCG(3, 3))
	if g, w := r.String(10), stringReference(ref, 10); g != w {
		t.Errorf("String = %q, want %q", g, w)
	}
}

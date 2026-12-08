// This file contains the comparisons of a JSON value for the mixin and the
// check functions. Each compare function returns the empty string for a correct
// value. For an incorrect value, it returns the failure message.

package jsonq

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/big"
	"slices"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/sollniss/dokime/assertion"
)

// Integer is the constraint for the integer types that [JSONAsserter.Int] and
// [Int] compare.
type Integer interface {
	~int | ~int8 | ~int16 | ~int32 | ~int64 |
		~uint | ~uint8 | ~uint16 | ~uint32 | ~uint64 | ~uintptr
}

const (
	notJSON      = "the response body is not valid JSON"
	notJSONLines = "the response body is not valid JSON Lines"
	notJSONLine  = "the line is not valid JSON"
)

type validKey struct{}

// valid reports whether the response body is valid JSON. The response caches
// the result, so the mixin and the check functions validate the body only once.
func valid(resp *assertion.Payload) bool {
	ok, _ := resp.Cached(validKey{}, func() (bool, error) {
		return gjson.ValidBytes(resp.Body), nil
	})
	return ok
}

// isLinesPath reports whether the gjson path reads JSON Lines: a path that
// starts with "..", for example "..#" for the number of lines.
func isLinesPath(path string) bool { return strings.HasPrefix(path, "..") }

// queryBody returns the bytes that the gjson path reads. A path of JSON Lines
// reads only the complete lines of a partial body, as [JSONExt.JSONLines]
// does.
func queryBody(p *assertion.Payload, path string) []byte {
	if isLinesPath(path) {
		return completeLines(p)
	}
	return p.Body
}

// invalidFor returns the failure message for a body that the path cannot
// read, or "". A path of JSON Lines needs a body of JSON Lines. Every other
// path needs a body of 1 JSON value.
func invalidFor(p *assertion.Payload, path string) string {
	if isLinesPath(path) {
		for _, l := range lines(p) {
			if !l.valid {
				return notJSONLines
			}
		}
		return ""
	}
	if !valid(p) {
		return notJSON
	}
	return ""
}

func compareNull(r gjson.Result) string {
	if r.Type != gjson.Null {
		return "expected null, got " + describe(r)
	}
	return ""
}

func compareString(r gjson.Result, want string) string {
	switch {
	case r.Type != gjson.String:
		return fmt.Sprintf("expected string %q, got %s", want, describe(r))
	case r.Str != want:
		return fmt.Sprintf("expected %q, got %q", want, r.Str)
	}
	return ""
}

func compareInt[T Integer](r gjson.Result, want T) string {
	if r.Type != gjson.Number {
		return fmt.Sprintf("expected number %d, got %s", want, describe(r))
	}
	// A plain integer that is equal needs no big number.
	if want >= 0 {
		if u, err := strconv.ParseUint(r.Raw, 10, 64); err == nil && u == uint64(want) {
			return ""
		}
	} else if i, err := strconv.ParseInt(r.Raw, 10, 64); err == nil && i == int64(want) {
		return ""
	}
	n, whole := integerValue(r.Raw)
	if !whole {
		return fmt.Sprintf("expected %d, got non-whole number %s", want, r.Raw)
	}
	var w big.Int
	if want < 0 {
		w.SetInt64(int64(want))
	} else {
		w.SetUint64(uint64(want))
	}
	if n == nil || n.Cmp(&w) != 0 {
		return fmt.Sprintf("expected %d, got %s", want, r.Raw)
	}
	return ""
}

// integerValue returns the value of a JSON number as an integer. If the number
// has a fraction, whole is false, also for a fraction that a float64 cannot
// hold, as in 1.00000000000000001. For a whole number with an exponent above
// maxExactExponent, n is nil.
func integerValue(text string) (n *big.Int, whole bool) {
	if r, ok := exactNumber(text); ok {
		if !r.IsInt() {
			return nil, false
		}
		return r.Num(), true
	}
	// The exponent is too large for an exact value.
	mantissa, exp, _ := strings.Cut(strings.ToLower(text), "e")
	if strings.Trim(mantissa, "-+0.") == "" {
		return new(big.Int), true
	}
	// A large positive exponent gives a whole number that fits in no int64.
	// A large negative exponent gives a fraction.
	return nil, !strings.HasPrefix(exp, "-")
}

func compareFloat(r gjson.Result, want float64) string {
	switch {
	case r.Type != gjson.Number:
		return fmt.Sprintf("expected number %v, got %s", want, describe(r))
	case r.Num != want:
		return fmt.Sprintf("expected %v, got %v", want, r.Num)
	}
	return ""
}

func compareBool(r gjson.Result, want bool) string {
	switch {
	case r.Type != gjson.True && r.Type != gjson.False:
		return fmt.Sprintf("expected bool %v, got %s", want, describe(r))
	case r.Bool() != want:
		return fmt.Sprintf("expected %v, got %v", want, r.Bool())
	}
	return ""
}

func compareEqual(r gjson.Result, want any) string {
	wantJSON, err := json.Marshal(want)
	if err != nil {
		return fmt.Sprintf("cannot encode expected value: %v", err)
	}
	if sameJSONText(wantJSON, r.Raw) {
		return ""
	}
	_, msg := jsonEqual(wantJSON, []byte(r.Raw))
	return msg
}

// sameJSONText reports whether got has the same text as want, also without
// whitespace. Equal texts are always equal values, so compareEqual then needs
// no decode.
func sameJSONText(want []byte, got string) bool {
	if string(want) == got {
		return true
	}
	// The text of json.Marshal has no whitespace, so a shorter actual text
	// cannot be the same.
	if len(got) < len(want) {
		return false
	}
	var compact bytes.Buffer
	compact.Grow(len(want))
	if err := json.Compact(&compact, []byte(got)); err != nil {
		return false
	}
	return bytes.Equal(compact.Bytes(), want)
}

func compareLen(r gjson.Result, n int) string {
	if !r.IsArray() {
		return "expected array, got " + describe(r)
	}
	if got := arrayLen(r); got != n {
		return fmt.Sprintf("expected length %d, got %d", n, got)
	}
	return ""
}

// arrayLen returns len(r.Array()) without a copy of each element. For invalid
// JSON, gjson reads the elements in another way than ForEach does, so arrayLen
// uses r.Array.
func arrayLen(r gjson.Result) int {
	if !gjson.Valid(r.Raw) {
		return len(r.Array())
	}
	n := 0
	r.ForEach(func(_, _ gjson.Result) bool {
		n++
		return true
	})
	return n
}

// jsonEqual reports whether 2 JSON values have the same structure and values.
// If not, jsonEqual also returns a failure message.
func jsonEqual(want, got []byte) (bool, string) {
	wantVal, err := decodeJSON(want)
	if err != nil {
		return false, fmt.Sprintf("cannot decode expected value: %v", err)
	}
	gotVal, err := decodeJSON(got)
	if err != nil {
		return false, fmt.Sprintf("cannot decode actual value: %v", err)
	}
	if equalValues(wantVal, gotVal) {
		return true, ""
	}
	wantPretty, _ := json.MarshalIndent(wantVal, "", "  ")
	gotPretty, _ := json.MarshalIndent(gotVal, "", "  ")
	return false, fmt.Sprintf("not equal\nexpected:\n%s\ngot:\n%s", wantPretty, gotPretty)
}

func equalValues(a, b any) bool {
	switch a := a.(type) {
	case map[string]any:
		b, ok := b.(map[string]any)
		return ok && equalObjects(a, b)
	case []any:
		b, ok := b.([]any)
		return ok && slices.EqualFunc(a, b, equalValues)
	case json.Number:
		b, ok := b.(json.Number)
		return ok && equalNumbers(a, b)
	default:
		// A string, a bool, or nil.
		return a == b
	}
}

func equalObjects(a, b map[string]any) bool {
	if len(a) != len(b) {
		return false
	}
	for k, av := range a {
		if bv, found := b[k]; !found || !equalValues(av, bv) {
			return false
		}
	}
	return true
}

// maxExactExponent is the largest exponent of a JSON number that equalNumbers
// compares by value. A larger exponent needs too much memory for an exact
// value.
const maxExactExponent = 1000

// equalNumbers reports whether 2 JSON numbers have the same exact value. If a
// number has an exponent above maxExactExponent, the 2 numbers are equal only
// if they have the same text.
func equalNumbers(a, b json.Number) bool {
	if a == b {
		return true
	}
	ra, okA := exactNumber(a.String())
	rb, okB := exactNumber(b.String())
	return okA && okB && ra.Cmp(rb) == 0
}

func exactNumber(text string) (*big.Rat, bool) {
	if i := strings.IndexAny(text, "eE"); i >= 0 {
		exp, err := strconv.Atoi(text[i+1:])
		if err != nil || exp > maxExactExponent || exp < -maxExactExponent {
			return nil, false
		}
	}
	return new(big.Rat).SetString(text)
}

// decodeJSON decodes each number as a [json.Number], so large integers lose no
// digits.
func decodeJSON(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return v, nil
}

func describe(r gjson.Result) string {
	switch r.Type {
	case gjson.String:
		return fmt.Sprintf("string %q", r.Str)
	case gjson.Number:
		return "number " + r.Raw
	case gjson.True, gjson.False:
		return "bool " + r.Raw
	case gjson.Null:
		return "null"
	case gjson.JSON:
		if r.IsArray() {
			return "array"
		}
		return "object"
	default:
		return r.Type.String()
	}
}

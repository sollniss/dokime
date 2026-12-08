package jsonq

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/tidwall/gjson"
)

// fastPathSeeds returns the seed inputs of [FuzzFastPaths].
// [TestFastPaths_AgreeWithFullComparison] also checks them.
func fastPathSeeds() []string {
	return []string{
		`{"a":1,"b":[1,2,3]}`, `{ "a" : 1 , "b" : [ 1, 2, 3 ] }`, `{"b":2,"a":1}`, `[]`, `[ ]`,
		`[1, 2.0, 3e0]`, `"x"`, `null`, `true`, `{"s":"<&>"}`, `{"n":12345678901234567890}`,
		`[[1],[2,[3]],{}]`, `{"a":{"b":{"c":[null,false]}}}`,
		// Invalid JSON, for which ForEach and Array of gjson count differently.
		`["00000000000`, `[1,`, `[1 2]`,
	}
}

// checkFastPath checks that the fast path of compareEqual reports equal texts
// only for values that jsonEqual also reports as equal.
func checkFastPath(t *testing.T, got string) {
	if !json.Valid([]byte(got)) {
		return
	}
	v, err := decodeJSON([]byte(got))
	if err != nil {
		return
	}
	want, err := json.Marshal(v)
	if err != nil {
		return
	}
	if sameJSONText(want, got) {
		if ok, msg := jsonEqual(want, []byte(got)); !ok {
			t.Errorf("fast path says equal, jsonEqual says %s: want %s, got %s", msg, want, got)
		}
	}
	var compact bytes.Buffer
	if json.Compact(&compact, []byte(got)) == nil && bytes.Equal(compact.Bytes(), want) && !sameJSONText(want, got) {
		t.Errorf("the fast path misses equal texts: want %s, got %s", want, got)
	}
}

// checkLen checks that compareLen counts the elements as r.Array does, also
// for invalid JSON.
func checkLen(t *testing.T, got string) {
	r := gjson.Parse(got)
	if !r.IsArray() {
		return
	}
	n := len(r.Array())
	if a := arrayLen(r); a != n {
		t.Errorf("arrayLen(%q) = %d, want %d as r.Array", got, a, n)
	}
	if msg := compareLen(r, n); msg != "" {
		t.Errorf("compareLen(%s, %d) = %q, want a pass", got, n, msg)
	}
	if msg := compareLen(r, n+1); msg == "" {
		t.Errorf("compareLen(%s, %d) passes, want a failure", got, n+1)
	}
}

func FuzzFastPaths(f *testing.F) {
	for _, s := range fastPathSeeds() {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, got string) {
		checkFastPath(t, got)
		checkLen(t, got)
	})
}

func TestFastPaths_AgreeWithFullComparison(t *testing.T) {
	for _, s := range fastPathSeeds() {
		checkFastPath(t, s)
		checkLen(t, s)
	}
}

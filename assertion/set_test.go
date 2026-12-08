package assertion_test

import (
	"strings"
	"testing"

	"github.com/sollniss/dokime/assertion"
	"github.com/sollniss/dokime/dokimetest"
)

// words is a set type of a test: the words of a text. Its assertions return
// the set.
type words struct {
	assertion.Set[*words, string]
}

func newWords(t *testing.T, text string) *words {
	fields := strings.Fields(text)
	w := &words{}
	w.Set = assertion.NewSet(assertion.SetConfig[*words, string]{
		Owner:   w,
		Chain:   assertion.NewChain(t, "Words"),
		Len:     len(fields),
		At:      func(i int) string { return fields[i] },
		Empty:   func() string { return "<none>" },
		Noun:    "word",
		Summary: func() string { return "\nwords: " + strings.Join(fields, ",") },
	})
	return w
}

func TestSet_AssertionsReturnOwner(t *testing.T) {
	w := newWords(t, "a b c")
	if got := w.Count(3).AtLeast(2).AtMost(3).Exists(); got != w {
		t.Error("an assertion must return the owner")
	}
	if w.Len() != 3 || w.First() != "a" || w.At(1) != "b" || w.Last() != "c" {
		t.Errorf("First = %q, At(1) = %q, Last = %q", w.First(), w.At(1), w.Last())
	}
	var all []string
	for i, v := range w.All() {
		all = append(all, strings.Repeat(v, i+1))
	}
	if got := strings.Join(all, ","); got != "a,bb,ccc" {
		t.Errorf("All = %s", got)
	}
	newWords(t, "").None()
}

func TestSet_FailureMessages(t *testing.T) {
	for name, tc := range map[string]struct {
		assert func(w *words)
		want   string
	}{
		"Count":   {func(w *words) { w.Count(2) }, "Words: Count(2): assert: expected 2 word(s), got 3"},
		"AtLeast": {func(w *words) { w.AtLeast(4) }, "Words: AtLeast(4): assert: expected at least 4 word(s), got 3"},
		"AtMost":  {func(w *words) { w.AtMost(1) }, "Words: AtMost(1): assert: expected at most 1 word(s), got 3"},
		"None":    {func(w *words) { w.None() }, "Words: None(): assert: expected no word, got 3"},
		"At":      {func(w *words) { w.At(5) }, "Words: At(5): assert: no word at index 5: the set has 3 word(s)"},
	} {
		t.Run(name, func(t *testing.T) {
			failed, out := dokimetest.FailedOutput(func(t *testing.T) { tc.assert(newWords(t, "a b c")) })
			if !failed || !strings.Contains(out, tc.want) {
				t.Errorf("want %q in the output:\n%s", tc.want, out)
			}
			// The summary of the set is in each failure message.
			if !strings.Contains(out, "words: a,b,c") {
				t.Errorf("want the summary in the output:\n%s", out)
			}
		})
	}
}

func TestSet_AtWithoutValueFailsAndReturnsEmptyValue(t *testing.T) {
	var got, last string
	reached := false
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		w := newWords(t, "")
		got = w.At(0)
		// The test continues. The later assertions on the set do nothing.
		last = w.Count(7).Last()
		reached = true
	})
	if !failed || !reached {
		t.Errorf("failed = %v, reached = %v, want a failure that does not stop the test", failed, reached)
	}
	if got != "<none>" || last != "<none>" {
		t.Errorf("At = %q, Last = %q, want the empty value", got, last)
	}
	if n := strings.Count(out, "assert:"); n != 1 {
		t.Errorf("want 1 failure, got %d:\n%s", n, out)
	}
}

func TestSet_ErrorFailsEachAssertion(t *testing.T) {
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		set := assertion.NewSet(assertion.SetConfig[int, string]{
			Chain: assertion.NewChain(t, "Query"),
			Noun:  "value",
			Err:   errBadQuery,
		})
		set.Exists()
	})
	if !failed || !strings.Contains(out, "Query: Exists(): decode: the query is not valid") {
		t.Errorf("want the error of the set in the output:\n%s", out)
	}
}

type queryError struct{}

func (queryError) Error() string { return "the query is not valid" }

var errBadQuery = queryError{}

func TestMatchSet_GroupsOfEachMatch(t *testing.T) {
	type owner struct{}
	o := &owner{}
	m := assertion.NewMatchSet(o, assertion.NewChain(t, "Body"), []byte("a=1 b=22"), `(\w)=(\d+)`)
	if got := m.Count(2); got != o {
		t.Error("an assertion must return the owner")
	}
	if first := m.First(); first.String() != "a=1" || first.Group(1) != "a" || first.Group(2) != "1" {
		t.Errorf("First = %q", first)
	}
	if got := m.Last().Group(2); got != "22" {
		t.Errorf("Last().Group(2) = %q", got)
	}
	if got := m.First().Group(9); got != "" {
		t.Errorf("a group that the expression does not have = %q, want an empty text", got)
	}
}

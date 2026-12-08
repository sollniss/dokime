// This file contains the assertions on a number of values that every set
// type shares.

package assertion

import (
	"fmt"
	"iter"
	"regexp"
)

// Set has the assertions on the number of values of a set, and the access to
// its values. A set type embeds Set, so each set type has the same methods.
//
// Self is the type that the assertions return, so the chain of calls
// continues. For a set of calls, Self is the set. For a query on a response,
// Self is the response. E is the type of 1 value.
//
// After an assertion on the chain of the set fails, the later assertions do
// nothing.
type Set[Self, E any] struct {
	cfg SetConfig[Self, E]
}

// SetConfig holds the values of a [Set].
type SetConfig[Self, E any] struct {
	// Owner is the value that the assertions return.
	Owner Self
	// Chain is the failure chain of the assertions.
	Chain *Chain
	// Len is the number of values.
	Len int
	// At returns the value at an index from 0 to Len-1.
	At func(i int) E
	// Empty returns the value that [Set.At] returns for an index without a
	// value. It can be nil. Then that value is the zero value of E.
	Empty func() E
	// Noun names 1 value in failure messages, for example "attachment".
	Noun string
	// Summary returns more text for a failure message. It can be nil. The
	// text starts with "\n".
	Summary func() string
	// Err is an error of the set. With it, each assertion fails. It is usually
	// nil.
	Err error
	// Unattributed is the number of values that can belong to the set, but
	// that the set cannot attribute. If they can change the result, Count,
	// AtMost, and None fail also when the set alone passes. Summary must
	// explain them. It is usually 0.
	Unattributed int
}

// NewSet returns a set with the configuration.
func NewSet[Self, E any](cfg SetConfig[Self, E]) Set[Self, E] {
	return Set[Self, E]{cfg: cfg}
}

// Len returns the number of values. It checks nothing.
func (s *Set[Self, E]) Len() int { return s.cfg.Len }

// Count checks that the set has exactly n values.
func (s *Set[Self, E]) Count(n int) Self {
	s.cfg.Chain.t.Helper()
	if s.cfg.Err == nil && s.cfg.Len == n && s.cfg.Unattributed == 0 {
		return s.cfg.Owner
	}
	step := fmt.Sprintf("Count(%d)", n)
	if !s.usable(step) {
		return s.cfg.Owner
	}
	switch {
	case s.cfg.Len != n:
		s.cfg.Chain.Derive(step).Failf("assert", "expected %d %s(s), got %d%s",
			n, s.cfg.Noun, s.cfg.Len, s.summary())
	case s.cfg.Unattributed > 0:
		s.failUnattributed(step, fmt.Sprintf("expected %d %s(s), got %d", n, s.cfg.Noun, s.cfg.Len))
	}
	return s.cfg.Owner
}

// AtLeast checks that the set has n or more values.
func (s *Set[Self, E]) AtLeast(n int) Self {
	s.cfg.Chain.t.Helper()
	if s.cfg.Err == nil && s.cfg.Len >= n {
		return s.cfg.Owner
	}
	step := fmt.Sprintf("AtLeast(%d)", n)
	if s.usable(step) && s.cfg.Len < n {
		s.cfg.Chain.Derive(step).Failf("assert", "expected at least %d %s(s), got %d%s",
			n, s.cfg.Noun, s.cfg.Len, s.summary())
	}
	return s.cfg.Owner
}

// AtMost checks that the set has n or fewer values.
func (s *Set[Self, E]) AtMost(n int) Self {
	s.cfg.Chain.t.Helper()
	if s.cfg.Err == nil && s.cfg.Unattributed == 0 && s.cfg.Len <= n {
		return s.cfg.Owner
	}
	step := fmt.Sprintf("AtMost(%d)", n)
	if !s.usable(step) {
		return s.cfg.Owner
	}
	switch {
	case s.cfg.Len > n:
		s.cfg.Chain.Derive(step).Failf("assert", "expected at most %d %s(s), got %d%s",
			n, s.cfg.Noun, s.cfg.Len, s.summary())
	case s.cfg.Len+s.cfg.Unattributed > n:
		s.failUnattributed(step, fmt.Sprintf("expected at most %d %s(s), got %d", n, s.cfg.Noun, s.cfg.Len))
	}
	return s.cfg.Owner
}

// None checks that the set has no value.
func (s *Set[Self, E]) None() Self {
	s.cfg.Chain.t.Helper()
	if !s.usable("None()") {
		return s.cfg.Owner
	}
	switch {
	case s.cfg.Len != 0:
		s.cfg.Chain.Derive("None()").Failf("assert", "expected no %s, got %d%s",
			s.cfg.Noun, s.cfg.Len, s.summary())
	case s.cfg.Unattributed > 0:
		s.failUnattributed("None()", "expected no "+s.cfg.Noun+", got 0")
	}
	return s.cfg.Owner
}

// Exists checks that the set has 1 or more values.
func (s *Set[Self, E]) Exists() Self {
	s.cfg.Chain.t.Helper()
	if s.usable("Exists()") && s.cfg.Len == 0 {
		s.cfg.Chain.Derive("Exists()").Failf("assert", "expected a %s, got none%s",
			s.cfg.Noun, s.summary())
	}
	return s.cfg.Owner
}

// At returns the value at index i. The first value has the index 0. If the
// set has no value at the index, At fails the test and returns an empty
// value. The later assertions on the set and on that value then do nothing.
func (s *Set[Self, E]) At(i int) E {
	s.cfg.Chain.t.Helper()
	if i >= 0 && i < s.cfg.Len && s.cfg.Err == nil {
		return s.cfg.At(i)
	}
	return s.at(fmt.Sprintf("At(%d)", i), i)
}

// First returns the first value, as [Set.At] does for the index 0.
func (s *Set[Self, E]) First() E {
	s.cfg.Chain.t.Helper()
	return s.at("First()", 0)
}

// Last returns the last value, as [Set.At] does for the last index.
func (s *Set[Self, E]) Last() E {
	s.cfg.Chain.t.Helper()
	return s.at("Last()", s.cfg.Len-1)
}

// All returns an iterator over the values and their index. It checks nothing.
func (s *Set[Self, E]) All() iter.Seq2[int, E] {
	return func(yield func(int, E) bool) {
		for i := range s.cfg.Len {
			if !yield(i, s.cfg.At(i)) {
				return
			}
		}
	}
}

// usable reports whether the assertion with the step name continues. If the
// set has an error, usable fails the step.
func (s *Set[Self, E]) usable(step string) bool {
	s.cfg.Chain.t.Helper()
	if s.cfg.Chain.Failed() {
		return false
	}
	if s.cfg.Err != nil {
		s.cfg.Chain.Derive(step).Failf("decode", "%s", s.cfg.Err.Error())
		return false
	}
	return true
}

func (s *Set[Self, E]) summary() string {
	if s.cfg.Summary == nil {
		return ""
	}
	return s.cfg.Summary()
}

func (s *Set[Self, E]) empty() E {
	if s.cfg.Empty == nil {
		var zero E
		return zero
	}
	return s.cfg.Empty()
}

// failUnattributed fails an assertion that passed only on the attributed
// values.
func (s *Set[Self, E]) failUnattributed(step, result string) {
	s.cfg.Chain.t.Helper()
	s.cfg.Chain.Derive(step).Failf("assert", "%s, but %d more %s(s) can belong to the set%s",
		result, s.cfg.Unattributed, s.cfg.Noun, s.summary())
}

func (s *Set[Self, E]) at(step string, i int) E {
	s.cfg.Chain.t.Helper()
	if i >= 0 && i < s.cfg.Len && s.cfg.Err == nil {
		return s.cfg.At(i)
	}
	if s.usable(step) {
		s.cfg.Chain.Derive(step).Failf("assert", "no %s at index %d: the set has %d %s(s)%s",
			s.cfg.Noun, i, s.cfg.Len, s.cfg.Noun, s.summary())
	}
	return s.empty()
}

// MatchSet is the set of the matches of a regular expression in a text. The
// Match method of a response or of a part of a message returns it:
//
//	resp.Match(`id=\d+`).Count(2)
//	token := resp.Match(`token=(\w+)`).First().Group(1)
//
// The assertions return Self, so the chain of calls continues.
type MatchSet[Self any] struct {
	Set[Self, Submatch]
}

// NewMatchSet returns the matches of the regular expression expr in body. A
// protocol package calls it in its Match method. chain is the failure chain of
// the owner. If the expression is not valid, NewMatchSet panics.
func NewMatchSet[Self any](owner Self, chain *Chain, body []byte, expr string) *MatchSet[Self] {
	matches := regexp.MustCompile(expr).FindAllSubmatch(body, -1)
	return &MatchSet[Self]{Set: NewSet(SetConfig[Self, Submatch]{
		Owner: owner,
		Chain: chain.DeriveCall("Match", expr),
		Len:   len(matches),
		At: func(i int) Submatch {
			out := make(Submatch, len(matches[i]))
			for j, g := range matches[i] {
				out[j] = string(g)
			}
			return out
		},
		Noun: "match",
	})}
}

// Submatch is 1 match of a regular expression: the text of the match, and
// then the text of each group.
type Submatch []string

// String returns the text of the match, or "" for an empty Submatch.
func (m Submatch) String() string { return m.Group(0) }

// Group returns the text of the group with the number n. The group 0 is the
// complete match. If the match has no such group, Group returns "".
func (m Submatch) Group(n int) string {
	if n < 0 || n >= len(m) {
		return ""
	}
	return m[n]
}

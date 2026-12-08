package dokime

import (
	"slices"
	"strconv"
	"testing"
)

func TestCallsSince_ReturnsCallsAfterMark(t *testing.T) {
	t.Run("append does not write into log", func(t *testing.T) {
		st := &upstreamState{calls: make([]*Call, 0, 8)}
		st.record(&Call{Op: "a"})
		st.record(&Call{Op: "b"})

		view := st.callsSince(0)
		_ = append(view, &Call{Op: "x"})
		st.record(&Call{Op: "c"})
		if got := st.calls[2].Op; got != "c" {
			t.Errorf("the log holds %q at index 2, want %q", got, "c")
		}
		if len(view) != 2 {
			t.Errorf("the view has %d calls, want the 2 calls of its time", len(view))
		}
	})
	t.Run("mark after end gives nil", func(t *testing.T) {
		st := &upstreamState{}
		st.record(&Call{Op: "a"})
		if got := st.callsSince(5); got != nil {
			t.Errorf("a mark after the end must give nil, got %v", got)
		}
	})
}

// evenMatcher matches the calls where Op % 2 is 0 and counts its calls.
type evenMatcher struct{ calls int }

func (m *evenMatcher) MatchCall(c *Call) bool {
	m.calls++
	n, _ := strconv.Atoi(c.Op)
	return n%2 == 0
}

func (m *evenMatcher) String() string { return "even" }

func TestNewCallSetOf_HoldsMatchingCallsInOrder(t *testing.T) {
	const n = 300 // more calls than the bit set on the stack holds
	calls := make([]*Call, n)
	for i := range calls {
		up := "a"
		if i%3 == 0 {
			up = "b"
		}
		calls[i] = &Call{Op: strconv.Itoa(i), Upstream: up}
	}
	s := &Core{t: sessionT{T: t}}
	source := func() []*Call { return calls }

	m := &evenMatcher{}
	set := newCallSetOf(s, "egress", "", m, source)
	if m.calls != n {
		t.Errorf("the matcher ran %d times, want %d", m.calls, n)
	}
	var want []*Call
	for i, c := range calls {
		if i%2 == 0 {
			want = append(want, c)
		}
	}
	if !slices.Equal(set.calls, want) || cap(set.calls) != len(want) {
		t.Errorf(
			"got %d calls with capacity %d, want the %d even calls in order",
			len(set.calls),
			cap(set.calls),
			len(want),
		)
	}

	scoped := newCallSetOf(s, "b", "b", &evenMatcher{}, source)
	for _, c := range scoped.calls {
		if c.Upstream != "b" {
			t.Fatalf("the scope filter let through a call of %q", c.Upstream)
		}
	}
	if len(scoped.calls) != 50 {
		t.Errorf("got %d calls of upstream b, want 50", len(scoped.calls))
	}

	if none := newCallSetOf(s, "x", "x", &evenMatcher{}, source); none.calls != nil {
		t.Errorf("a set without matches holds %v, want nil", none.calls)
	}
}

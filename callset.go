// This file contains the matchers that select calls, and the assertions on
// calls for every protocol. Each upstream has its own pattern language. The
// package comment gives the reasons. The typed view of an adapter wraps a
// CallSet.

package dokime

import (
	"fmt"
	"strings"

	"github.com/sollniss/dokime/assertion"
)

// CallsMatching returns the calls of all upstreams of the session since the
// start of the session that m selects. A sub-session sees only its own calls
// and the calls of its sub-sessions. Sibling sub-sessions do not see the calls
// of each other, also if they run in parallel. The parent sees all calls. The
// label names the source of the calls in failure messages, for example
// "egress". A protocol package uses CallsMatching for an assertion on the calls
// of every upstream.
func (s *Core) CallsMatching(label string, m CallMatcher) *CallSet {
	s.t.Helper()
	source := func() []*Call { return s.upstreams.callsSince(s.egressMark) }
	return newCallSetOf(s, label, "", m, source)
}

// CallMatcher selects calls. Usually an adapter registers a parser for its own
// pattern language with [WithMatcher], so [UpstreamHandle.Calls] can use
// patterns in that language.
type CallMatcher interface {
	// MatchCall reports whether c is a call that the matcher selects.
	MatchCall(c *Call) bool
	// String renders the matcher for failure messages, if possible as the
	// pattern that the parser read.
	String() string
}

// MatcherFunc creates a [CallMatcher] from a function. Failure messages show
// the first argument as the matcher.
func MatcherFunc(desc string, fn func(*Call) bool) CallMatcher {
	return matcherFunc{desc: desc, fn: fn}
}

// CallSet is the set of calls that match a pattern. [UpstreamHandle.Calls]
// and the same methods of the adapters return a CallSet.
//
// The set is a snapshot. To see the calls that the application sends later,
// create a new set.
//
// The [assertion.Chain] of the set controls the assertions. After an
// assertion on this set fails, later assertions on the same set do nothing.
//
// The embedded [assertion.Set] has the assertions on the number of calls, for
// example Count and None. It also has the access to the calls, for example At
// and Last.
type CallSet struct {
	assertion.Set[*CallSet, *Call]

	s       *Core
	label   string // the source of the calls in failure messages
	scope   string // the upstream name, or "" for all upstreams
	matcher CallMatcher
	calls   []*Call
	chain   *assertion.Chain
	// source returns the calls that the set selected from, for the list in a
	// failure message.
	source func() []*Call
	// store is the store for a set of statements, or the zero key for a
	// set of outbound calls.
	store storeKey
	// session returns the calls of the session for a set of a span, or is
	// nil. A failure message then counts the calls without a span.
	session func() []*Call
	// unattributed is the number of calls without a span that match and that
	// ran while the span of the set ran. It is 0 for a set that is not of a
	// span.
	unattributed int
	// spanLabel is the label of the span of the set, or "".
	spanLabel string
}

// newCallSet creates a snapshot of the calls of the session that m selects.
// If scope is not empty, the set contains only the calls of the upstream with
// that name.
func newCallSet(s *Core, scope string, m CallMatcher) *CallSet {
	s.t.Helper()
	label := scope
	if label == "" {
		label = "egress"
	}
	source := func() []*Call { return s.upstreams.callsSince(s.egressMark) }
	return newCallSetOf(s, label, scope, m, source)
}

// newCallSetOf creates a snapshot of the calls from source that m selects.
func newCallSetOf(s *Core, label, scope string, m CallMatcher, source func() []*Call) *CallSet {
	s.t.Helper()

	// The bit set lets each matcher run once for each call. The second pass
	// then allocates the set with its exact size. For up to 256 calls, the bit
	// set needs no allocation.
	src := source()
	var small [4]uint64
	bits := small[:]
	if words := (len(src) + 63) / 64; words > len(small) {
		bits = make([]uint64, words)
	}
	count := 0
	for i, c := range src {
		// The filter uses the upstream name of the call, not the address. The
		// set thus also contains a call that a rule answered for this upstream.
		if !c.visibleTo(s) || (scope != "" && c.Upstream != scope) {
			continue
		}
		if !m.MatchCall(c) {
			continue
		}
		bits[i/64] |= 1 << (i % 64)
		count++
	}
	var matched []*Call
	if count > 0 {
		matched = make([]*Call, 0, count)
		for i, c := range src {
			if bits[i/64]&(1<<(i%64)) != 0 {
				matched = append(matched, c)
			}
		}
	}

	cs := &CallSet{s: s, label: label, scope: scope, matcher: m, calls: matched, source: source}
	// The chain gets the detail of the last call that matches, so a failed
	// count assertion also shows that call.
	cs.chain = assertion.NewNamedChain(s.t, (*callSetNamer)(cs))
	if len(matched) > 0 {
		if d, ok := matched[len(matched)-1].Exchange.(CallDetail); ok {
			cs.chain = cs.chain.WithDetail(d)
		}
	}
	cs.Set = ViewSet(cs, cs, func(_ int, c *Call) *Call { return c }, func() *Call { return &Call{} })
	return cs
}

// Chain returns the failure chain that the assertions of this set share. The
// typed view of an adapter uses it for its own assertions.
func (c *CallSet) Chain() *assertion.Chain { return c.chain }

// Reporter returns the test handle that also works in a worker.
func (c *CallSet) Reporter() Reporter { return c.s.Reporter() }

// Err returns the transport error of the call at index i of the calls that
// matched. If that call did not fail in the transport, Err returns nil. Use Err
// to check the result of an
// [github.com/sollniss/dokime/httpenv.EgressRule.ReturnError] rule, which has
// no response.
func (c *CallSet) Err(i int) error {
	c.s.t.Helper()
	return c.At(i).Err
}

// chainName returns the name of the chain of the set, for example
// "egress.Calls(POST /v1/charges)".
func (c *CallSet) chainName() string {
	return c.label + ".Calls(" + c.matcher.String() + ")"
}

// callSetNamer gives a [CallSet] the method of [assertion.Namer]. The method
// does not become part of the API of CallSet.
type callSetNamer CallSet

func (n *callSetNamer) ChainName() string { return (*CallSet)(n).chainName() }

func (c *CallSet) noun() string {
	if c.store != (storeKey{}) {
		return "statement"
	}
	return "outbound call"
}

// summary lists the calls of the source of the set, so a failed assertion also
// shows what the application sent. The result always starts with "\n".
func (c *CallSet) summary() string {
	c.s.t.Helper()
	if c.unattributed > 0 {
		return c.listCalls() + c.unattributedNote()
	}
	return c.listCalls() + c.unspannedHint()
}

// listCalls lists the calls of the source of the set. The result starts with
// "\n".
func (c *CallSet) listCalls() string {
	var all []*Call
	for _, call := range c.source() {
		if call.store == c.store && call.visibleTo(c.s) {
			all = append(all, call)
		}
	}
	if len(all) == 0 {
		return "\nno " + c.noun() + "s were recorded"
	}
	var sb strings.Builder
	sb.WriteString("\nrecorded ")
	sb.WriteString(c.noun())
	sb.WriteString("s:")
	for _, call := range all {
		sb.WriteString("\n  ")
		sb.WriteString(call.describe())
		if call.Err != nil {
			sb.WriteString(" -> error: ")
			sb.WriteString(call.Err.Error())
		}
	}
	return sb.String()
}

// unattributedNote explains the calls without a span in a set of a span. The
// result is "" or starts with "\n".
func (c *CallSet) unattributedNote() string {
	if c.unattributed == 0 {
		return ""
	}
	return fmt.Sprintf("\nhint: %d matching %s(s) without a span ran during %s. "+
		"The application probably does not give the context of the request to the call, "+
		"so dokime cannot tell whether they belong to the request. "+
		"Give the context to the call, or check the calls of the session.",
		c.unattributed, c.noun(), c.spanLabel)
}

// unspannedHint returns a line about the calls of the session that match but
// have no span, for a set of a span. Such calls usually come from an
// application that does not give the context of the request to its client or
// its database. The result is "" or starts with "\n".
func (c *CallSet) unspannedHint() string {
	if c.session == nil {
		return ""
	}
	n := 0
	for _, call := range c.session() {
		if call.span == "" && call.store == c.store && call.visibleTo(c.s) && c.matcher.MatchCall(call) {
			n++
		}
	}
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("\nhint: %d matching %s(s) of the session have no span. "+
		"The application probably does not give the context of the request to the call.", n, c.noun())
}

// ViewSet returns the [assertion.Set] for a typed view of the call set c. A
// protocol package embeds the result in its own set type, with that type as
// Self. at returns the call at index i as the value type E of the view. empty
// returns the value for an index without a call. The view shares the failure
// chain of c.
func ViewSet[Self, E any](c *CallSet, owner Self, at func(i int, call *Call) E, empty func() E) assertion.Set[Self, E] {
	return assertion.NewSet(assertion.SetConfig[Self, E]{
		Owner:   owner,
		Chain:   c.chain,
		Len:     len(c.calls),
		At:      func(i int) E { return at(i, c.calls[i]) },
		Empty:   empty,
		Noun:    "matching " + c.noun(),
		Summary: c.summary,

		Unattributed: c.unattributed,
	})
}

type matcherFunc struct {
	desc string
	fn   func(*Call) bool
}

func (m matcherFunc) MatchCall(c *Call) bool { return m.fn(c) }
func (m matcherFunc) String() string         { return m.desc }

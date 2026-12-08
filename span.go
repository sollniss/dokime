// This file contains Span. Each span has an ID. The context of the work holds
// the ID. A recorder tags each outbound call with the ID from
// the context of the call, so the calls of 2 concurrent spans do not mix.

package dokime

import (
	"iter"
	"runtime/trace"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/sollniss/dokime/internal/engine"
)

// StartSpan creates the span of 1 unit of work of the application: a request,
// a message, or an invocation. The span gets a new ID in the session tree.
// kind, op, and target form the label of the span in failure messages, for
// example "Request(POST /checkout)" or "Consume(orders.created)". op can be
// "". Put the span into the context of the work with
// [github.com/sollniss/dokime/ext.RequestContext].
func (s *Core) StartSpan(kind, op, target string) *Span {
	return newSpan(s, kind, op, target)
}

// Span is 1 unit of work of the application that the session sees: an inbound
// request, a message, or an invocation. Its assertions see only the outbound
// calls that the application sent for this work.
//
// If the application sent a call with a context that descends from the
// context of the work, the call belongs to the span. The session also records
// a call with another context, but the call has no span.
type Span struct {
	sess *Core
	id   string
	// kind, method, and target build the label for failure messages. The span
	// joins them only for a message, so a send that passes builds no label.
	kind, method, target string
	// start is the number of recorded calls of the session tree when the
	// span started. end is that number plus 1 when the span ended, or 0
	// while the span runs. The calls between them ran during the span.
	start int
	end   atomic.Int64
	// ended is true after the first call of [Span.End].
	ended atomic.Bool
}

// newSpan creates a span of the session s. The span ID is unique in the
// session tree of s. The IDs count from 1 for each top-level test, so the span
// header of a request has the same bytes on each run.
func newSpan(s *Core, kind, op, target string) *Span {
	sp := &Span{sess: s, id: engine.NextSpanID(&s.coreState), kind: kind, method: op, target: target}
	if s.upstreams != nil {
		sp.start = s.upstreams.callMark()
	}
	if trace.IsEnabled() {
		engine.StartSpanTask(&s.coreState, sp.id, traceSpan+kind, traceLogSpan, sp.label())
	}
	if len(s.observers) > 0 {
		s.observeSpan(sp, false)
	}
	return sp
}

// End ends the task of the span in the execution trace. A protocol package
// calls End when the work of the span ends. If the package does not call End,
// the end of the session ends the task. Only the first call has an effect.
//
// End also ends the time of the span. The assertions of the span count the
// calls without a span that ran in this time, see [Span.CallsMatching]. The calls of the
// span stay in the session. The assertions of the span still work.
func (sp *Span) End() {
	if sp.sess.upstreams != nil {
		sp.end.CompareAndSwap(0, int64(sp.sess.upstreams.callMark())+1)
	}
	engine.EndSpanTask(&sp.sess.coreState, sp.id)
	if len(sp.sess.observers) > 0 && sp.ended.CompareAndSwap(false, true) {
		sp.sess.observeSpan(sp, true)
	}
}

// EndStatus logs the status of the result of the span in the execution trace,
// for example "409 Conflict" or "NotFound". Then it ends the task of the span,
// as [Span.End] does. If no trace runs, EndStatus only calls End.
func (sp *Span) EndStatus(status string) {
	if trace.IsEnabled() {
		engine.SpanTaskLog(&sp.sess.coreState, sp.id, traceLogStatus, status)
	}
	sp.End()
}

// TraceExchange logs text in the execution trace as the request and the
// response of the span. The text can have the method, the path, the headers,
// and the bodies. A protocol package calls TraceExchange before it ends the
// span.
//
// TraceExchange cuts a text longer than 8192 bytes. Cut long bodies, so that
// the request and the response both fit. If no trace runs, TraceExchange does
// nothing. Check [runtime/trace.IsEnabled] before you build the text, so that
// the text has no cost without a trace.
func (sp *Span) TraceExchange(text string) {
	if trace.IsEnabled() {
		engine.SpanTaskLog(&sp.sess.coreState, sp.id, traceLogExchange, cutTraceValue(text, maxTraceExchange))
	}
}

// ID returns the ID of the span. The ID is unique in the session tree of 1
// top-level test.
func (sp *Span) ID() string { return sp.id }

// Recorded returns an iterator over the calls of every protocol that the
// application sent for this span, in the order of the calls. The calls have
// no statements of stores. To count or index the calls, collect them with
// [slices.Collect].
func (sp *Span) Recorded() iter.Seq[*Call] { return slices.Values(sp.recorded()) }

// CallsMatching returns the calls of this span that m selects, for every
// protocol and every store.
//
// The set also counts some calls without a span: the calls that match and
// that ran during the span. If the span has no call of the same store, or no
// outbound call, the set counts them. Such calls probably belong to the span,
// but the application did not give them the context of the work. If they can
// change the result, Count, AtMost, and None fail.
func (sp *Span) CallsMatching(m CallMatcher) *CallSet {
	sp.sess.t.Helper()
	cs := newCallSetOf(sp.sess, sp.label(), "", m, sp.recordedWithStores)
	cs.session = func() []*Call {
		if sp.sess.upstreams == nil {
			return nil
		}
		return sp.sess.upstreams.callsSince(sp.sess.egressMark)
	}
	cs.unattributed = sp.unattributed(m)
	if cs.unattributed > 0 {
		cs.spanLabel = sp.label()
		cs.Set = ViewSet(cs, cs, func(_ int, c *Call) *Call { return c }, func() *Call { return &Call{} })
	}
	return cs
}

func (sp *Span) label() string {
	if sp.method == "" {
		return sp.kind + "(" + sp.target + ")"
	}
	return sp.kind + "(" + sp.method + " " + sp.target + ")"
}

// endError logs err in the execution trace, if err is not nil. Then it ends
// the task of the span.
func (sp *Span) endError(err error) {
	if err != nil && trace.IsEnabled() {
		engine.SpanTaskLog(&sp.sess.coreState, sp.id, traceLogError, cutTraceValue(err.Error(), maxTraceText))
	}
	sp.End()
}

// recorded returns the calls of the span without the statements of stores.
func (sp *Span) recorded() []*Call {
	if sp.sess.upstreams == nil {
		return nil
	}
	return sp.sess.upstreams.callsOfSpan(sp.id, false)
}

func (sp *Span) recordedWithStores() []*Call {
	if sp.sess.upstreams == nil {
		return nil
	}
	return sp.sess.upstreams.callsOfSpan(sp.id, true)
}

// unattributed counts the calls that match m, have no span, and ran while the
// span ran. It counts such a call only if the span has no call
// of the same store, or no outbound call for an outbound call. Then the
// application probably does not give the context of the work to that kind of
// call. An application that gives the context to some calls sends the other
// calls without it on purpose.
func (sp *Span) unattributed(m CallMatcher) int {
	if sp.sess.upstreams == nil {
		return 0
	}
	window := sp.sess.upstreams.callsBetween(sp.start, int(sp.end.Load())-1)
	if len(window) == 0 {
		return 0
	}
	spanned := map[storeKey]bool{}
	for _, c := range sp.recordedWithStores() {
		spanned[c.store] = true
	}
	n := 0
	for _, c := range window {
		if c.span == "" && !spanned[c.store] && c.visibleTo(sp.sess) && m.MatchCall(c) {
			n++
		}
	}
	return n
}

// describeCalls renders the calls of the span for a failure message. The
// result does not end with "\n".
func (sp *Span) describeCalls() string {
	calls := sp.recorded()
	if len(calls) == 0 {
		return "calls:    (none)"
	}
	var sb strings.Builder
	for i, call := range calls {
		if i == 0 {
			sb.WriteString("calls:    ")
		} else {
			sb.WriteString("\n          ")
		}
		sb.WriteString(call.describe())
		if call.Err != nil {
			sb.WriteString(" -> error: ")
			sb.WriteString(call.Err.Error())
		}
	}
	return sb.String()
}

func (*Span) sealedSpanSource() {}

// SpanSource is the part of a span that every protocol shares. An adapter
// takes a SpanSource, so a test can give it the span of any protocol. Only
// [Span], [Invocation], and the types that embed their pointers implement
// SpanSource.
type SpanSource interface {
	// ID returns the ID of the span. The ID is unique in the session tree of 1
	// top-level test.
	ID() string
	// Recorded returns an iterator over the calls of every protocol that the
	// application sent for this span, in the order of the calls.
	Recorded() iter.Seq[*Call]
	// CallsMatching returns the calls of this span that m selects, for every
	// protocol.
	CallsMatching(m CallMatcher) *CallSet

	sealedSpanSource()
}

// The types that implement [SpanSource].
var (
	_ SpanSource = (*Span)(nil)
	_ SpanSource = (*Invocation)(nil)
)

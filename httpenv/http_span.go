// This file contains the HTTP views of the spans of the core.

package httpenv

import (
	"github.com/sollniss/dokime"
)

// SpanOf is the view of a [dokime.Span] for its HTTP calls. R is the response
// type of the calls.
type SpanOf[R ResponseMixin] struct {
	*dokime.Span

	t dokime.TestingT
}

// Calls returns the HTTP calls of this span that match the pattern. The
// pattern has the form of [EgressOf.Calls]. If the pattern is invalid, Calls
// panics.
func (sp *SpanOf[R]) Calls(pattern string) *HTTPCallSetOf[R] {
	sp.t.Helper()
	m, err := parseHTTPPattern(pattern)
	if err != nil {
		panic(err.Error())
	}
	return newHTTPCallSet[R](sp.CallsMatching(m))
}

// InvocationOf is the view of a [dokime.Invocation] for its HTTP calls. R is
// the response type of the calls.
type InvocationOf[R ResponseMixin] struct {
	*dokime.Invocation

	t dokime.TestingT
}

// Calls returns the HTTP calls of the invocation that match the pattern, as
// [SpanOf.Calls] does.
func (inv *InvocationOf[R]) Calls(pattern string) *HTTPCallSetOf[R] {
	inv.t.Helper()
	return inv.Span().Calls(pattern)
}

// OK is [dokime.Invocation.OK]. It returns the view.
func (inv *InvocationOf[R]) OK() *InvocationOf[R] {
	inv.t.Helper()
	inv.Invocation.OK()
	return inv
}

// ErrorIs is [dokime.Invocation.ErrorIs]. It returns the view.
func (inv *InvocationOf[R]) ErrorIs(target error) *InvocationOf[R] {
	inv.t.Helper()
	inv.Invocation.ErrorIs(target)
	return inv
}

// Span returns the span of the invocation with the response type R.
func (inv *InvocationOf[R]) Span() *SpanOf[R] {
	return &SpanOf[R]{Span: inv.Invocation.Span(), t: inv.t}
}

// SpanCalls returns the HTTP calls of any span that match the pattern, with
// the response type [*DefaultResponse]. The span can come from any protocol.
// The pattern has the form of [EgressOf.Calls]. If the pattern is invalid,
// SpanCalls panics.
func SpanCalls(sp dokime.SpanSource, pattern string) *HTTPCallSet {
	m, err := parseHTTPPattern(pattern)
	if err != nil {
		panic(err.Error())
	}
	return newHTTPCallSet[*DefaultResponse](sp.CallsMatching(m))
}

// This file contains Await and Never, the waits for the outbound calls that
// the application sends in the background.

package httpenv

import (
	"fmt"
	"strings"
	"time"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/ext"
)

// Await waits until a call to this upstream matches the pattern and returns
// the newest such call. Use it for a call that the application sends in the
// background. If no call matches before the timeout of
// [dokime.Core.Eventually], Await fails the test with the recorded calls and
// stops it. The patterns are the same as for [EgressOf.On].
//
// A call that failed in the transport has no response, so Await fails the
// test for it. For such a call, and to wait for more calls, use
// [HTTPUpstreamOf.AwaitAtLeast].
func (u *HTTPUpstreamOf[R]) Await(pattern string, opts ...dokime.EventuallyOption) R {
	u.s.Reporter().Helper()
	return awaitCalls(u.s, pattern, 1, u.Calls, opts).Last()
}

// AwaitAtLeast waits until n or more calls to this upstream match the pattern
// and returns these calls, as [HTTPUpstreamOf.Calls] does. Use it to wait for
// a retry, or for a call that failed in the transport:
//
//	calls := up.AwaitAtLeast("POST /hook", 2).Count(2)
//	calls.Last().Status(http.StatusOK)
func (u *HTTPUpstreamOf[R]) AwaitAtLeast(pattern string, n int, opts ...dokime.EventuallyOption) *HTTPCallSetOf[R] {
	u.s.Reporter().Helper()
	return awaitCalls(u.s, pattern, n, u.Calls, opts)
}

// Await waits until a call to any host matches the pattern, as
// [HTTPUpstreamOf.Await] does for 1 upstream.
func (e *EgressOf[R]) Await(pattern string, opts ...dokime.EventuallyOption) R {
	e.s.Reporter().Helper()
	return awaitCalls(e.s, pattern, 1, e.Calls, opts).Last()
}

// AwaitAtLeast waits until n or more calls to any host match the pattern, as
// [HTTPUpstreamOf.AwaitAtLeast] does for 1 upstream.
func (e *EgressOf[R]) AwaitAtLeast(pattern string, n int, opts ...dokime.EventuallyOption) *HTTPCallSetOf[R] {
	e.s.Reporter().Helper()
	return awaitCalls(e.s, pattern, n, e.Calls, opts)
}

// awaitCalls waits until n or more calls match the pattern and returns them.
func awaitCalls[R ResponseMixin](
	s *dokime.Core, pattern string, n int, calls func(string) *HTTPCallSetOf[R], opts []dokime.EventuallyOption,
) *HTTPCallSetOf[R] {
	s.Reporter().Helper()
	var set *HTTPCallSetOf[R]
	s.EventuallyWith(func() (bool, string) {
		set = calls(pattern)
		if set.Len() >= n {
			return true, ""
		}
		return false, fmt.Sprintf("%d of %d calls match %s", set.Len(), n, pattern) +
			recordedHTTPCalls(calls("* /*").Calls())
	}, opts...)
	return set
}

// Never checks that no call to this upstream matches the pattern during the
// time wait. The calls before Never count too. If a call matches, Never fails
// the test at once and returns, as [assertion.Set.None] does. Inside a bubble,
// the wait uses the fake clock, so Never waits for no real time.
//
// Never cannot see a call that the application sends after the wait. To check
// all calls of the session, use [HTTPUpstreamOf.NeverUntilEnd].
func (u *HTTPUpstreamOf[R]) Never(pattern string, wait time.Duration) {
	u.s.Reporter().Helper()
	never(u.s, wait, func() *HTTPCallSetOf[R] { return u.Calls(pattern) })
}

// NeverUntilEnd checks that no call to this upstream matches the pattern
// until the session ends. The check runs after the cleanups of the session.
// If the application stops in a cleanup of the session factory, the check
// thus runs after the application stopped. The check takes no time of the
// test.
func (u *HTTPUpstreamOf[R]) NeverUntilEnd(pattern string) {
	u.s.Reporter().Helper()
	ext.AtSessionEnd(u.s, func() { u.Calls(pattern).None() })
}

// Never checks that no call to any host matches the pattern during the time
// wait, as [HTTPUpstreamOf.Never] does for 1 upstream.
func (e *EgressOf[R]) Never(pattern string, wait time.Duration) {
	e.s.Reporter().Helper()
	never(e.s, wait, func() *HTTPCallSetOf[R] { return e.Calls(pattern) })
}

// NeverUntilEnd checks that no call to any host matches the pattern until the
// session ends, as [HTTPUpstreamOf.NeverUntilEnd] does for 1 upstream.
func (e *EgressOf[R]) NeverUntilEnd(pattern string) {
	e.s.Reporter().Helper()
	ext.AtSessionEnd(e.s, func() { e.Calls(pattern).None() })
}

// neverPoll is the time between 2 reads of the calls of [HTTPUpstreamOf.Never].
const neverPoll = 10 * time.Millisecond

// never looks at the calls until the time wait ends and fails the test at the
// first call that matches. Inside a bubble, the goroutines of the application
// run until they block, so 1 read after the wait sees all calls.
func never[R ResponseMixin](s *dokime.Core, wait time.Duration, calls func() *HTTPCallSetOf[R]) {
	s.Reporter().Helper()
	if s.InBubble() {
		time.Sleep(wait)
		calls().None()
		return
	}
	deadline := time.Now().Add(wait)
	for {
		set := calls()
		if set.Len() > 0 || !time.Now().Before(deadline) {
			set.None()
			return
		}
		time.Sleep(min(neverPoll, time.Until(deadline)))
	}
}

// recordedHTTPCalls lists the calls of the set for a failure message. The
// result starts with "\n".
func recordedHTTPCalls(set *dokime.CallSet) string {
	if set.Len() == 0 {
		return "\nno outbound calls were recorded"
	}
	var sb strings.Builder
	sb.WriteString("\nrecorded outbound calls:")
	for _, c := range set.All() {
		sb.WriteString("\n  ")
		if h, ok := dokime.ExchangeOf[*HTTPCall](c); ok {
			sb.WriteString(h.DescribeCall())
		}
		if c.Err != nil {
			sb.WriteString(" -> error: ")
			sb.WriteString(c.Err.Error())
		}
	}
	return sb.String()
}

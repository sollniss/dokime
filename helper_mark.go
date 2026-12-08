package dokime

import "sync/atomic"

// helperMark is 1 function of this package that marks itself with
// [testing.T.Helper]. t.Helper is slow. Its mark stays until the end of the
// test, so the functions that a test calls often call it only once for each
// [Core].
type helperMark uint32

const (
	markFixture helperMark = 1 << iota
	markFixtureN
	markTryFixture
	markTryFixtureN
	markCreateN
	markResolveParents
	markResolve
	markCreate
	markWireDeferred
	markEventually
	markEventuallyWith
	markEventuallyReal
	markEventuallyInBubble
)

// helperMarks holds the functions that called t.Helper for the test of a
// [Core]. Add the mark after the call, so that t.Helper marks the caller:
//
//	if !s.helpers.has(markGet) {
//		s.t.Helper()
//		s.helpers.add(markGet)
//	}
//
// A worker copies the Core, so the type is a plain integer with atomic
// access.
type helperMarks struct{ v uint32 }

func (h *helperMarks) has(m helperMark) bool { return atomic.LoadUint32(&h.v)&uint32(m) != 0 }

func (h *helperMarks) add(m helperMark) { atomic.OrUint32(&h.v, uint32(m)) }

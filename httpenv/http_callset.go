// This file holds the HTTP view of the generic CallSet. The view is an example
// for other adapters: a few methods that call the generic methods and give the
// result the types of the protocol.

package httpenv

import (
	"fmt"
	"net/http"
	"strconv"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/assertion"
)

// HTTPCallSetOf is the HTTP view of a [dokime.CallSet]: the HTTP calls that
// match a pattern. R is the response type of the calls. [assertion.Set.Last]
// and [assertion.Set.At] return a call as an R value, so the assertions of the
// response type also apply to an outbound request.
//
// After an assertion on the set failed, the later assertions on the set do
// nothing.
//
// The embedded [assertion.Set] has the assertions on the number of calls, for
// example Count and None. It also has the access to the calls as R values: At,
// First, Last, and All. These methods can block until the response body is
// complete.
// If a call failed at the transport level, it has no response. The access to
// such a call fails the test and stops it.
type HTTPCallSetOf[R ResponseMixin] struct {
	assertion.Set[*HTTPCallSetOf[R], R]

	set *dokime.CallSet
}

func newHTTPCallSet[R ResponseMixin](set *dokime.CallSet) *HTTPCallSetOf[R] {
	c := &HTTPCallSetOf[R]{set: set}
	c.Set = dokime.ViewSet(set, c, c.response, func() R {
		// The value has no response. Its chain already failed, so its
		// assertions do nothing.
		t := set.Reporter()
		resp := &Response{T: t, Raw: &http.Response{Header: http.Header{}}}
		return bindResponseChain[R](resp, set.Chain())
	})
	return c
}

// response returns the call at index i as an R value.
func (c *HTTPCallSetOf[R]) response(i int, call *dokime.Call) R {
	c.set.Reporter().Helper()
	resp := responseAt(c.set, i, true)
	if resp == nil {
		h, _ := dokime.ExchangeOf[*HTTPCall](call)
		method, path := "", ""
		if h != nil {
			method, path = h.Method, h.Path
		}
		c.set.Chain().Derive(fmt.Sprintf("At(%d)", i)).Failf(
			"assert",
			"call %d (%s %s) failed at the transport level and has no response: %v",
			i, method, path, call.Err,
		)
		c.set.Reporter().FailNow()
		var zero R
		return zero
	}
	return bindResponseChain[R](resp, c.set.Chain().DeriveCall("At", strconv.Itoa(i)).WithDetail(detailOf(resp)))
}

// HTTPCallSet is the call set with the response type [*DefaultResponse].
type HTTPCallSet = HTTPCallSetOf[*DefaultResponse]

// Calls returns the [dokime.CallSet] below this view. Use it for assertions
// that are not specific to HTTP.
func (c *HTTPCallSetOf[R]) Calls() *dokime.CallSet { return c.set }

// Err returns the transport error that the egress recorded for the call at
// index i of the set. If that call has a response, Err returns nil.
func (c *HTTPCallSetOf[R]) Err(i int) error {
	c.set.Reporter().Helper()
	return c.set.Err(i)
}

// responseAt creates a [Response] view for the call at index i. If i is out of
// range, or if the call has no HTTP response, responseAt returns nil.
func responseAt(c *dokime.CallSet, i int, complete bool) *Response {
	if i < 0 || i >= c.Len() {
		return nil
	}
	h, ok := dokime.ExchangeOf[*HTTPCall](c.At(i))
	if !ok || h.Response == nil {
		return nil
	}
	return h.responseView(c.Reporter(), complete)
}

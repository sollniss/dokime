// This file contains [Call], the struct for a call of any protocol, and
// [ExchangeOf].

package dokime

import (
	"fmt"
	"reflect"
	"strings"
)

// Call is a call of the application that a recorder recorded. The struct is the
// same for every protocol. All protocol-specific data is in [Call.Exchange].
type Call struct {
	// Upstream is the registered name of the upstream that the call went to. If
	// the call went to no registered upstream, Upstream is "".
	Upstream string

	// Target is the address that the call went to. For HTTP, Target is the
	// host. For a protocol without a separate address, Target is the upstream
	// name.
	Target string

	// Op is the operation in the terms of the protocol:
	//
	//   - "GET" or "POST" for HTTP
	//   - "unary" or "stream" for gRPC
	//   - "pub" or "req" for a message bus
	Op string

	// Route is the place in the upstream that a pattern matches: "/v1/charges",
	// "/pay.Billing/Charge", "orders.created". Route has no query string, so
	// such data cannot change the result of a pattern.
	Route string

	// Display is the string that failure messages show for the call. If Display
	// is empty, failure messages show Route.
	Display string

	// Err is the transport failure of the call, or nil. A protocol error
	// response, for example an HTTP 500, is not a transport failure.
	Err error

	// Exchange is the record of the call in the terms of the protocol. Read it
	// with [ExchangeOf]. To control how the call renders in failure messages,
	// implement [CallDescriber] and [CallDetail] on the exchange.
	Exchange any

	// span is the ID of the [Span] that caused the call, or "".
	span string
	// session is the session that caused the call, or nil. A [CallSet] of
	// a session holds only the calls of that session and of its sub-sessions.
	session *Core
	// store is the store of a statement, or the zero key for an outbound
	// call.
	store storeKey
}

func (c *Call) describe() string {
	if d, ok := c.Exchange.(CallDescriber); ok {
		if s := d.DescribeCall(); s != "" {
			return s
		}
	}
	if c.Op != "" {
		return c.Op + " " + c.address()
	}
	return c.address()
}

// address returns the target and the place of the call in the upstream, for
// example "payments.example/v1/charges" or "bus orders.created".
func (c *Call) address() string {
	where := c.Display
	if where == "" {
		where = c.Route
	}
	// An HTTP path starts with "/" and follows the host directly. Another
	// route needs a space after the target.
	sep := ""
	if c.Target != "" && where != "" && !strings.HasPrefix(where, "/") {
		sep = " "
	}
	return c.Target + sep + where
}

// visibleTo reports whether the call belongs to the session s or to a
// sub-session of s. Sibling sub-sessions thus do not see the calls of each other.
// A call without a session belongs to every session.
func (c *Call) visibleTo(s *Core) bool {
	return c.session == nil || c.session.within(s.ID())
}

// ExchangeOf returns the exchange of c as T. If the call has no exchange or an
// exchange of another type, ExchangeOf returns false. This result is normal for
// a call set with calls of more than 1 protocol.
func ExchangeOf[T any](c *Call) (T, bool) {
	v, ok := c.Exchange.(T)
	return v, ok
}

// MustExchangeOf returns the exchange of c as T. An adapter can use it for the
// calls that the adapter recorded. If the exchange has another type,
// MustExchangeOf panics.
func MustExchangeOf[T any](c *Call) T {
	v, ok := c.Exchange.(T)
	if !ok {
		panic(fmt.Sprintf(
			"dokime: ExchangeOf: type mismatch for call %s: expected=%s got=%T",
			c.describe(), reflect.TypeFor[T](), c.Exchange,
		))
	}
	return v
}

// CallDescriber lets the exchange of an adapter render its call in the failure
// messages. If DescribeCall returns "", the message shows the call in its
// default format.
type CallDescriber interface {
	DescribeCall() string
}

// CallDetail lets the exchange of an adapter add the data of its call to the
// failure messages of a [CallSet]. The failure message shows the detail of the
// last call of the set.
//
// In a failure message, the complete argument is false. Then DescribeDetail
// must not block.
type CallDetail interface {
	DescribeDetail(complete bool) string
}

// CallStatuser lets the exchange of an adapter give the status of its call,
// for example "503 Service Unavailable" for HTTP or "Unavailable" for gRPC.
// The execution trace shows the status of the call. If CallStatus returns "",
// the trace shows no status.
type CallStatuser interface {
	CallStatus() string
}

package grpcenv

import (
	"fmt"
	"strconv"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/assertion"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
)

// RPCSetOf is the set of recorded RPCs to an upstream that match a pattern. R
// is the response type of [RPCSetOf.Response]. [RPCSet] is the set with the
// response type [*DefaultResponse].
//
// RPCSetOf is the gRPC view of a [dokime.CallSet]. After an assertion on this
// set fails, later assertions on the same set have no effect.
//
// The embedded [assertion.Set] has the assertions on the number of RPCs, for
// example Count and None. It also has the access to the RPCs, for example At
// and Last. A stream RPC counts once. For the number of its messages, use
// [RPCSetOf.MessageCount].
type RPCSetOf[R ResponseMixin] struct {
	assertion.Set[*RPCSetOf[R], *RPC]

	set *dokime.CallSet
}

func newRPCSet[R ResponseMixin](set *dokime.CallSet) *RPCSetOf[R] {
	r := &RPCSetOf[R]{set: set}
	r.Set = dokime.ViewSet(set, r,
		func(_ int, call *dokime.Call) *RPC { return dokime.MustExchangeOf[*RPC](call) },
		func() *RPC { return &RPC{} })
	return r
}

// RPCSet is the RPC set with the response type [*DefaultResponse].
type RPCSet = RPCSetOf[*DefaultResponse]

func rpcs[R ResponseMixin](s *dokime.Core, name, pattern string) *RPCSetOf[R] {
	s.Reporter().Helper()
	return newRPCSet[R](s.Upstream[*grpc.ClientConn](name).Calls(pattern))
}

// SpanCalls returns the RPCs of 1 [dokime.Span] to every upstream that match
// the method pattern of [ParseMethodPattern]. If the pattern is invalid,
// SpanCalls panics.
func SpanCalls(sp dokime.SpanSource, pattern string) *RPCSet {
	m, err := ParseMethodPattern(pattern)
	if err != nil {
		panic(err.Error())
	}
	return newRPCSet[*DefaultResponse](sp.CallsMatching(m))
}

// Calls returns the [dokime.CallSet] that the set wraps.
func (r *RPCSetOf[R]) Calls() *dokime.CallSet { return r.set }

// MessageCount checks that the RPC at index i received n messages. If the
// number is different, MessageCount fails the test.
func (r *RPCSetOf[R]) MessageCount(i, n int) *RPCSetOf[R] {
	r.set.Reporter().Helper()
	rpc := r.At(i)
	if r.set.Chain().Failed() {
		return r
	}
	if got := len(rpc.Received); got != n {
		r.set.Chain().Derive(fmt.Sprintf("MessageCount(%d, %d)", i, n)).Failf(
			"assert", "RPC %s received %d message(s), expected %d", rpc.Method, got, n,
		)
	}
	return r
}

// Response returns the response of the RPC at index i as an R value. For a
// stream RPC, the response holds the messages that the RPC received. The
// response shares the failure chain of the set.
func (r *RPCSetOf[R]) Response(i int) R {
	t := r.set.Reporter()
	t.Helper()
	var rec *Response
	if rpc := r.At(i); i >= 0 && i < r.Len() {
		rec = rpc.response(t)
	} else {
		rec = newRecord(t, nil, nil)
	}
	chain := r.set.Chain().DeriveCall("Response", strconv.Itoa(i)).WithDump(rec.dump)
	return bindResponse[R](rec, chain)
}

// LastResponse returns the response of the last RPC that matches as an R
// value.
func (r *RPCSetOf[R]) LastResponse() R {
	r.set.Reporter().Helper()
	return r.Response(r.set.Len() - 1)
}

// Request returns the request message of the RPC at index i as a T. If the
// request is not a T, Request fails the test.
func (r *RPCSetOf[R]) Request[T proto.Message](i int) T {
	r.set.Reporter().Helper()
	var zero T
	rpc := r.At(i)
	if rpc == nil {
		return zero
	}
	req, ok := rpc.Request.(T)
	if !ok {
		r.set.Chain().Derive(fmt.Sprintf("Request(%d)", i)).Failf(
			"assert", "RPC %s request is %T, expected %T", rpc.Method, rpc.Request, zero,
		)
		return zero
	}
	return req
}

// LastRequest returns the request message of the last RPC that matches as a
// T.
func (r *RPCSetOf[R]) LastRequest[T proto.Message]() T {
	r.set.Reporter().Helper()
	return r.Request[T](r.set.Len() - 1)
}

// Messages returns the messages of type T that the stream RPC at index i
// received. Messages skips each message of another type.
func (r *RPCSetOf[R]) Messages[T proto.Message](i int) []T {
	r.set.Reporter().Helper()
	rpc := r.At(i)
	if rpc == nil {
		return nil
	}
	out := make([]T, 0, len(rpc.Received))
	for _, m := range rpc.Received {
		if v, ok := m.(T); ok {
			out = append(out, v)
		}
	}
	return out
}

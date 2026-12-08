package grpcenv

import (
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/ext"

	"google.golang.org/protobuf/proto"
)

// RPCsAs is a session mixin that gives the gRPC responses of a session the
// response type R. Do not create an RPCsAs value in a test, because the
// environment binds the mixin to each session. If R does not embed
// [ResponseBase] correctly, the first session panics. A session without
// RPCsAs can use [UpstreamFor] or [NewRPCsAs].
type RPCsAs[R ResponseMixin] struct {
	s ext.SessionRef
}

// NewRPCsAs returns an RPCsAs with the response type [*DefaultResponse] that
// is bound to s, for a session that cannot embed RPCsAs. If s is nil or has
// no core, NewRPCsAs panics.
func NewRPCsAs(s dokime.Session) *RPCsAs[*DefaultResponse] {
	core := dokime.CoreOf(s)
	if core == nil {
		panic("grpcenv: NewRPCsAs requires a session")
	}
	return &RPCsAs[*DefaultResponse]{s: ext.NewSessionRef(core)}
}

// Bind implements [dokime.Binder]. If R is not a valid response type, Bind
// panics.
func (m *RPCsAs[R]) Bind(*testing.T, *dokime.FactoryContext) {
	if err := checkResponse[R](); err != nil {
		panic(err.Error())
	}
}

// checkResponse returns an error if R does not embed [ResponseBase]
// correctly.
func checkResponse[R ResponseMixin]() error {
	return ext.CheckComposite[R, ResponseBase[R], ext.MixinBase[R]]()
}

// Wrap creates an R value from the return values of a call to a generated
// client. Give it the call directly.
//
// Example:
//
//	req := &userpb.GetUserRequest{Id: "1"}
//	s.Wrap(s.App.GetUser(s.Context(), req)).
//		Code(codes.OK)
func (m *RPCsAs[R]) Wrap(resp proto.Message, err error) R {
	s := dokime.CoreOf(m.s.Session())
	t := s.Reporter()
	t.Helper()
	rec := newRecord(t, resp, err)
	attachCall(rec, s, resp, err)
	rec.renderer = rendererOf(s)
	return bindResponse[R](rec, newResponseChain(rec))
}

// WrapServerStream reads all messages of a server stream into an R value. Give
// it the call of the generated client method directly, as for [RPCsAs.Wrap].
// If the call returned an error, the response has no messages and holds the
// status of the error. WrapServerStream does not fail the test for this error.
func (m *RPCsAs[R]) WrapServerStream[T proto.Message](
	stream interface{ Recv() (T, error) },
	err error,
) R {
	s := dokime.CoreOf(m.s.Session())
	t := s.Reporter()
	t.Helper()
	return wrapServerStreamAs[R](t, stream, err, rendererOf(s))
}

// WrapClientStream wraps a client stream. Give it the call of the generated
// client method directly, as for [RPCsAs.Wrap]. If the stream does not open,
// CloseAndRecv of the result returns the status of the error. If the test
// does not call CloseAndRecv, a cleanup fails the test.
func (m *RPCsAs[R]) WrapClientStream[Req any, Res proto.Message](stream interface {
	Send(*Req) error
	CloseAndRecv() (Res, error)
}, err error,
) *ClientStreamOf[Req, Res, R] {
	s := dokime.CoreOf(m.s.Session())
	t := s.Reporter()
	t.Helper()
	// The cleanup needs the *testing.T. The assertions use the reporter, so
	// they also work in a [dokime.SessionBase.Concurrent] worker.
	return wrapClientStreamAs[R](t, s.T(), rendererOf(s), stream, err)
}

// WrapBidiStream wraps a bidirectional stream. Give it the call of the
// generated client method directly, as for [RPCsAs.Wrap]. If the stream does
// not open, DrainAndClose of the result returns the status of the error. If
// the test does not call DrainAndClose, a cleanup fails the test.
func (m *RPCsAs[R]) WrapBidiStream[Req any, Res proto.Message](stream interface {
	Send(*Req) error
	Recv() (Res, error)
	CloseSend() error
}, err error,
) *BidiStreamOf[Req, Res, R] {
	s := dokime.CoreOf(m.s.Session())
	t := s.Reporter()
	t.Helper()
	// The cleanup needs the *testing.T. The assertions use the reporter, so
	// they also work in a [dokime.SessionBase.Concurrent] worker.
	return wrapBidiStreamAs[R](t, s.T(), rendererOf(s), stream, err)
}

// GRPCUpstream returns the handle of the fake gRPC upstream with the given
// name, as [UpstreamFor] does. The responses of the recorded RPCs have the
// type R.
func (m *RPCsAs[R]) GRPCUpstream(name string) *UpstreamOf[R] {
	return &UpstreamOf[R]{s: dokime.CoreOf(m.s.Session()), name: name}
}

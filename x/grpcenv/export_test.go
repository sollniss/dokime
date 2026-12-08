package grpcenv

import (
	"testing"
	"time"

	"github.com/sollniss/dokime"

	"google.golang.org/protobuf/proto"
)

// SetStopTimeoutForTest changes stopTimeout and returns a function that
// restores the old value.
func SetStopTimeoutForTest(d time.Duration) (restore func()) {
	old := stopTimeout
	stopTimeout = d
	return func() { stopTimeout = old }
}

// Wrap is [RPCsAs.Wrap] with a test handle of the caller. The tests of this
// package use it with the fake test handles of dokimetest.
func Wrap(t dokime.TestingT, resp proto.Message, err error) *DefaultResponse {
	t.Helper()
	return wrapAs[*DefaultResponse](t, resp, err)
}

// WrapServerStream is [RPCsAs.WrapServerStream] with a test handle of the
// caller.
func WrapServerStream[T proto.Message](
	t dokime.TestingT,
	stream interface{ Recv() (T, error) },
	err error,
) *DefaultResponse {
	t.Helper()
	return wrapServerStreamAs[*DefaultResponse](t, stream, err, nil)
}

// WrapClientStream is [RPCsAs.WrapClientStream] with a test handle of the
// caller.
func WrapClientStream[Req any, Res proto.Message](t *testing.T, stream interface {
	Send(*Req) error
	CloseAndRecv() (Res, error)
}, err error,
) *ClientStream[Req, Res] {
	t.Helper()
	return wrapClientStreamAs[*DefaultResponse](t, t, nil, stream, err)
}

// WrapBidiStream is [RPCsAs.WrapBidiStream] with a test handle of the caller.
func WrapBidiStream[Req any, Res proto.Message](t *testing.T, stream interface {
	Send(*Req) error
	Recv() (Res, error)
	CloseSend() error
}, err error,
) *BidiStream[Req, Res] {
	t.Helper()
	return wrapBidiStreamAs[*DefaultResponse](t, t, nil, stream, err)
}

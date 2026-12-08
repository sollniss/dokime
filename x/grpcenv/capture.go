// This file records the RPCs that a test sends to the application. The
// response of a wrapper thus has the method, the request, and the metadata.

package grpcenv

import (
	"context"
	"slices"
	"sync"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/ext"
)

type capturedCall struct {
	method          string
	req             proto.Message
	reply           any
	err             error
	header, trailer metadata.MD
}

// callLogSize is the number of RPCs that the log of a session keeps.
const callLogSize = 128

// callLog holds the newest RPCs of 1 session and of its [dokime.SessionBase.Concurrent]
// workers.
type callLog struct {
	mu    sync.Mutex
	calls []capturedCall
}

func newCallLog(*dokime.Core) *callLog { return &callLog{} }

func logCall(s *dokime.Core, c capturedCall) {
	log := ext.SessionValue(s, newCallLog)
	log.mu.Lock()
	defer log.mu.Unlock()
	log.calls = append(log.calls, c)
	if len(log.calls) > callLogSize {
		log.calls = log.calls[len(log.calls)-callLogSize:]
	}
}

// findCall returns the newest RPC of the session that returned resp or err.
// The generated client returns the reply message and the error of the
// interceptor unchanged, so the identity of the values selects the RPC.
func findCall(s *dokime.Core, resp proto.Message, err error) (capturedCall, bool) {
	log := ext.SessionValue(s, newCallLog)
	log.mu.Lock()
	defer log.mu.Unlock()
	for _, c := range slices.Backward(log.calls) {
		switch {
		case err != nil && c.err == err: //nolint:errorlint // The identity of the error selects the RPC.
			return c, true
		case err == nil && c.err == nil && validMessage(resp) && c.reply == any(resp):
			return c, true
		}
	}
	return capturedCall{}, false
}

// captureUnaryClientInterceptor records the unary RPCs of a session for
// [findCall].
func captureUnaryClientInterceptor() grpc.UnaryClientInterceptor {
	return func(
		ctx context.Context, method string, req, reply any,
		cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption,
	) error {
		sess, ok := dokime.SessionFromContext(ctx)
		if !ok {
			return invoker(ctx, method, req, reply, cc, opts...)
		}
		var header, trailer metadata.MD
		opts = append(opts, grpc.Header(&header), grpc.Trailer(&trailer))
		err := invoker(ctx, method, req, reply, cc, opts...)
		reqMsg, _ := snapshot(req).(proto.Message)
		logCall(dokime.CoreOf(sess), capturedCall{
			method: method, req: reqMsg, reply: reply, err: err,
			header: header, trailer: trailer,
		})
		return err
	}
}

// methodKey is the context key of the method of a stream.
type methodKey struct{}

// captureStreamClientInterceptor puts the method of a stream into the context
// of the stream for the stream wrappers.
func captureStreamClientInterceptor() grpc.StreamClientInterceptor {
	return func(
		ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn,
		method string, streamer grpc.Streamer, opts ...grpc.CallOption,
	) (grpc.ClientStream, error) {
		cs, err := streamer(ctx, desc, cc, method, opts...)
		if err != nil {
			return nil, err
		}
		return methodStream{ClientStream: cs, ctx: context.WithValue(cs.Context(), methodKey{}, method)}, nil
	}
}

// methodStream creates its context once, because the context of a grpc-go
// client stream does not change after the stream starts.
type methodStream struct {
	grpc.ClientStream

	ctx context.Context //nolint:containedctx // The context of the stream, with the method.
}

func (m methodStream) Context() context.Context { return m.ctx }

// describeStream fills the method and the metadata of the record of a stream.
// The stream must be complete, because the trailer arrives at its end.
func describeStream(rec *Response, stream any) {
	if st, ok := stream.(interface{ Context() context.Context }); ok {
		if m, isString := st.Context().Value(methodKey{}).(string); isString {
			rec.Method = m
		}
	}
	if st, ok := stream.(interface {
		Header() (metadata.MD, error)
		Trailer() metadata.MD
	}); ok {
		rec.Header, _ = st.Header()
		rec.Trailer = st.Trailer()
		rec.hasMetadata = true
	}
}

// attachCall adds the data of the RPC that returned resp or err to the
// record, if the session sent that RPC.
func attachCall(rec *Response, s *dokime.Core, resp proto.Message, err error) {
	// The context of a [dokime.SessionBase.Concurrent] worker holds the session of the
	// parent. Use the session of the context, as the interceptor does.
	if cs, ok := dokime.SessionFromContext(s.Context()); ok {
		s = dokime.CoreOf(cs)
	}
	c, ok := findCall(s, resp, err)
	if !ok {
		return
	}
	rec.Method, rec.Request = c.method, c.req
	rec.Header, rec.Trailer, rec.hasMetadata = c.header, c.trailer, true
}

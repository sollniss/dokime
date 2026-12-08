package grpcenv_test

import (
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/x/grpcenv"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/interop/grpc_testing"
	"google.golang.org/grpc/status"
)

// streamingServer implements grpc_testing.TestServiceServer for the stream
// tests:
//
//   - StreamingOutputCall sends 1 response for each ResponseParameters entry.
//   - StreamingInputCall counts the payload bytes of all received messages and
//     returns the count in 1 response.
//   - FullDuplexCall sends each received message back directly.
type streamingServer struct {
	grpc_testing.UnimplementedTestServiceServer
}

func (s *streamingServer) StreamingOutputCall(
	req *grpc_testing.StreamingOutputCallRequest,
	stream grpc.ServerStreamingServer[grpc_testing.StreamingOutputCallResponse],
) error {
	for _, rp := range req.GetResponseParameters() {
		if err := stream.Send(&grpc_testing.StreamingOutputCallResponse{
			Payload: &grpc_testing.Payload{Body: make([]byte, rp.GetSize())},
		}); err != nil {
			return err
		}
	}
	return nil
}

func (s *streamingServer) StreamingInputCall(
	stream grpc.ClientStreamingServer[grpc_testing.StreamingInputCallRequest, grpc_testing.StreamingInputCallResponse],
) error {
	var total int32
	for {
		req, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if req.GetPayload() != nil {
			total += int32(len(req.GetPayload().GetBody()))
		}
	}
	return stream.SendAndClose(&grpc_testing.StreamingInputCallResponse{AggregatedPayloadSize: total})
}

func (s *streamingServer) FullDuplexCall(
	stream grpc.BidiStreamingServer[grpc_testing.StreamingOutputCallRequest, grpc_testing.StreamingOutputCallResponse],
) error {
	for {
		req, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if sendErr := stream.Send(&grpc_testing.StreamingOutputCallResponse{
			Payload: req.GetPayload(),
		}); sendErr != nil {
			return sendErr
		}
	}
}

func streamingServerFactory(_ *testing.T, _ *dokime.FactoryContext) *grpc.Server {
	srv := grpc.NewServer()
	grpc_testing.RegisterTestServiceServer(srv, &streamingServer{})
	return srv
}

func TestWrapServerStream_CollectsMessages(t *testing.T) {
	env, err := grpcenv.New(streamingServerFactory)
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *grpcenv.Session) {
		client := grpc_testing.NewTestServiceClient(s.App.Conn)
		stream, openErr := client.StreamingOutputCall(s.Context(), &grpc_testing.StreamingOutputCallRequest{
			ResponseParameters: []*grpc_testing.ResponseParameters{
				{Size: 10},
				{Size: 20},
				{Size: 30},
			},
		})

		grpcenv.WrapServerStream(t, stream, openErr).
			Code(codes.OK).
			Count(3).
			Check(grpcenv.ProtoSliceEquals([]*grpc_testing.StreamingOutputCallResponse{
				{Payload: &grpc_testing.Payload{Body: make([]byte, 10)}},
				{Payload: &grpc_testing.Payload{Body: make([]byte, 20)}},
				{Payload: &grpc_testing.Payload{Body: make([]byte, 30)}},
			}))
	})
}

// errorStreamingServer returns an error from StreamingOutputCall before it
// sends a message.
type errorStreamingServer struct {
	grpc_testing.UnimplementedTestServiceServer
}

func (s *errorStreamingServer) StreamingOutputCall(
	_ *grpc_testing.StreamingOutputCallRequest,
	_ grpc.ServerStreamingServer[grpc_testing.StreamingOutputCallResponse],
) error {
	return status.Error(codes.Internal, "boom")
}

func TestWrapServerStream_StatusOfFailedStream(t *testing.T) {
	env, err := grpcenv.New(func(_ *testing.T, _ *dokime.FactoryContext) *grpc.Server {
		srv := grpc.NewServer()
		grpc_testing.RegisterTestServiceServer(srv, &errorStreamingServer{})
		return srv
	})
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *grpcenv.Session) {
		client := grpc_testing.NewTestServiceClient(s.App.Conn)
		stream, openErr := client.StreamingOutputCall(s.Context(), &grpc_testing.StreamingOutputCallRequest{})

		grpcenv.WrapServerStream(t, stream, openErr).
			Code(codes.Internal).
			StatusMessage("boom").
			Count(0)
	})
}

func TestWrapClientStream_SendsAndReceives(t *testing.T) {
	env, err := grpcenv.New(streamingServerFactory)
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *grpcenv.Session) {
		client := grpc_testing.NewTestServiceClient(s.App.Conn)
		stream, openErr := client.StreamingInputCall(s.Context())

		grpcenv.WrapClientStream(t, stream, openErr).
			Send(&grpc_testing.StreamingInputCallRequest{Payload: &grpc_testing.Payload{Body: make([]byte, 5)}}).
			Send(&grpc_testing.StreamingInputCallRequest{Payload: &grpc_testing.Payload{Body: make([]byte, 10)}}).
			CloseAndRecv().
			Code(codes.OK).
			Check(grpcenv.ProtoEquals(&grpc_testing.StreamingInputCallResponse{
				AggregatedPayloadSize: 15,
			}))
	})
}

func TestWrapBidiStream_ExchangesMessages(t *testing.T) {
	env, err := grpcenv.New(streamingServerFactory)
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *grpcenv.Session) {
		client := grpc_testing.NewTestServiceClient(s.App.Conn)
		stream, openErr := client.FullDuplexCall(s.Context())

		bidi := grpcenv.WrapBidiStream(t, stream, openErr)

		bidi.
			Send(&grpc_testing.StreamingOutputCallRequest{Payload: &grpc_testing.Payload{Body: []byte("hello")}}).
			Expect().Check(grpcenv.ProtoEquals(&grpc_testing.StreamingOutputCallResponse{
			Payload: &grpc_testing.Payload{Body: []byte("hello")},
		}))

		bidi.Send(&grpc_testing.StreamingOutputCallRequest{Payload: &grpc_testing.Payload{Body: []byte("world")}})

		bidi.DrainAndClose().
			Code(codes.OK).
			Count(1).
			Check(grpcenv.ProtoSliceEquals([]*grpc_testing.StreamingOutputCallResponse{
				{Payload: &grpc_testing.Payload{Body: []byte("world")}},
			}))
	})
}

// endingServer ends each FullDuplexCall with its error before it sends a
// message. A nil error gives [io.EOF] on the client.
type endingServer struct {
	grpc_testing.UnimplementedTestServiceServer

	err error
}

func (e endingServer) FullDuplexCall(
	grpc.BidiStreamingServer[grpc_testing.StreamingOutputCallRequest, grpc_testing.StreamingOutputCallResponse],
) error {
	return e.err
}

func TestBidiStreamExpect_FailsWithoutMessage(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want []string
	}{
		{"closed", nil, []string{"closed the stream before it sent a message"}},
		{"failed", status.Error(codes.Internal, "boom"), []string{"Internal", "boom"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, err := grpcenv.New(func(_ *testing.T, _ *dokime.FactoryContext) *grpc.Server {
				srv := grpc.NewServer()
				grpc_testing.RegisterTestServiceServer(srv, endingServer{err: tc.err})
				return srv
			})
			if err != nil {
				t.Fatal(err)
			}

			checkRan := false
			failed, out := dokimetest.FailedOutput(func(t *testing.T) {
				env.Run(t, func(s *grpcenv.Session) {
					client := grpc_testing.NewTestServiceClient(s.App.Conn)
					stream, openErr := client.FullDuplexCall(s.Context())
					grpcenv.WrapBidiStream(t, stream, openErr).
						Expect().Check(func(*grpcenv.Response) error {
						checkRan = true
						return nil
					})
				})
			})
			if !failed {
				t.Fatal("Expect without a message must fail the test")
			}
			if checkRan {
				t.Error("the check must not run without a message")
			}
			if n := strings.Count(out, "grpcenv:"); n != 1 {
				t.Errorf("want exactly 1 failure, got %d:\n%s", n, out)
			}
			for _, want := range tc.want {
				if !strings.Contains(out, want) {
					t.Errorf("the failure must contain %q:\n%s", want, out)
				}
			}
		})
	}
}

func TestStream_OpenErrorFailsUnlessChecked(t *testing.T) {
	// If the stream does not open, the generated client returns a nil stream.
	// The wrappers must not use the nil stream. An open error without an
	// assertion fails the test.
	openErr := status.Error(codes.Unavailable, "connection closed")
	type clientStream = grpc.ClientStreamingClient[grpc_testing.StreamingInputCallRequest, grpc_testing.StreamingInputCallResponse]
	type bidiStream = grpc.BidiStreamingClient[grpc_testing.StreamingOutputCallRequest, grpc_testing.StreamingOutputCallResponse]
	for _, tc := range []struct {
		name       string
		run        func(t *testing.T)
		wantFailed bool
	}{
		{"client checked", func(t *testing.T) {
			var stream clientStream
			grpcenv.WrapClientStream(t, stream, openErr).
				Send(&grpc_testing.StreamingInputCallRequest{}).
				CloseAndRecv().
				Code(codes.Unavailable)
		}, false},
		{"client unchecked", func(t *testing.T) {
			var stream clientStream
			grpcenv.WrapClientStream(t, stream, openErr).
				Send(&grpc_testing.StreamingInputCallRequest{})
		}, true},
		{"bidi checked", func(t *testing.T) {
			var stream bidiStream
			bidi := grpcenv.WrapBidiStream(t, stream, openErr)
			bidi.
				Send(&grpc_testing.StreamingOutputCallRequest{}).
				Expect().Code(codes.Unavailable)
			bidi.DrainAndClose().Code(codes.Unavailable)
		}, false},
		{"bidi unchecked", func(t *testing.T) {
			var stream bidiStream
			bidi := grpcenv.WrapBidiStream(t, stream, openErr)
			bidi.Send(&grpc_testing.StreamingOutputCallRequest{}).
				Expect().Code(codes.Unavailable)
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var panicked any
			failed := dokimetest.Failed(func(t *testing.T) {
				defer func() { panicked = recover() }()
				tc.run(t)
			})
			if panicked != nil {
				t.Fatalf("the wrapper must not use the nil stream, got the panic: %v", panicked)
			}
			if failed != tc.wantFailed {
				t.Errorf("failed = %v, want %v", failed, tc.wantFailed)
			}
		})
	}
}

// rejectingServer ends each client stream and each bidirectional stream with
// InvalidArgument before it reads a message.
type rejectingServer struct {
	grpc_testing.UnimplementedTestServiceServer
}

func (rejectingServer) StreamingInputCall(
	grpc.ClientStreamingServer[grpc_testing.StreamingInputCallRequest, grpc_testing.StreamingInputCallResponse],
) error {
	return status.Error(codes.InvalidArgument, "rejected")
}

func (rejectingServer) FullDuplexCall(
	grpc.BidiStreamingServer[grpc_testing.StreamingOutputCallRequest, grpc_testing.StreamingOutputCallResponse],
) error {
	return status.Error(codes.InvalidArgument, "rejected")
}

func TestStream_SendAfterServerEndedStreamKeepsStatus(t *testing.T) {
	// After the server ends a stream, Send returns io.EOF. The status of the
	// stream comes from the next receive, so Send must not fail the test.
	env, err := grpcenv.New(func(_ *testing.T, _ *dokime.FactoryContext) *grpc.Server {
		srv := grpc.NewServer()
		grpc_testing.RegisterTestServiceServer(srv, rejectingServer{})
		return srv
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		run  func(t *testing.T, client grpc_testing.TestServiceClient, s *grpcenv.Session)
	}{
		{"client stream", func(t *testing.T, client grpc_testing.TestServiceClient, s *grpcenv.Session) {
			stream, openErr := client.StreamingInputCall(s.Context())
			if openErr == nil {
				// Header returns after the status of the server arrived.
				_, _ = stream.Header()
			}
			grpcenv.WrapClientStream(t, stream, openErr).
				Send(&grpc_testing.StreamingInputCallRequest{}).
				Send(&grpc_testing.StreamingInputCallRequest{}).
				CloseAndRecv().
				Code(codes.InvalidArgument)
		}},
		{"bidi stream", func(t *testing.T, client grpc_testing.TestServiceClient, s *grpcenv.Session) {
			stream, openErr := client.FullDuplexCall(s.Context())
			if openErr == nil {
				_, _ = stream.Header()
			}
			grpcenv.WrapBidiStream(t, stream, openErr).
				Send(&grpc_testing.StreamingOutputCallRequest{}).
				Send(&grpc_testing.StreamingOutputCallRequest{}).
				DrainAndClose().
				Code(codes.InvalidArgument)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failed, out := dokimetest.FailedOutput(func(t *testing.T) {
				env.Run(t, func(s *grpcenv.Session) {
					tc.run(t, grpc_testing.NewTestServiceClient(s.App.Conn), s)
				})
			})
			if failed {
				t.Errorf("the test must pass, got:\n%s", out)
			}
		})
	}
}

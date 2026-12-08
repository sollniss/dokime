package grpcenv_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync"
	"testing"

	"github.com/sollniss/dokime/x/grpcenv"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/interop/grpc_testing"

	"github.com/sollniss/dokime"
)

// largeService answers with payloads of the size that the request asks for.
type largeService struct {
	grpc_testing.UnimplementedTestServiceServer
}

func payloadOf(size int32) *grpc_testing.Payload {
	return &grpc_testing.Payload{Body: bytes.Repeat([]byte{'x'}, int(size))}
}

func (largeService) UnaryCall(
	_ context.Context,
	req *grpc_testing.SimpleRequest,
) (*grpc_testing.SimpleResponse, error) {
	return &grpc_testing.SimpleResponse{Payload: payloadOf(req.GetResponseSize())}, nil
}

func (largeService) StreamingOutputCall(
	req *grpc_testing.StreamingOutputCallRequest,
	stream grpc.ServerStreamingServer[grpc_testing.StreamingOutputCallResponse],
) error {
	for _, p := range req.GetResponseParameters() {
		if err := stream.Send(&grpc_testing.StreamingOutputCallResponse{Payload: payloadOf(p.GetSize())}); err != nil {
			return err
		}
	}
	return nil
}

func (largeService) FullDuplexCall(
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
		if err = stream.Send(&grpc_testing.StreamingOutputCallResponse{Payload: req.GetPayload()}); err != nil {
			return err
		}
	}
}

//nolint:gocognit // The test runs 3 kinds of RPC at the same time, so it has 3 goroutine bodies.
func TestServe_CarriesLargeMessages(t *testing.T) {
	// The messages are much larger than the buffer of a connection of the
	// network of dokime. They go in both directions, from multiple RPCs at the
	// same time.
	const size = 1 << 20 // 4 times the buffer of a connection of the network
	env, err := grpcenv.New(func(*testing.T, *dokime.FactoryContext) *grpc.Server {
		srv := grpc.NewServer()
		grpc_testing.RegisterTestServiceServer(srv, largeService{})
		return srv
	})
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *grpcenv.Session) {
		client := grpc_testing.NewTestServiceClient(s.App.Conn)
		ctx := s.Context()
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				req := &grpc_testing.SimpleRequest{ResponseSize: size, Payload: payloadOf(size)}
				resp, callErr := client.UnaryCall(ctx, req)
				if callErr != nil || len(resp.GetPayload().GetBody()) != size {
					t.Errorf("unary: %d bytes, %v", len(resp.GetPayload().GetBody()), callErr)
				}
			})
			wg.Go(func() {
				params := make([]*grpc_testing.ResponseParameters, 8)
				for i := range params {
					params[i] = &grpc_testing.ResponseParameters{Size: size / 4}
				}
				s.WrapServerStream(client.StreamingOutputCall(ctx,
					&grpc_testing.StreamingOutputCallRequest{ResponseParameters: params})).
					Code(codes.OK).
					Count(len(params))
			})
			wg.Go(func() {
				stream, streamErr := client.FullDuplexCall(ctx)
				if streamErr != nil {
					t.Error(streamErr)
					return
				}
				for range 4 {
					req := &grpc_testing.StreamingOutputCallRequest{Payload: payloadOf(size / 2)}
					if streamErr = stream.Send(req); streamErr != nil {
						t.Error(streamErr)
						return
					}
					resp, recvErr := stream.Recv()
					if recvErr != nil || len(resp.GetPayload().GetBody()) != size/2 {
						t.Errorf("bidi: %d bytes, %v", len(resp.GetPayload().GetBody()), recvErr)
						return
					}
				}
				_ = stream.CloseSend()
			})
		}
		wg.Wait()
	})
}

package grpcenv_test

import (
	"context"
	"strings"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/x/grpcenv"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/interop/grpc_testing"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// metadataHealth sends a header and a trailer with each response.
type metadataHealth struct {
	grpc_health_v1.UnimplementedHealthServer
}

func (metadataHealth) Check(
	ctx context.Context, req *grpc_health_v1.HealthCheckRequest,
) (*grpc_health_v1.HealthCheckResponse, error) {
	_ = grpc.SetHeader(ctx, metadata.Pairs("x-request-id", "r-1"))
	_ = grpc.SetTrailer(ctx, metadata.Pairs("x-cost", "5"))
	if req.GetService() != "healthy" {
		return nil, status.Error(codes.NotFound, "unknown service")
	}
	return &grpc_health_v1.HealthCheckResponse{Status: grpc_health_v1.HealthCheckResponse_SERVING}, nil
}

// metadataStreamer sends a header, 1 message, and a trailer.
type metadataStreamer struct {
	grpc_testing.UnimplementedTestServiceServer
}

func (metadataStreamer) StreamingOutputCall(
	_ *grpc_testing.StreamingOutputCallRequest,
	stream grpc.ServerStreamingServer[grpc_testing.StreamingOutputCallResponse],
) error {
	_ = stream.SetHeader(metadata.Pairs("x-stream", "s-1"))
	stream.SetTrailer(metadata.Pairs("x-count", "1"))
	return stream.Send(&grpc_testing.StreamingOutputCallResponse{})
}

func newMetadataEnv(t *testing.T) *dokime.EnvironmentOf[*grpcenv.Session] {
	t.Helper()
	env, err := grpcenv.New(func(*testing.T, *dokime.FactoryContext) *grpc.Server {
		srv := grpc.NewServer()
		grpc_health_v1.RegisterHealthServer(srv, metadataHealth{})
		grpc_testing.RegisterTestServiceServer(srv, metadataStreamer{})
		return srv
	})
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestCapture_RecordsHeaderAndTrailer(t *testing.T) {
	newMetadataEnv(t).Run(t, func(s *grpcenv.Session) {
		client := grpc_health_v1.NewHealthClient(s.App.Conn)
		s.Wrap(client.Check(s.Context(), healthy())).
			Code(codes.OK).
			Header("x-request-id", "r-1").
			Trailer("x-cost", "5")
		s.Wrap(client.Check(s.Context(), unknown())).
			Code(codes.NotFound).
			Header("x-request-id", "r-1").
			Trailer("x-cost", "5")

		s.Run("worker sessions", func(_ *testing.T, s *grpcenv.Session) {
			s.Concurrent(3, func(_ dokime.TestingT, s *grpcenv.Session, _ int) *grpcenv.DefaultResponse {
				c := grpc_health_v1.NewHealthClient(s.App.Conn)
				return s.Wrap(c.Check(s.Context(), healthy())).Header("x-request-id", "r-1")
			})
		})
	})
}

func TestCapture_RecordsStreamMethodAndMetadata(t *testing.T) {
	newMetadataEnv(t).Run(t, func(s *grpcenv.Session) {
		client := grpc_testing.NewTestServiceClient(s.App.Conn)
		s.WrapServerStream(client.StreamingOutputCall(s.Context(), &grpc_testing.StreamingOutputCallRequest{})).
			Code(codes.OK).
			Count(1).
			Header("x-stream", "s-1").
			Trailer("x-count", "1").
			Check(func(r *grpcenv.Response) error {
				if r.Method != "/grpc.testing.TestService/StreamingOutputCall" {
					return status.Errorf(codes.Unknown, "method %q", r.Method)
				}
				return nil
			})
	})
}

func TestCapture_FailureShowsTheRPC(t *testing.T) {
	env := newMetadataEnv(t)
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		env.Run(t, func(s *grpcenv.Session) {
			client := grpc_health_v1.NewHealthClient(s.App.Conn)
			s.Wrap(client.Check(s.Context(), unknown())).Code(codes.OK)
		})
	})
	if !failed {
		t.Fatal("Code must fail the test")
	}
	for _, want := range []string{
		"method:   /grpc.health.v1.Health/Check",
		`request:  service:"unknown"`,
		"header:   x-request-id: r-1",
		"trailer:  x-cost: 5",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the failure must contain %q:\n%s", want, out)
		}
	}
}

package grpcenv_test

import (
	"testing"
	"time"

	"github.com/sollniss/dokime/x/grpcenv"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health/grpc_health_v1"
)

func TestRunInBubble_ConnectionSurvivesAdvance(t *testing.T) {
	// The Advance method moves the time far after the keepalive times of gRPC.
	// If an update of the gRPC library adds a goroutine that blocks but is not
	// durably blocked, this test blocks first.
	env, err := grpcenv.New(serverFactory)
	if err != nil {
		t.Fatal(err)
	}

	env.RunInBubble(t, func(s *grpcenv.Session) {
		client := grpc_health_v1.NewHealthClient(s.App.Conn)

		resp, callErr := client.Check(s.Context(), &grpc_health_v1.HealthCheckRequest{Service: "healthy"})
		grpcenv.Wrap(s.T(), resp, callErr).Code(codes.OK)

		s.Advance(5 * time.Hour)

		resp, callErr = client.Check(s.Context(), &grpc_health_v1.HealthCheckRequest{Service: "healthy"})
		grpcenv.Wrap(s.T(), resp, callErr).Code(codes.OK)
	})
}

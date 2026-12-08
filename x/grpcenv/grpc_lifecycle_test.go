package grpcenv_test

import (
	"context"
	"testing"
	"time"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/x/grpcenv"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health/grpc_health_v1"
)

// stuckHealthServer blocks in Check until the test releases it. It does not use
// the RPC context, like a handler that waits for a call to an upstream without
// a context.
type stuckHealthServer struct {
	grpc_health_v1.UnimplementedHealthServer

	release chan struct{}
}

func (s *stuckHealthServer) Check(
	context.Context,
	*grpc_health_v1.HealthCheckRequest,
) (*grpc_health_v1.HealthCheckResponse, error) {
	<-s.release
	return &grpc_health_v1.HealthCheckResponse{}, nil
}

// runStuckHandlerEnv runs a test body with a blocked handler in its own test
// run and reports whether that test run failed. The time limit makes sure that
// a cleanup that blocks fails only this test, not the full test binary.
func runStuckHandlerEnv(t *testing.T, newServer func(*testing.T, *dokime.FactoryContext) *grpc.Server) bool {
	t.Helper()
	env, err := grpcenv.New(newServer)
	if err != nil {
		t.Fatal(err)
	}

	// The test run returns only after all of its cleanups ran. The stop of
	// the server is one of these cleanups.
	done := make(chan bool, 1)
	go func() {
		done <- dokimetest.Failed(func(t *testing.T) {
			env.Run(t, func(s *grpcenv.Session) {
				client := grpc_health_v1.NewHealthClient(s.App.Conn)
				ctx, cancel := context.WithTimeout(s.Context(), 100*time.Millisecond)
				defer cancel()
				resp, callErr := client.Check(ctx, &grpc_health_v1.HealthCheckRequest{Service: "x"})
				grpcenv.Wrap(t, resp, callErr).Code(codes.DeadlineExceeded)
			})
		})
	}()
	select {
	case failed := <-done:
		return failed
	case <-time.After(10 * time.Second):
		t.Fatal("the cleanup blocks on a stuck handler")
		return true
	}
}

func TestCleanup_DoesNotWaitForStuckHandler(t *testing.T) {
	// Stop cancels the RPC contexts and does not wait for the handlers.
	// GracefulStop on grpc.Server waits without a time limit.
	release := make(chan struct{})
	defer close(release) // Let the handler goroutine end after the test.

	failed := runStuckHandlerEnv(t, func(_ *testing.T, _ *dokime.FactoryContext) *grpc.Server {
		srv := grpc.NewServer()
		grpc_health_v1.RegisterHealthServer(srv, &stuckHealthServer{release: release})
		return srv
	})
	if failed {
		t.Fatal("the test body must pass, only the handler is stuck")
	}
}

func TestCleanup_GivesUpAfterStopTimeout(t *testing.T) {
	// With grpc.WaitForHandlers(true), Stop also waits for the handlers. After
	// stopTimeout, the cleanup logs a message and returns without a failure.
	restore := grpcenv.SetStopTimeoutForTest(100 * time.Millisecond)
	defer restore()

	release := make(chan struct{})
	defer close(release)

	failed := runStuckHandlerEnv(t, func(_ *testing.T, _ *dokime.FactoryContext) *grpc.Server {
		srv := grpc.NewServer(grpc.WaitForHandlers(true))
		grpc_health_v1.RegisterHealthServer(srv, &stuckHealthServer{release: release})
		return srv
	})
	if failed {
		t.Fatal("the cleanup must log and return after stopTimeout, not fail the test")
	}
}

package grpcenv_test

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sollniss/dokime/x/grpcenv"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
)

// healthServer is a small grpc_health_v1.HealthServer for the tests. For
// "healthy", it returns grpc_health_v1.HealthCheckResponse_SERVING. For all
// other services, it returns codes.NotFound.
type healthServer struct {
	grpc_health_v1.UnimplementedHealthServer
}

func (h *healthServer) Check(
	_ context.Context,
	req *grpc_health_v1.HealthCheckRequest,
) (*grpc_health_v1.HealthCheckResponse, error) {
	if req.GetService() == "healthy" {
		return &grpc_health_v1.HealthCheckResponse{
			Status: grpc_health_v1.HealthCheckResponse_SERVING,
		}, nil
	}
	return nil, status.Errorf(codes.NotFound, "unknown service %q", req.GetService())
}

func serverFactory(_ *testing.T, _ *dokime.FactoryContext) *grpc.Server {
	srv := grpc.NewServer()
	grpc_health_v1.RegisterHealthServer(srv, &healthServer{})
	return srv
}

func TestOptions_FailWithoutServe(t *testing.T) {
	// Only Serve reads the options. Without this check, an option has no
	// effect and does not report an error.
	for name, opt := range map[string]dokime.EnvironmentOption{
		"WithDialOptions":           grpcenv.WithDialOptions(),
		"WithoutSessionMetadata":    grpcenv.WithoutSessionMetadata(),
		"WithDetachedServerContext": grpcenv.WithDetachedServerContext(),
	} {
		t.Run(name, func(t *testing.T) {
			failed, out := dokimetest.FailedOutput(func(t *testing.T) {
				httpenv.Run(t, http.NewServeMux(), func(*httpenv.Session) {}, opt)
			})
			if !failed || !strings.Contains(out, "the test served no gRPC app") {
				t.Fatalf("expected the option to fail the test, output:\n%s", out)
			}
		})
	}
}

func TestWithDetachedServerContext_FailsWithoutServingSessionServer(t *testing.T) {
	env, err := grpcenv.New(func(t *testing.T, c *dokime.FactoryContext) *grpc.Server {
		// Constructing a session-aware server does not configure the one we serve.
		grpcenv.NewServer(c).Stop()
		return serverFactory(t, c)
	}, grpcenv.WithDetachedServerContext())
	if err != nil {
		t.Fatal(err)
	}
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		env.Run(t, func(*grpcenv.Session) {})
	})
	if !failed || !strings.Contains(out, "served no server of grpcenv.NewServer") {
		t.Fatalf("expected the option to fail the test, output:\n%s", out)
	}
}

// statusApp is an application with 2 entry points: an HTTP handler that
// changes the health status, and the gRPC health service that reports it.
type statusApp struct {
	grpc_health_v1.UnimplementedHealthServer

	mu      sync.Mutex
	serving bool
	// sessions counts the RPCs whose context holds a session.
	sessions int
}

func (a *statusApp) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		a.mu.Lock()
		a.serving = false
		a.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
}

func (a *statusApp) Check(
	ctx context.Context,
	_ *grpc_health_v1.HealthCheckRequest,
) (*grpc_health_v1.HealthCheckResponse, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := dokime.SessionFromContext(ctx); ok {
		a.sessions++
	}
	st := grpc_health_v1.HealthCheckResponse_NOT_SERVING
	if a.serving {
		st = grpc_health_v1.HealthCheckResponse_SERVING
	}
	return &grpc_health_v1.HealthCheckResponse{Status: st}, nil
}

func TestServe_SharesAppWithHTTP(t *testing.T) {
	// 1 instance of the application serves HTTP and gRPC in a custom
	// environment. The options of this package apply to the connection of
	// Serve.
	type session struct {
		dokime.SessionBase[*session]

		API    httpenv.App
		Health grpc_health_v1.HealthClient
		app    *statusApp
	}
	var intercepted atomic.Int32
	env, err := dokime.NewCustomEnvironment(func(_ *testing.T, s *dokime.FactoryContext) *session {
		app := &statusApp{serving: true}
		srv := grpcenv.NewServer(s)
		grpc_health_v1.RegisterHealthServer(srv, app)
		conn := grpcenv.Serve(s, srv)
		return &session{
			API:    httpenv.NewApp(s, app.Handler()),
			Health: grpc_health_v1.NewHealthClient(conn),
			app:    app,
		}
	}, grpcenv.WithDialOptions(grpc.WithChainUnaryInterceptor(
		func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn,
			invoker grpc.UnaryInvoker, opts ...grpc.CallOption,
		) error {
			intercepted.Add(1)
			return invoker(ctx, method, req, reply, cc, opts...)
		},
	)))
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *session) {
		s.API.POST("/down").Expect().Status(http.StatusNoContent)
		resp, checkErr := s.Health.Check(s.Context(), &grpc_health_v1.HealthCheckRequest{})
		if checkErr != nil {
			t.Fatal(checkErr)
		}
		if resp.GetStatus() != grpc_health_v1.HealthCheckResponse_NOT_SERVING {
			t.Errorf("the gRPC service must see the change of the HTTP handler, got %v", resp.GetStatus())
		}
		if intercepted.Load() != 1 {
			t.Errorf("the interceptor of WithDialOptions ran %d times, want 1", intercepted.Load())
		}
		if s.app.sessions != 1 {
			t.Error("the handler must get the session from the session metadata")
		}
	})
}

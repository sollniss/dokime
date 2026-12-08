package grpcenv_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/x/grpcenv"

	"google.golang.org/grpc"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/interop/grpc_testing"
	"google.golang.org/grpc/metadata"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
)

// spyHealthServer calls onCheck with each handler context.
type spyHealthServer struct {
	grpc_health_v1.UnimplementedHealthServer

	onCheck func(ctx context.Context)
}

func (h *spyHealthServer) Check(
	ctx context.Context, _ *grpc_health_v1.HealthCheckRequest,
) (*grpc_health_v1.HealthCheckResponse, error) {
	h.onCheck(ctx)
	return &grpc_health_v1.HealthCheckResponse{
		Status: grpc_health_v1.HealthCheckResponse_SERVING,
	}, nil
}

func inspectCtx(ctx context.Context) (sessionID string, metadataLeaked bool) {
	if s, ok := dokime.SessionFromContext(ctx); ok {
		sessionID = dokime.CoreOf(s).ID()
	}
	md, _ := metadata.FromIncomingContext(ctx)
	return sessionID, len(md.Get("dokime-session")) > 0
}

func spyEnv(
	t *testing.T, record func(ctx context.Context), opts ...dokime.EnvironmentOption,
) *dokime.EnvironmentOf[*grpcenv.ClientSession[grpc_health_v1.HealthClient]] {
	t.Helper()
	env, err := grpcenv.NewWithClient(
		func(_ *testing.T, s *dokime.FactoryContext) *grpc.Server {
			srv := grpcenv.NewServer(s)
			grpc_health_v1.RegisterHealthServer(srv, &spyHealthServer{onCheck: record})
			return srv
		},
		grpc_health_v1.NewHealthClient,
		opts...,
	)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestNewServer_PutsSessionInHandlerContext(t *testing.T) {
	var ids []string
	var leaks []bool
	env := spyEnv(t, func(ctx context.Context) {
		id, leaked := inspectCtx(ctx)
		ids = append(ids, id)
		leaks = append(leaks, leaked)
	})

	var parentID, childID string
	env.Run(t, func(s *grpcenv.ClientSession[grpc_health_v1.HealthClient]) {
		parentID = s.ID()
		if _, err := s.App.Check(s.Context(), &grpc_health_v1.HealthCheckRequest{Service: "healthy"}); err != nil {
			t.Fatal(err)
		}
		s.Run("child", func(t *testing.T, child *grpcenv.ClientSession[grpc_health_v1.HealthClient]) {
			childID = child.ID()
			checkReq := &grpc_health_v1.HealthCheckRequest{Service: "healthy"}
			if _, err := child.App.Check(child.Context(), checkReq); err != nil {
				t.Fatal(err)
			}
		})
	})

	if len(ids) != 2 || ids[0] != parentID || ids[1] != childID {
		t.Errorf("handler saw session ids %v, want [%q %q]", ids, parentID, childID)
	}
	for i, leaked := range leaks {
		if leaked {
			t.Errorf("call %d: session metadata leaked into the handler", i)
		}
	}
}

func TestWithUpstream_PutsSessionInHandlerContext(t *testing.T) {
	var id string
	var leaked bool
	env, err := httpenv.New(callerApp,
		grpcenv.WithUpstream("primary", func(r grpc.ServiceRegistrar) {
			grpc_health_v1.RegisterHealthServer(r, &spyHealthServer{onCheck: func(ctx context.Context) {
				id, leaked = inspectCtx(ctx)
			}})
		}),
	)
	if err != nil {
		t.Fatal(err)
	}

	var childID string
	env.Run(t, func(s *httpenv.Session) {
		s.Run("child", func(_ *testing.T, child *httpenv.Session) {
			childID = child.ID()
			child.App.GET("/check").Expect().Status(http.StatusOK)
		})
	})

	if id != childID {
		t.Errorf("fake upstream saw session id %q, want %q", id, childID)
	}
	if leaked {
		t.Error("session metadata leaked into the fake upstream")
	}
}

// spyStreamingServer records the stream context of StreamingOutputCall.
type spyStreamingServer struct {
	grpc_testing.UnimplementedTestServiceServer

	onStream func(ctx context.Context)
}

func (s *spyStreamingServer) StreamingOutputCall(
	_ *grpc_testing.StreamingOutputCallRequest,
	stream grpc.ServerStreamingServer[grpc_testing.StreamingOutputCallResponse],
) error {
	s.onStream(stream.Context())
	return stream.Send(&grpc_testing.StreamingOutputCallResponse{})
}

func TestNewServer_PutsSessionInStreamContext(t *testing.T) {
	var gotID string
	var leaked bool
	env, err := grpcenv.New(func(_ *testing.T, s *dokime.FactoryContext) *grpc.Server {
		srv := grpcenv.NewServer(s)
		grpc_testing.RegisterTestServiceServer(srv, &spyStreamingServer{onStream: func(ctx context.Context) {
			gotID, leaked = inspectCtx(ctx)
		}})
		return srv
	})
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *grpcenv.Session) {
		client := grpc_testing.NewTestServiceClient(s.App.Conn)
		stream, openErr := client.StreamingOutputCall(s.Context(), &grpc_testing.StreamingOutputCallRequest{})
		grpcenv.WrapServerStream(t, stream, openErr).Count(1)

		if gotID != s.ID() {
			t.Errorf("stream handler saw session id %q, want %q", gotID, s.ID())
		}
		if leaked {
			t.Error("session metadata leaked into the stream handler")
		}
	})
}

func TestWithoutSessionMetadata_SendsNoSession(t *testing.T) {
	var gotID string
	var leaked bool
	env := spyEnv(t, func(ctx context.Context) {
		gotID, leaked = inspectCtx(ctx)
	}, grpcenv.WithoutSessionMetadata())

	env.Run(t, func(s *grpcenv.ClientSession[grpc_health_v1.HealthClient]) {
		if _, err := s.App.Check(s.Context(), &grpc_health_v1.HealthCheckRequest{Service: "healthy"}); err != nil {
			t.Fatal(err)
		}
	})

	if gotID != "" {
		t.Errorf("handler saw a session (%q) despite the metadata opt-out", gotID)
	}
	if leaked {
		t.Error("session metadata sent despite the opt-out")
	}
}

func TestServe_PlainServerGetsNoSessionMetadata(t *testing.T) {
	var leaked bool
	env, err := grpcenv.NewWithClient(
		func(_ *testing.T, _ *dokime.FactoryContext) *grpc.Server {
			srv := grpc.NewServer()
			grpc_health_v1.RegisterHealthServer(srv, &spyHealthServer{onCheck: func(ctx context.Context) {
				md, _ := metadata.FromIncomingContext(ctx)
				leaked = len(md.Get("dokime-session")) > 0 || len(md.Get("dokime-span")) > 0
			}})
			return srv
		},
		grpc_health_v1.NewHealthClient,
	)
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *grpcenv.ClientSession[grpc_health_v1.HealthClient]) {
		if _, checkErr := s.App.Check(s.Context(), &grpc_health_v1.HealthCheckRequest{}); checkErr != nil {
			t.Fatal(checkErr)
		}
	})
	if leaked {
		t.Error("a server of grpc.NewServer got the session metadata")
	}
}

// blockingHealthServer blocks in its Check method until the handler context
// ends or the timeout is over. It sends the cause, "canceled" or "timeout", on
// released.
type blockingHealthServer struct {
	grpc_health_v1.UnimplementedHealthServer

	entered  chan struct{}
	released chan string
	timeout  time.Duration
}

func (h *blockingHealthServer) Check(
	ctx context.Context, _ *grpc_health_v1.HealthCheckRequest,
) (*grpc_health_v1.HealthCheckResponse, error) {
	close(h.entered)
	select {
	case <-ctx.Done():
		h.released <- "canceled"
	case <-time.After(h.timeout):
		h.released <- "timeout"
	}
	return &grpc_health_v1.HealthCheckResponse{}, nil
}

// blockedCheck starts a Check RPC from a client that never cancels. It returns
// after the handler starts to block.
func blockedCheck(s *grpcenv.Session, entered chan struct{}) {
	client := grpc_health_v1.NewHealthClient(s.App.Conn)
	go func() {
		_, _ = client.Check(context.Background(), &grpc_health_v1.HealthCheckRequest{})
	}()
	<-entered
}

// runBlockedCheck runs a test with an RPC that blocks in h. It reports whether
// the end of the test releases the handler before the server stops.
func runBlockedCheck(
	h *blockingHealthServer, opts []grpcenv.ServerOption, envOpts []dokime.EnvironmentOption,
) bool {
	var early bool
	_ = dokimetest.Failed(func(t *testing.T) {
		env, err := grpcenv.New(func(_ *testing.T, s *dokime.FactoryContext) *grpc.Server {
			srv := grpcenv.NewServer(s, opts...)
			grpc_health_v1.RegisterHealthServer(srv, h)
			return srv
		}, envOpts...)
		if err != nil {
			t.Fatal(err)
		}
		env.Run(t, func(s *grpcenv.Session) {
			// The test registers this cleanup after the cleanup that
			// stops the server, so this cleanup runs first.
			s.T().Cleanup(func() {
				select {
				case cause := <-h.released:
					early = true
					h.released <- cause
				case <-time.After(500 * time.Millisecond):
				}
			})
			blockedCheck(s, h.entered)
		})
	})
	return early
}

func TestNewServer_HandlerContextEndsWithTest(t *testing.T) {
	for _, tc := range []struct {
		name    string
		opts    []grpcenv.ServerOption
		envOpts []dokime.EnvironmentOption
		// If the end of the test releases the handler before Stop does, the
		// field is true.
		wantEarly bool
	}{
		{"default", nil, nil, true},
		{"detached", []grpcenv.ServerOption{grpcenv.WithDetachedServerContext()}, nil, false},
		{"detached environment", nil, []dokime.EnvironmentOption{grpcenv.WithDetachedServerContext()}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &blockingHealthServer{
				entered: make(chan struct{}), released: make(chan string, 1), timeout: 10 * time.Second,
			}
			early := runBlockedCheck(h, tc.opts, tc.envOpts)
			if early != tc.wantEarly {
				t.Errorf("released at the end of the test = %v, want %v", early, tc.wantEarly)
			}
			select {
			case cause := <-h.released:
				if cause != "canceled" {
					t.Errorf("handler observed %q, want its context canceled", cause)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("Stop did not release the handler")
			}
		})
	}
}

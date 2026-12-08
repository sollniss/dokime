package grpcenv_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/x/grpcenv"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/interop/grpc_testing"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

const checkMethod = "/grpc.health.v1.Health/Check"

func TestUpstreamRule_TimesLimitsTheRule(t *testing.T) {
	// dokime also records the RPCs that the rule answers.
	twoUpstreamEnv(t).Run(t, func(s *httpenv.Session) {
		primary := grpcenv.UpstreamFor(s, "primary")
		primary.On(checkMethod).
			Times(1).
			ReturnError(status.Error(codes.Unavailable, "down"))

		s.App.GET("/check").Expect().Status(http.StatusBadGateway)
		s.App.GET("/check").Expect().Status(http.StatusOK)

		calls := primary.Calls(checkMethod).Count(2)
		calls.Response(0).Code(codes.Unavailable).StatusMessage("down")
		calls.LastResponse().Code(codes.OK)
	})
}

func TestUpstreamRule_WrapNextReachesHandle(t *testing.T) {
	twoUpstreamEnv(t).Run(t, func(s *httpenv.Session) {
		primary := grpcenv.UpstreamFor(s, "primary")

		var service string
		primary.On(checkMethod).Handle(func(_ context.Context, req proto.Message) (proto.Message, error) {
			hreq, _ := req.(*grpc_health_v1.HealthCheckRequest)
			service = hreq.GetService()
			return &grpc_health_v1.HealthCheckResponse{
				Status: grpc_health_v1.HealthCheckResponse_NOT_SERVING,
			}, nil
		})
		// The newer rule wraps the older rule.
		primary.On(checkMethod).Wrap(func(
			ctx context.Context, req proto.Message, next grpcenv.UnaryFunc,
		) (proto.Message, error) {
			resp, err := next(ctx, req)
			if err != nil {
				return nil, err
			}
			hresp, _ := resp.(*grpc_health_v1.HealthCheckResponse)
			if hresp.GetStatus() != grpc_health_v1.HealthCheckResponse_NOT_SERVING {
				return nil, status.Error(codes.Internal, "next did not reach the older rule")
			}
			return resp, nil
		})

		s.App.GET("/check").Expect().Status(http.StatusOK)
		if service != "svc" {
			t.Errorf("Handle got the service %q, want %q", service, "svc")
		}
		var got *grpc_health_v1.HealthCheckResponse
		primary.Calls(checkMethod).LastResponse().Code(codes.OK).As(&got)
		if got.GetStatus() != grpc_health_v1.HealthCheckResponse_NOT_SERVING {
			t.Errorf("recorded response = %v", got)
		}
	})
}

func TestUpstreamRule_WithoutResponseFailsRPC(t *testing.T) {
	twoUpstreamEnv(t).Run(t, func(s *httpenv.Session) {
		primary := grpcenv.UpstreamFor(s, "primary")
		primary.On("*")

		s.App.GET("/check").Expect().Status(http.StatusBadGateway)
		primary.Calls("*").LastResponse().Code(codes.Unavailable)
	})
}

func TestUpstreamRule_EndsWithSubTest(t *testing.T) {
	twoUpstreamEnv(t).Run(t, func(s *httpenv.Session) {
		s.Run("child", func(_ *testing.T, s *httpenv.Session) {
			grpcenv.UpstreamFor(s, "primary").On(checkMethod).
				ReturnError(status.Error(codes.Unavailable, "down"))
			s.App.GET("/check").Expect().Status(http.StatusBadGateway)
		})
		s.App.GET("/check").Expect().Status(http.StatusOK)
	})
}

func TestUpstreamRule_NotVisibleToParallelSibling(t *testing.T) {
	twoUpstreamEnv(t).Run(t, func(s *httpenv.Session) {
		ruleAdded := make(chan struct{})
		siblingDone := make(chan struct{})
		s.Run("adds rule", func(t *testing.T, s *httpenv.Session) {
			t.Parallel()
			grpcenv.UpstreamFor(s, "primary").On(checkMethod).
				ReturnError(status.Error(codes.Unavailable, "down"))
			close(ruleAdded)
			<-siblingDone
		})
		s.Run("sibling without rule", func(t *testing.T, s *httpenv.Session) {
			t.Parallel()
			defer close(siblingDone)
			<-ruleAdded
			if got := s.App.GET("/check").Expect().Response.Raw.StatusCode; got != http.StatusOK {
				t.Errorf("sibling got status %d, want 200 from its upstream", got)
			}
		})
	})
}

func TestUpstreamRule_StreamAcceptsOnlyReturnError(t *testing.T) {
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
		grpcenv.WithUpstream("items", func(r grpc.ServiceRegistrar) {
			grpc_testing.RegisterTestServiceServer(r, &fakeStreamer{count: 1})
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *httpenv.Session) {
		items := grpcenv.UpstreamFor(s, "items")
		client := grpcenv.ClientFor(s, "items", grpc_testing.NewTestServiceClient)
		open := func() error { return drainStream(s.Context(), client) }

		items.On("stream *").Times(1).ReturnError(status.Error(codes.ResourceExhausted, "full"))
		if code := status.Code(open()); code != codes.ResourceExhausted {
			t.Errorf("first stream: code %v, want ResourceExhausted", code)
		}
		if openErr := open(); openErr != nil {
			t.Errorf("second stream: %v, want the fake service", openErr)
		}

		items.On("stream *").Respond(&grpc_testing.StreamingOutputCallResponse{})
		if openErr := open(); status.Code(openErr) != codes.Unavailable ||
			!strings.Contains(openErr.Error(), "only with ReturnError") {
			t.Errorf("Respond on a stream: %v", openErr)
		}
		items.Calls("stream *").Count(3).Response(0).Code(codes.ResourceExhausted)
	})
}

func TestUpstreamRule_WrongMessageTypeFailsRPC(t *testing.T) {
	twoUpstreamEnv(t).Run(t, func(s *httpenv.Session) {
		primary := grpcenv.UpstreamFor(s, "primary")
		primary.On(checkMethod).Respond(&grpc_testing.SimpleResponse{})

		s.App.GET("/check").Expect().Status(http.StatusBadGateway)
		primary.Calls(checkMethod).LastResponse().
			Code(codes.Internal).
			Check(func(r *grpcenv.Response) error {
				if !strings.Contains(r.Status.Message(), "SimpleResponse") {
					return status.Error(codes.Unknown, r.Status.Message())
				}
				return nil
			})
	})
}

func TestUpstreamRule_MisusePanics(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		fn         func(s *httpenv.Session)
	}{
		{"invalid pattern", "invalid method pattern", func(s *httpenv.Session) {
			grpcenv.UpstreamFor(s, "primary").On("Check")
		}},
		{"nil handle", "Handle: fn must not be nil", func(s *httpenv.Session) {
			grpcenv.UpstreamFor(s, "primary").On("*").Handle(nil)
		}},
		{"nil wrap", "Wrap: fn must not be nil", func(s *httpenv.Session) {
			grpcenv.UpstreamFor(s, "primary").On("*").Wrap(nil)
		}},
		{"times zero", "n must be positive", func(s *httpenv.Session) {
			grpcenv.UpstreamFor(s, "primary").On("*").Times(0)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			twoUpstreamEnv(t).Run(t, func(s *httpenv.Session) {
				defer func() {
					msg, _ := recover().(string)
					if !strings.Contains(msg, tc.want) {
						t.Errorf("panic = %q, want %q", msg, tc.want)
					}
				}()
				tc.fn(s)
			})
		})
	}
}

// drainStream opens a server stream and reads it to its end, so that dokime
// records the RPC.
func drainStream(ctx context.Context, client grpc_testing.TestServiceClient) error {
	stream, err := client.StreamingOutputCall(ctx, &grpc_testing.StreamingOutputCallRequest{})
	if err != nil {
		return err
	}
	for {
		if _, recvErr := stream.Recv(); recvErr != nil {
			if errors.Is(recvErr, io.EOF) {
				return nil
			}
			return recvErr
		}
	}
}

func TestUpstreamRule_RespondCopiesTheMessage(t *testing.T) {
	// The fake of "secondary" fails each RPC, so each answer comes from the
	// rule.
	want := serving()
	ruleMsg := proto.Clone(want)
	twoUpstreamEnv(t).Run(t, func(s *httpenv.Session) {
		secondary := grpcenv.UpstreamFor(s, "secondary")
		secondary.On("unary " + checkMethod).Respond(ruleMsg)
		client := grpcenv.ClientFor(s, "secondary", grpc_health_v1.NewHealthClient)
		req := &grpc_health_v1.HealthCheckRequest{Service: "svc"}

		first, err := client.Check(s.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		first.Status = grpc_health_v1.HealthCheckResponse_NOT_SERVING

		// The next function of a Wrap rule reaches the Respond rule. The Wrap
		// rule changes the message that next returns.
		secondary.On(checkMethod).Wrap(func(
			ctx context.Context, req proto.Message, next grpcenv.UnaryFunc,
		) (proto.Message, error) {
			resp, nextErr := next(ctx, req)
			if nextErr != nil {
				return nil, nextErr
			}
			resp.(*grpc_health_v1.HealthCheckResponse).Status = grpc_health_v1.HealthCheckResponse_UNKNOWN
			return resp, nil
		}).Times(1)
		wrapped, err := client.Check(s.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		if wrapped.GetStatus() != grpc_health_v1.HealthCheckResponse_UNKNOWN {
			t.Errorf("Wrap result = %v, want the changed status", wrapped.GetStatus())
		}

		second, err := client.Check(s.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		if !proto.Equal(second, want) {
			t.Errorf("second reply = %v, want %v", second, want)
		}
		if !proto.Equal(ruleMsg, want) {
			t.Errorf("the message of the rule changed to %v", ruleMsg)
		}
		calls := secondary.Calls(checkMethod).Count(3)
		calls.Response(0).Code(codes.OK).Check(grpcenv.ProtoEquals(want))
		calls.LastResponse().Code(codes.OK).Check(grpcenv.ProtoEquals(want))
	})
}

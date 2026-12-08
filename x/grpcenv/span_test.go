package grpcenv_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/x/grpcenv"

	"google.golang.org/grpc"
	"google.golang.org/grpc/health/grpc_health_v1"
)

// chargingHealth is a gRPC handler of the application. Each Check sends 1
// charge to an HTTP upstream with the context of the RPC.
type chargingHealth struct {
	grpc_health_v1.UnimplementedHealthServer

	client *http.Client
}

func (h *chargingHealth) Check(
	ctx context.Context, _ *grpc_health_v1.HealthCheckRequest,
) (*grpc_health_v1.HealthCheckResponse, error) {
	req, err := http.NewRequestWithContext(
		ctx, http.MethodPost, "https://pay.example/v1/charges", strings.NewReader(`{}`),
	)
	if err != nil {
		return nil, err
	}
	resp, err := h.client.Do(req)
	if err != nil {
		return nil, err
	}
	_ = resp.Body.Close()
	return &grpc_health_v1.HealthCheckResponse{
		Status: grpc_health_v1.HealthCheckResponse_SERVING,
	}, nil
}

func TestSpan_InvokeTagsHandlerCalls(t *testing.T) {
	// The span metadata gives the span of the invocation to the handler of
	// the RPC.
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	env, err := grpcenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) *grpc.Server {
			srv := grpcenv.NewServer(s)
			grpc_health_v1.RegisterHealthServer(srv, &chargingHealth{client: httpenv.EgressClientFor(s)})
			return srv
		},
		httpenv.WithUpstream("pay.example", ok, dokime.WithName("payments")),
	)
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *grpcenv.Session) {
		client := grpc_health_v1.NewHealthClient(s.App.Conn)
		// An RPC with the context of the session has no span.
		if _, checkErr := client.Check(s.Context(), &grpc_health_v1.HealthCheckRequest{}); checkErr != nil {
			t.Fatal(checkErr)
		}

		inv := s.Invoke("health.check", func(ctx context.Context) error {
			_, checkErr := client.Check(ctx, &grpc_health_v1.HealthCheckRequest{})
			return checkErr
		}).OK()
		httpenv.SpanCalls(inv, "POST /v1/charges").Count(1)
		httpenv.UpstreamFor(s, "payments").Calls("POST /v1/charges").Count(2)
	})
}

func TestSpan_RequestTagsUpstreamRPCs(t *testing.T) {
	twoUpstreamEnv(t).Run(t, func(s *httpenv.Session) {
		first := s.App.GET("/check").Expect().Status(http.StatusOK)
		second := s.App.GET("/check").Expect().Status(http.StatusOK)

		grpcenv.SpanCalls(first.Span(), "/grpc.health.v1.Health/Check").Count(1)
		grpcenv.SpanCalls(second.Span(), "*").Count(1)
		grpcenv.UpstreamFor(s, "primary").Calls("*").Count(2)
	})
}

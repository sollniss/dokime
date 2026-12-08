// grpc_upstream_test.go holds the examples of the guide for gRPC upstreams. The
// fake services use the grpc_health_v1 package of grpc-go.

package examples_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/x/grpcenv"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
)

// fakeBilling and fakeLedger are 2 different fake implementations of the same
// service.
type fakeBilling struct {
	grpc_health_v1.UnimplementedHealthServer
}

func (fakeBilling) Check(
	context.Context, *grpc_health_v1.HealthCheckRequest,
) (*grpc_health_v1.HealthCheckResponse, error) {
	return &grpc_health_v1.HealthCheckResponse{
		Status: grpc_health_v1.HealthCheckResponse_SERVING,
	}, nil
}

type fakeLedger struct {
	grpc_health_v1.UnimplementedHealthServer
}

func (fakeLedger) Check(
	context.Context, *grpc_health_v1.HealthCheckRequest,
) (*grpc_health_v1.HealthCheckResponse, error) {
	return nil, status.Error(codes.Unavailable, "ledger down")
}

// newCheckoutHandler returns a handler that calls both upstreams for each
// "POST /checkout" request.
func newCheckoutHandler(billing, ledger grpc_health_v1.HealthClient) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /checkout", func(w http.ResponseWriter, r *http.Request) {
		req := &grpc_health_v1.HealthCheckRequest{Service: "checkout"}
		if _, err := billing.Check(r.Context(), req); err != nil {
			http.Error(w, "billing unavailable", http.StatusBadGateway)
			return
		}
		if _, err := ledger.Check(r.Context(), req); err != nil {
			// The second upstream is optional, so the checkout still gets 202.
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	})
	return mux
}

func TestGRPCUpstream_RecordsCalls(t *testing.T) {
	// #region grpc_upstream
	env, err := httpenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			return newCheckoutHandler(
				grpcenv.ClientFor(s, "billing", grpc_health_v1.NewHealthClient),
				grpcenv.ClientFor(s, "ledger", grpc_health_v1.NewHealthClient),
			)
		},
		grpcenv.WithUpstream("billing", func(r grpc.ServiceRegistrar) {
			grpc_health_v1.RegisterHealthServer(r, fakeBilling{})
		}),
		grpcenv.WithUpstream("ledger", func(r grpc.ServiceRegistrar) {
			grpc_health_v1.RegisterHealthServer(r, fakeLedger{})
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	// #endregion

	env.Run(t, func(s *httpenv.Session) {
		s.App.POST("/checkout").Expect().Status(http.StatusAccepted)

		// #region grpc_upstream_assert
		billing := grpcenv.UpstreamFor(s, "billing")
		billing.Calls("/grpc.health.v1.Health/Check").
			Count(1).
			LastResponse().
			Code(codes.OK)

		// The second upstream is another fake of the same service. dokime finds
		// it by the upstream name.
		ledger := grpcenv.UpstreamFor(s, "ledger")
		ledger.Calls("/grpc.health.v1.Health/*").
			Count(1).
			LastResponse().
			Code(codes.Unavailable)
		// #endregion
	})
}

func TestGRPCUpstreamOn_FailsOneRPC(t *testing.T) {
	env, err := httpenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			return newCheckoutHandler(
				grpcenv.ClientFor(s, "billing", grpc_health_v1.NewHealthClient),
				grpcenv.ClientFor(s, "ledger", grpc_health_v1.NewHealthClient),
			)
		},
		grpcenv.WithUpstream("billing", func(r grpc.ServiceRegistrar) {
			grpc_health_v1.RegisterHealthServer(r, fakeBilling{})
		}),
		grpcenv.WithUpstream("ledger", func(r grpc.ServiceRegistrar) {
			grpc_health_v1.RegisterHealthServer(r, fakeLedger{})
		}),
	)
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		// #region grpc_upstream_rule
		billing := grpcenv.UpstreamFor(s, "billing")
		billing.On("/grpc.health.v1.Health/Check").
			Times(1).
			ReturnError(status.Error(codes.Unavailable, "billing down"))

		// The rule fails the first RPC. The fake answers the second RPC.
		s.App.POST("/checkout").Expect().Status(http.StatusBadGateway)
		s.App.POST("/checkout").Expect().Status(http.StatusAccepted)
		// #endregion
	})
}

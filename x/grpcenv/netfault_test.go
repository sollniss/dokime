package grpcenv_test

import (
	"testing"

	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/netfault"
	"github.com/sollniss/dokime/x/grpcenv"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
)

func TestUpstream_NetworkFaultsApply(t *testing.T) {
	// The upstream serves on an endpoint with the name of the upstream, so
	// netfault finds it by that name.
	env, err := httpenv.New(nil,
		grpcenv.WithUpstream("billing", func(r grpc.ServiceRegistrar) {
			grpc_health_v1.RegisterHealthServer(r, &fakeHealth{serving: true})
		}),
		netfault.WithFaults("billing"),
	)
	if err != nil {
		t.Fatal(err)
	}
	// In a bubble, the backoff of gRPC runs on the fake clock.
	env.RunInBubble(t, func(s *httpenv.Session) {
		client := grpcenv.ClientFor(s, "billing", grpc_health_v1.NewHealthClient)
		billing := netfault.NetworkFor(s, "billing")
		reset := billing.Add(netfault.ResetAfter(netfault.Downstream, 0))

		_, checkErr := client.Check(s.Context(), &grpc_health_v1.HealthCheckRequest{})
		if status.Code(checkErr) != codes.Unavailable {
			t.Fatalf("with a reset, the RPC must fail with Unavailable, got %v", checkErr)
		}

		// After a connection error, gRPC waits for its backoff before a new
		// connection. A client with WaitForReady waits for the connection and
		// gets the answer after the fault.
		reset.Remove()
		_, checkErr = client.Check(s.Context(), &grpc_health_v1.HealthCheckRequest{}, grpc.WaitForReady(true))
		if checkErr != nil {
			t.Fatalf("after the fault, the RPC must pass, got %v", checkErr)
		}
	})
}

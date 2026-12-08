// netfault_test.go holds the examples of the guide for network faults between
// the application and a fake upstream.

package examples_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/netfault"
)

func TestNetfault_ResetsThenDelays(t *testing.T) {
	// #region netfault_enable
	env, err := httpenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			return newPaymentsCallerHandler(httpenv.EgressClientFor(s))
		},
		httpenv.WithUpstream("api.payments.example", newPaymentsStub(),
			dokime.WithName("payments")),
		netfault.WithFaults("payments"),
	)
	// #endregion
	if err != nil {
		t.Fatal(err)
	}

	env.RunInBubble(t, func(s *httpenv.Session) {
		// #region netfault_reset
		payments := netfault.NetworkFor(s, "payments")
		reset := payments.Add(netfault.ResetAfter(netfault.Downstream, 0))
		s.App.POST("/checkout").Expect().Status(http.StatusBadGateway)
		reset.Remove()

		// 40ms in each direction, plus or minus 10ms.
		payments.Add(netfault.Latency(40*time.Millisecond, 10*time.Millisecond))
		start := time.Now()
		s.App.POST("/checkout").Expect().Status(http.StatusAccepted)
		// The time is the same on each run. Each direction adds at least 30ms.
		if took := time.Since(start); took < 60*time.Millisecond {
			t.Errorf("checkout took %v, want at least 60ms", took)
		}
		// #endregion
	})
}

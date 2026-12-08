// Package toxiproxy adds TCP faults to dokime tests. It puts a Shopify
// Toxiproxy proxy between the application and an upstream. By default, the
// Toxiproxy server runs in the test process. [WithClient] uses an external
// server. [WithBackend] uses another backend.
//
// Register an upstream with [WithUpstream] or [WithUpstreamFunc]. In the
// application factory, give the application the proxy address from [AddrFor] or
// the dialer from [DialerFor]. In the test, get the proxy with [ProxyFor] or
// [ProxyMixin]. Then add a fault:
//
//	upstream := payments.Listener.Addr().String()
//	env, err := httpenv.New(
//		func(
//			t *testing.T, s *dokime.FactoryContext,
//		) http.Handler {
//			addr := toxiproxy.AddrFor(s, "payments")
//			return paymentCaller(t, addr)
//		},
//		toxiproxy.WithUpstream("payments", upstream),
//	)
//	if err != nil {
//		t.Fatal(err)
//	}
//
//	env.Run(t, func(s *httpenv.Session) {
//		p := toxiproxy.ProxyFor(s, "payments")
//		p.WhileDown(func() {
//			s.App.GET("/charge").Expect().
//				Status(http.StatusServiceUnavailable)
//		})
//	})
//
// [Proxy] and its handles fail the test on an error. [Control] and its handles
// return errors. Use them on goroutines that are not test goroutines.
//
// A proxy belongs to the top-level test that opened it. Sub-sessions and
// workers share the proxy, but the cleanup of each test removes only its own
// faults. The proxy uses real TCP, so use Run, not RunInBubble. [New] cannot
// detect a bubble. DOKIME_SEED does not seed the random values of the toxics.
package toxiproxy

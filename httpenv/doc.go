// Package httpenv tests HTTP applications with dokime. A test sends requests
// to the application through an [App] and checks the responses. Fake upstreams
// replace the HTTP services that the application calls.
//
// [New] creates an [Environment]. Its factory runs for each test and returns
// the [http.Handler] of the application. Each call to Run gives the test a
// [*Session], whose App sends requests to that handler:
//
//	env.Run(t, func(s *httpenv.Session) {
//		s.App.POST("/users").
//			JSON(map[string]string{"name": "alice"}).
//			Expect().
//			Status(http.StatusCreated)
//	})
//
// The application gets its outbound HTTP client from [EgressClientFor].
// [WithUpstream] registers a fake upstream for a host. Egress rules from
// [EgressOf.On] change the answers of that upstream for 1 test.
//
// For a custom session, use [NewApp] or [NewAppOf]. Also embed [CallsAs] in
// the custom session.
package httpenv

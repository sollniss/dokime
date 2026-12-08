// Package grpcenv adds gRPC support to dokime tests.
//
// If the application has more than 1 service, use [New]. Each test
// then creates its clients from s.App.Conn. If the application has only one
// service, use [NewWithClient]. Then s.App is the generated client.
// For a session type of your own, use [NewCustom].
//
// A test gives the results of a client method to s.Wrap. The session gets
// this method from [RPCsAs]:
//
//	s.Wrap(s.App.GetUser(s.Context(), req)).
//		Code(codes.OK)
package grpcenv

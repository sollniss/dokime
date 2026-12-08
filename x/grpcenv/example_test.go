// Package grpcenv_test holds the example regions that godocsync copies into
// the godoc comments. To copy your changes, run godocsync -fix.
package grpcenv_test

import (
	"github.com/sollniss/dokime/x/grpcenv"
	"github.com/sollniss/dokime/x/grpcenv/internal/docs/userpb"

	"google.golang.org/grpc/codes"
)

func _() {
	s := &grpcenv.ClientSession[userpb.UserServiceClient]{
		App: userpb.NewUserServiceClient(nil),
	}

	// #example RPCsAs.Wrap
	req := &userpb.GetUserRequest{Id: "1"}
	s.Wrap(s.App.GetUser(s.Context(), req)).
		Code(codes.OK)
	// #endexample
}

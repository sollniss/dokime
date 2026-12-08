// grpc_test.go holds the gRPC examples of the guide. protoc generates the
// userpb package from examples/internal/userpb/user.proto.

package examples_test

import (
	"context"
	"database/sql"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/examples/internal/userpb"
	"github.com/sollniss/dokime/sqlstore"
	"github.com/sollniss/dokime/x/grpcenv"
	"github.com/sollniss/dokime/x/jsonq"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// userServer replaces the service implementation of the
// application. It refuses the user "banned" with an ErrorInfo detail and
// answers every other user with "alice".
type userServer struct {
	userpb.UnimplementedUserServiceServer
}

func newUserServer(_ *sql.DB) userpb.UserServiceServer { return userServer{} }

func (userServer) GetUser(ctx context.Context, req *userpb.GetUserRequest) (*userpb.GetUserResponse, error) {
	if req.GetId() == "banned" {
		st, err := status.New(codes.PermissionDenied, "user is banned").
			WithDetails(&errdetails.ErrorInfo{Reason: "USER_BANNED"})
		if err != nil {
			return nil, err
		}
		return nil, st.Err()
	}
	if err := grpc.SetHeader(ctx, metadata.Pairs("x-request-id", "r-1")); err != nil {
		return nil, err
	}
	return &userpb.GetUserResponse{Name: "alice"}, nil
}

func TestGRPCEnv_CallsService(t *testing.T) {
	db := openTestDB()
	// #region grpc_env
	env, err := grpcenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) *grpc.Server {
			srv := grpc.NewServer()
			userpb.RegisterUserServiceServer(srv, newUserServer(sqlstore.DB(s)))
			return srv
		},
		sqlstore.WithDB(db),
	)
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *grpcenv.Session) {
		client := userpb.NewUserServiceClient(s.App.Conn)
		s.Wrap(client.GetUser(s.Context(), &userpb.GetUserRequest{Id: "1"})).
			Code(codes.OK).
			Check(grpcenv.ProtoEquals(&userpb.GetUserResponse{Name: "alice"}))
	})
	// #endregion
}

func TestNewWithClient_ExposesGeneratedClient(t *testing.T) {
	factory := func(*testing.T, *dokime.FactoryContext) *grpc.Server {
		srv := grpc.NewServer()
		userpb.RegisterUserServiceServer(srv, userServer{})
		return srv
	}
	// #region grpc_with_client
	env, err := grpcenv.NewWithClient(factory, userpb.NewUserServiceClient)
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *grpcenv.ClientSession[userpb.UserServiceClient]) {
		// s.App is the client that protoc generates, without a wrapper.
		s.Wrap(s.App.GetUser(s.Context(), &userpb.GetUserRequest{Id: "1"})).
			Code(codes.OK).
			Check(grpcenv.ProtoEquals(&userpb.GetUserResponse{Name: "alice"}))
	})
	// #endregion
}

func TestGRPCNewServer_RegistersService(t *testing.T) {
	db := openTestDB()
	// #region grpc_new_server
	env, err := grpcenv.New(func(_ *testing.T, s *dokime.FactoryContext) *grpc.Server {
		srv := grpcenv.NewServer(s)
		userpb.RegisterUserServiceServer(srv, newUserServer(sqlstore.DB(s)))
		return srv
	}, sqlstore.WithDB(db))
	// #endregion
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *grpcenv.Session) {
		client := userpb.NewUserServiceClient(s.App.Conn)
		s.Wrap(client.GetUser(s.Context(), &userpb.GetUserRequest{Id: "1"})).Code(codes.OK)
	})
}

// #region grpc_response_ext
// ErrorInfoExt is a response extension. It works with each message type,
// and with unary responses and stream responses.
type ErrorInfoExt[Self grpcenv.ResponseMixin] struct {
	*grpcenv.ResponseBase[Self]
}

// Reason checks that the status has an ErrorInfo detail with the reason.
func (e *ErrorInfoExt[Self]) Reason(want string) Self {
	e.Response.T.Helper()
	if e.Chain.Failed() {
		return e.Owner
	}
	for _, d := range e.Response.Status.Details() {
		if info, ok := d.(*errdetails.ErrorInfo); ok && info.GetReason() == want {
			return e.Owner
		}
	}
	e.Chain.Derive("Reason").Failf("assert", "no ErrorInfo with reason %q", want)
	return e.Owner
}

// GRPCResp is the composite response type of the tests.
type GRPCResp struct {
	grpcenv.ResponseBase[*GRPCResp]

	ErrorInfoExt[*GRPCResp]
	jsonq.JSONExt[*GRPCResp]
}

// GRPCSession is the session of the tests. s.Wrap and s.GRPCUpstream return
// the response type *GRPCResp. s.App is the generated client.
type GRPCSession = grpcenv.ClientResponseSession[*GRPCResp, userpb.UserServiceClient]

// #endregion

func TestRPCsAs_UsesResponseExt(t *testing.T) {
	factory := func(*testing.T, *dokime.FactoryContext) *grpc.Server {
		srv := grpc.NewServer()
		userpb.RegisterUserServiceServer(srv, userServer{})
		return srv
	}
	// #region grpc_custom_env
	env, err := grpcenv.NewWithClientResponse[*GRPCResp](factory, userpb.NewUserServiceClient)
	// #endregion
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *GRPCSession) {
		// #region grpc_response_ext_use
		s.Wrap(s.App.GetUser(s.Context(), &userpb.GetUserRequest{Id: "banned"})).
			Code(codes.PermissionDenied).
			Reason("USER_BANNED")

		// JSON reads the protojson form of the message.
		s.Wrap(s.App.GetUser(s.Context(), &userpb.GetUserRequest{Id: "1"})).
			Code(codes.OK).
			Header("x-request-id", "r-1").
			JSON("name").String("alice")

		// To read the fields of the message, store it in a variable of the
		// generated type with As.
		var user *userpb.GetUserResponse
		s.Wrap(s.App.GetUser(s.Context(), &userpb.GetUserRequest{Id: "1"})).
			Code(codes.OK).
			As(&user)
		if user.GetName() != "alice" {
			t.Errorf("name = %q, want alice", user.GetName())
		}

		// To read a detail of the status, store it with DetailAs.
		var info *errdetails.ErrorInfo
		s.Wrap(s.App.GetUser(s.Context(), &userpb.GetUserRequest{Id: "banned"})).
			Code(codes.PermissionDenied).
			DetailAs(&info)
		if info.GetReason() != "USER_BANNED" {
			t.Errorf("reason = %q, want USER_BANNED", info.GetReason())
		}
		// #endregion
	})
}

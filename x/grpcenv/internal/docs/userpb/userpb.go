package userpb

import (
	"context"
	"errors"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// GetUserRequest replaces a generated request message.
type GetUserRequest struct {
	Id string //nolint:revive,staticcheck // This name is the same as in the generated code.
}

// GetUserResponse replaces a generated response message.
type GetUserResponse struct {
	Name string
}

// Reset implements proto.Message.
func (*GetUserResponse) Reset() {}

// String implements proto.Message.
func (*GetUserResponse) String() string { return "GetUserResponse" }

// ProtoReflect implements proto.Message.
func (*GetUserResponse) ProtoReflect() protoreflect.Message { return nil }

// UserServiceServer replaces the generated interface of the service
// implementation.
type UserServiceServer interface {
	GetUser(ctx context.Context, req *GetUserRequest) (*GetUserResponse, error)
}

// RegisterUserServiceServer replaces the generated function that registers the
// service.
func RegisterUserServiceServer(_ grpc.ServiceRegistrar, _ UserServiceServer) {}

// UserServiceClient replaces a generated client interface.
type UserServiceClient interface {
	GetUser(ctx context.Context, in *GetUserRequest, opts ...grpc.CallOption) (*GetUserResponse, error)
}

// NewUserServiceClient replaces the generated function that creates the client.
func NewUserServiceClient(_ grpc.ClientConnInterface) UserServiceClient {
	return userServiceClient{}
}

type userServiceClient struct{}

func (userServiceClient) GetUser(
	context.Context, *GetUserRequest, ...grpc.CallOption,
) (*GetUserResponse, error) {
	return nil, errors.New("userpb: docs stub is not callable")
}

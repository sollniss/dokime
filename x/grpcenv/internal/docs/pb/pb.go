package pb

import (
	"context"
	"errors"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/reflect/protoreflect"
)

var errStub = errors.New("pb: docs stub is not callable")

// ListItemsRequest replaces a generated request message.
type ListItemsRequest struct{}

// Item replaces a generated message.
type Item struct {
	Name string
}

// Reset implements proto.Message.
func (*Item) Reset() {}

// String implements proto.Message.
func (*Item) String() string { return "Item" }

// ProtoReflect implements proto.Message.
func (*Item) ProtoReflect() protoreflect.Message { return nil }

// UploadItemsResponse replaces a generated response message.
type UploadItemsResponse struct{}

// Reset implements proto.Message.
func (*UploadItemsResponse) Reset() {}

// String implements proto.Message.
func (*UploadItemsResponse) String() string { return "UploadItemsResponse" }

// ProtoReflect implements proto.Message.
func (*UploadItemsResponse) ProtoReflect() protoreflect.Message { return nil }

// Msg replaces a generated message.
type Msg struct {
	Text string
}

// Reply replaces a generated message.
type Reply struct {
	Text string
}

// Reset implements proto.Message.
func (*Reply) Reset() {}

// String implements proto.Message.
func (*Reply) String() string { return "Reply" }

// ProtoReflect implements proto.Message.
func (*Reply) ProtoReflect() protoreflect.Message { return nil }

// ItemServiceClient replaces a generated client interface with stream RPCs.
type ItemServiceClient interface {
	ListItems(
		ctx context.Context, in *ListItemsRequest, opts ...grpc.CallOption,
	) (grpc.ServerStreamingClient[Item], error)
	UploadItems(
		ctx context.Context, opts ...grpc.CallOption,
	) (grpc.ClientStreamingClient[Item, UploadItemsResponse], error)
	Chat(ctx context.Context, opts ...grpc.CallOption) (grpc.BidiStreamingClient[Msg, Reply], error)
}

// NewItemServiceClient replaces the generated function that creates the client.
func NewItemServiceClient(_ grpc.ClientConnInterface) ItemServiceClient {
	return itemServiceClient{}
}

type itemServiceClient struct{}

func (itemServiceClient) ListItems(
	context.Context, *ListItemsRequest, ...grpc.CallOption,
) (grpc.ServerStreamingClient[Item], error) {
	return nil, errStub
}

func (itemServiceClient) UploadItems(
	context.Context, ...grpc.CallOption,
) (grpc.ClientStreamingClient[Item, UploadItemsResponse], error) {
	return nil, errStub
}

func (itemServiceClient) Chat(
	context.Context, ...grpc.CallOption,
) (grpc.BidiStreamingClient[Msg, Reply], error) {
	return nil, errStub
}

package orderpb

import (
	"context"

	"google.golang.org/grpc"
)

// GetOrderRequest replaces a generated request message.
type GetOrderRequest struct{}

// GetOrderResponse replaces a generated response message.
type GetOrderResponse struct{}

// OrderServiceServer replaces the generated interface of the service
// implementation.
type OrderServiceServer interface {
	GetOrder(ctx context.Context, req *GetOrderRequest) (*GetOrderResponse, error)
}

// RegisterOrderServiceServer replaces the generated function that registers the
// service.
func RegisterOrderServiceServer(_ grpc.ServiceRegistrar, _ OrderServiceServer) {}

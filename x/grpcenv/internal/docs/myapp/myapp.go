package myapp

import (
	"context"
	"database/sql"

	"github.com/sollniss/dokime/x/grpcenv/internal/docs/orderpb"
	"github.com/sollniss/dokime/x/grpcenv/internal/docs/userpb"
)

// UserService is an empty implementation of userpb.UserServiceServer.
type UserService struct{}

// New returns an empty implementation of userpb.UserServiceServer. New does
// not use the *[sql.DB].
func New(_ *sql.DB) *UserService {
	return &UserService{}
}

// GetUser implements userpb.UserServiceServer.
func (*UserService) GetUser(context.Context, *userpb.GetUserRequest) (*userpb.GetUserResponse, error) {
	return &userpb.GetUserResponse{}, nil
}

// OrderService is an empty implementation of orderpb.OrderServiceServer.
type OrderService struct{}

// NewOrders returns an empty implementation of orderpb.OrderServiceServer.
// NewOrders does not use the *[sql.DB].
func NewOrders(_ *sql.DB) *OrderService {
	return &OrderService{}
}

// GetOrder implements orderpb.OrderServiceServer.
func (*OrderService) GetOrder(context.Context, *orderpb.GetOrderRequest) (*orderpb.GetOrderResponse, error) {
	return &orderpb.GetOrderResponse{}, nil
}

package grpcenv

import (
	"github.com/sollniss/dokime"
)

// FailureRenderer writes the part of a failure message about the failed RPC.
// The assertion chain appends this part to every assertion failure on a gRPC
// response.
type FailureRenderer interface {
	Render(r *Response) string
}

// FailureRendererFunc is a function type that implements [FailureRenderer].
type FailureRendererFunc func(r *Response) string

// Render calls the function.
func (f FailureRendererFunc) Render(r *Response) string { return f(r) }

// WithFailureRenderer registers a [FailureRenderer] for the gRPC responses of
// the environment, also for the RPCs to the fake upstreams. If you give nil,
// the responses use the default failure renderer. The option also works with
// an HTTP environment.
func WithFailureRenderer(r FailureRenderer) dokime.EnvironmentOption {
	return dokime.WithEnvValue(rendererValue{r: r})
}

type rendererValue struct {
	r FailureRenderer
}

// rendererOf returns the failure renderer of the environment of s, or nil.
func rendererOf(s *dokime.Core) FailureRenderer {
	if s == nil {
		return nil
	}
	v, _ := dokime.EnvValue[rendererValue](s)
	return v.r
}

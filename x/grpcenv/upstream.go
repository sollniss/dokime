// This file implements the fake gRPC upstreams. The client interceptors record
// the RPCs, not the network, so the record has the messages and the status.

package grpcenv

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/ext"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// upstreamOption is an option of this package for a fake upstream of
// [WithUpstream].
type upstreamOption struct {
	// name is the name of the function that created the option.
	name  string
	apply func(*upstreamConfig)
}

// ApplyUpstream implements [dokime.UpstreamOption]. It returns an error,
// because [WithUpstream] never calls it: a call means that the option is on
// an upstream that is not a gRPC upstream.
func (o upstreamOption) ApplyUpstream(*dokime.UpstreamConfig) error {
	return fmt.Errorf("grpcenv: %s: the option works only with grpcenv.WithUpstream", o.name)
}

// The upstream options of this package.
func _() {
	_ = []dokime.UpstreamOption{
		WithUpstreamServerOptions(),
		WithUpstreamDialOptions(),
	}
}

type upstreamConfig struct {
	serverOpts []grpc.ServerOption
	dialOpts   []grpc.DialOption
}

// WithUpstreamServerOptions gives [grpc.ServerOption] values to the gRPC
// server of the upstream, for interceptors or for the service configuration of
// the fake. The order of the interceptors is the same as for
// [WithServerOptions]. The option works only with [WithUpstream].
func WithUpstreamServerOptions(opts ...grpc.ServerOption) dokime.UpstreamOption {
	return upstreamOption{
		name:  "WithUpstreamServerOptions",
		apply: func(c *upstreamConfig) { c.serverOpts = append(c.serverOpts, opts...) },
	}
}

// WithUpstreamDialOptions gives [grpc.DialOption] values to the connection
// through which the application calls the upstream. The interceptors of this
// package run inside your interceptors. The option works only with
// [WithUpstream].
func WithUpstreamDialOptions(opts ...grpc.DialOption) dokime.UpstreamOption {
	return upstreamOption{
		name:  "WithUpstreamDialOptions",
		apply: func(c *upstreamConfig) { c.dialOpts = append(c.dialOpts, opts...) },
	}
}

// WithUpstream registers a fake gRPC upstream with the given name. The upstream
// serves the services that register adds. The connection to the upstream
// records its RPCs in the same call log as the HTTP calls. The server starts on the first call to
// [ConnFor] or [ClientFor] for this name and stops when the top-level test ends. As
// with [NewServer], each handler context holds the session that sent the RPC.
//
// The options are the upstream options of package dokime, for example
// [dokime.WithAliases], and the options of this package:
// [WithUpstreamServerOptions] and [WithUpstreamDialOptions].
func WithUpstream(
	name string,
	register func(grpc.ServiceRegistrar),
	opts ...dokime.UpstreamOption,
) dokime.EnvironmentOption {
	return dokime.EnvironmentOptionFunc(func(c *dokime.EnvironmentConfig) error {
		if register == nil {
			return fmt.Errorf("grpcenv: WithUpstream: register must not be nil for %q", name)
		}
		cfg := upstreamConfig{}
		// The options of the caller come after the default, so a WithMatcher
		// of the caller replaces the method patterns.
		regOpts := []dokime.UpstreamOption{
			dokime.WithMatcher(ParseMethodPattern),
		}
		for _, opt := range opts {
			if own, ok := opt.(upstreamOption); ok {
				own.apply(&cfg)
				continue
			}
			regOpts = append(regOpts, opt)
		}

		open := func(t *testing.T, uc *dokime.UpstreamContext) (*grpc.ClientConn, error) {
			root := dokime.CoreOf(uc.Session())
			// As in NewServer, the handlers of the fake get the session and
			// the span of the RPC. The contexts of the handlers end with the
			// test.
			srv := grpc.NewServer(append([]grpc.ServerOption{
				grpc.ChainUnaryInterceptor(sessionUnaryServerInterceptor(root, false)),
				grpc.ChainStreamInterceptor(sessionStreamServerInterceptor(root, false)),
			}, cfg.serverOpts...)...)
			register(srv)
			rr := &rpcRecorder{rec: uc.Recorder(), renderer: rendererOf(root)}
			rules := &ruleList{}
			// The session metadata interceptors are last, so the options of
			// the caller and the call log never see the session metadata.
			dialOpts := append(append([]grpc.DialOption{}, cfg.dialOpts...),
				grpc.WithChainUnaryInterceptor(recordUnary(rr, root, rules)),
				grpc.WithChainStreamInterceptor(recordStream(rr, root, rules)),
				grpc.WithChainUnaryInterceptor(sessionUnaryClientInterceptor()),
				grpc.WithChainStreamInterceptor(sessionStreamClientInterceptor()),
			)
			conn, err := startNetServer(t, root, uc.Name(), srv, dialOpts)
			if err != nil {
				return nil, err
			}
			ext.TreeValue(root, newUpstreamRules).set(conn, rules)
			return conn, nil
		}

		return dokime.WithUpstream(name, open, regOpts...).Apply(c)
	})
}

// ConnFor returns the client connection to the fake upstream with the given name.
// The first call for a name starts the upstream.
func ConnFor(s dokime.Session, name string) *grpc.ClientConn {
	core := dokime.CoreOf(s)
	core.Reporter().Helper()
	return core.Upstream[*grpc.ClientConn](name).Ref
}

// ClientFor creates a generated client for the fake upstream with the given name.
// ctor creates the client from the connection of [ConnFor].
func ClientFor[C any](
	s dokime.Session,
	name string,
	ctor func(grpc.ClientConnInterface) C,
) C {
	dokime.CoreOf(s).Reporter().Helper()
	return ctor(ConnFor(s, name))
}

// RPCKind is the arity of an RPC. An RPC is a unary RPC or a stream RPC.
type RPCKind string

const (
	// KindUnary is an RPC with 1 request and 1 response.
	KindUnary RPCKind = "unary"
	// KindStream is any stream RPC: a server stream, a client stream, or a
	// bidirectional stream.
	KindStream RPCKind = "stream"
)

// RPC is the exchange of a recorded gRPC call to an upstream. You get it from
// a [dokime.Call]. The connection to the upstream records 1 Call for each RPC,
// not for each stream message.
type RPC struct {
	// Method is the full method path, for example "/pay.Billing/Charge".
	Method string
	// Kind is [KindUnary] or [KindStream].
	Kind RPCKind
	// Request is the request message of a unary call. For a stream, Request
	// is nil.
	Request any
	// Response is the response message of a unary call. For a stream or
	// after an error, Response is nil.
	Response any
	// Sent and Received are the messages of a stream RPC, in order.
	Sent     []any
	Received []any
	// Status is the gRPC status at the end of the RPC. It is never nil.
	Status *status.Status

	// renderer is the failure renderer of the environment, or nil.
	renderer FailureRenderer
}

// DescribeDetail implements [dokime.CallDetail], so that a failed assertion on
// a set of RPCs shows the last RPC. The output is the same as for a failure
// on [RPCSetOf.Response]: the output of the [FailureRenderer] of
// [WithFailureRenderer], or the default output.
func (r *RPC) DescribeDetail(bool) string {
	return r.response(nil).dump()
}

// DescribeCall implements [dokime.CallDescriber], so that the failure messages
// describe recorded RPCs in gRPC terms.
func (r *RPC) DescribeCall() string {
	out := string(r.Kind) + " " + r.Method
	if r.Status != nil {
		out += " -> " + r.Status.Code().String()
	}
	if r.Kind == KindStream {
		out += fmt.Sprintf(" (sent %d, received %d)", len(r.Sent), len(r.Received))
	}
	return out
}

// CallStatus returns the code of the status of the RPC, for example
// "Unavailable". It implements [dokime.CallStatuser].
func (r *RPC) CallStatus() string {
	if r.Status == nil {
		return ""
	}
	return r.Status.Code().String()
}

// response returns the RPC as a [Response] with the test handle t.
func (r *RPC) response(t dokime.TestingT) *Response {
	resp := &Response{T: t, Method: r.Method, Status: r.Status, stream: r.Kind == KindStream, renderer: r.renderer}
	resp.Request, _ = r.Request.(proto.Message)
	if resp.stream {
		resp.Messages = slices.Grow(resp.Messages, len(r.Received))
		for _, m := range r.Received {
			msg, _ := m.(proto.Message)
			resp.Messages = append(resp.Messages, msg)
		}
	} else {
		resp.Message, _ = r.Response.(proto.Message)
	}
	return resp
}

// statusOf converts an RPC error into a status that is never nil.
func statusOf(err error) *status.Status {
	if err == nil {
		return okStatus
	}
	st, _ := status.FromError(err)
	if st == nil {
		st = okStatus
	}
	return st
}

// okStatus is the status of an RPC without an error. All records share it,
// because a [status.Status] has no methods that change it.
//
//nolint:gochecknoglobals // An immutable value.
var okStatus = status.New(codes.OK, "")

// rpcRecorder records the RPCs to 1 fake upstream.
type rpcRecorder struct {
	rec *dokime.Recorder
	// renderer is the failure renderer of the environment, or nil.
	renderer FailureRenderer
}

// record records a Call for the RPC with the operation op from
// [dokime.Recorder.StartCall]. The context of op tells the span of the RPC.
func (rr *rpcRecorder) record(op dokime.CallOp, r *RPC, err error) {
	r.renderer = rr.renderer
	// Only the code codes.Unknown sets Call.Err: an error without a gRPC
	// status, or a handler that returns that code. Connection failures have
	// the code codes.Unavailable.
	var callErr error
	if err != nil && r.Status.Code() == codes.Unknown {
		callErr = err
	}
	op.End(dokime.Call{
		Op:       string(r.Kind),
		Route:    r.Method,
		Err:      callErr,
		Exchange: r,
	})
}

func recordUnary(rr *rpcRecorder, root *dokime.Core, rules *ruleList) grpc.UnaryClientInterceptor {
	return func(
		ctx context.Context, method string, req, reply any,
		cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption,
	) error {
		op := rr.rec.StartCall(ctx, dokime.CallStart{Protocol: "grpc"})
		var err error
		if rs := rules.snapshot(); len(rs) == 0 {
			err = invoker(ctx, method, req, reply, cc, opts...)
		} else {
			err = answerUnary(ctx, dokime.CoreOf(ext.RequestSession(ctx, root)), rs, method, req, reply,
				func(ctx context.Context, req, reply any) error {
					return invoker(ctx, method, req, reply, cc, opts...)
				})
		}
		r := &RPC{
			Method:  method,
			Kind:    KindUnary,
			Request: snapshot(req),
			Status:  statusOf(err),
		}
		if err == nil {
			r.Response = snapshot(reply)
		}
		rr.record(op, r, err)
		return err
	}
}

// snapshot returns a copy of a proto message for the call log, because the
// application can change its message after the call.
func snapshot(m any) any {
	if pm, ok := m.(proto.Message); ok {
		return proto.Clone(pm)
	}
	return m
}

// recordStream records each stream RPC as 1 Call, when the stream ends.
// [dokime.CallSet.Count] thus counts RPCs, not messages.
func recordStream(rr *rpcRecorder, root *dokime.Core, rules *ruleList) grpc.StreamClientInterceptor {
	return func(
		ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn,
		method string, streamer grpc.Streamer, opts ...grpc.CallOption,
	) (grpc.ClientStream, error) {
		// The call starts with the stream and ends with the stream.
		op := rr.rec.StartCall(ctx, dokime.CallStart{Protocol: "grpc"})
		if err := streamRuleError(dokime.CoreOf(ext.RequestSession(ctx, root)), rules.snapshot(), method); err != nil {
			rr.record(op, &RPC{Method: method, Kind: KindStream, Status: statusOf(err)}, err)
			return nil, err
		}
		cs, err := streamer(ctx, desc, cc, method, opts...)
		if err != nil {
			r := &RPC{Method: method, Kind: KindStream, Status: statusOf(err)}
			rr.record(op, r, err)
			return nil, err
		}
		rs := &recordingStream{
			ClientStream:  cs,
			ctx:           ctx,
			op:            op,
			rr:            rr,
			rpc:           &RPC{Method: method, Kind: KindStream, Status: statusOf(nil)},
			serverStreams: desc.ServerStreams,
		}
		// An application can end a stream with its context and never call
		// RecvMsg again. The gRPC client then ends the stream with the error
		// of the context, so the stream records the RPC with that status.
		rs.mu.Lock()
		rs.stop = context.AfterFunc(ctx, func() {
			rs.finish(status.FromContextError(ctx.Err()).Err())
		})
		rs.mu.Unlock()
		return rs, nil
	}
}

// recordingStream records the RPC once, when the stream ends.
type recordingStream struct {
	grpc.ClientStream

	// ctx is the context that the application opened the stream with.
	ctx context.Context
	// op is the call of the stream. finish ends it.
	op  dokime.CallOp
	rr  *rpcRecorder
	mu  sync.Mutex
	rpc *RPC
	// serverStreams is false for a client stream. Then the 1 message of the
	// server ends the stream, so Recv never returns [io.EOF].
	serverStreams bool
	// done is true after the stream recorded the RPC. After done, the stream
	// does not change the RPC, because the test reads it.
	done bool
	// stop removes the function that records the RPC at the end of the
	// context.
	stop func() bool
}

func (s *recordingStream) SendMsg(m any) error {
	err := s.ClientStream.SendMsg(m)
	if err == nil {
		s.mu.Lock()
		if !s.done {
			s.rpc.Sent = append(s.rpc.Sent, snapshot(m))
		}
		s.mu.Unlock()
		return nil
	}
	// After the server ended the stream, Send returns io.EOF. The real status
	// comes from Recv, which records the RPC.
	if !errors.Is(err, io.EOF) {
		s.finish(err)
	}
	return err
}

func (s *recordingStream) RecvMsg(m any) error {
	err := s.ClientStream.RecvMsg(m)
	switch {
	case err == nil:
		s.mu.Lock()
		if !s.done {
			s.rpc.Received = append(s.rpc.Received, snapshot(m))
		}
		s.mu.Unlock()
		if !s.serverStreams {
			s.finish(nil)
		}
	case errors.Is(err, io.EOF):
		s.finish(nil)
	default:
		s.finish(err)
	}
	return err
}

func (s *recordingStream) finish(err error) {
	s.mu.Lock()
	if s.done {
		s.mu.Unlock()
		return
	}
	s.done = true
	if err != nil {
		s.rpc.Status = statusOf(err)
	}
	rpc, stop := s.rpc, s.stop
	s.mu.Unlock()
	if stop != nil {
		stop()
	}
	s.rr.record(s.op, rpc, err)
}

// ParseMethodPattern creates a [dokime.CallMatcher] from a gRPC method pattern.
//
// The valid forms are below. An optional first word "unary" or "stream"
// limits the arity of the RPC. The first word "*" selects all arities:
//
//	/pay.Billing/Charge        one method
//	/pay.Billing/*             every method of one service
//	*                          every RPC
//	unary /pay.Billing/Charge  that method, unary only
func ParseMethodPattern(pattern string) (dokime.CallMatcher, error) {
	raw := strings.TrimSpace(pattern)
	if raw == "" {
		return nil, errors.New("grpcenv: empty method pattern")
	}

	kind := ""
	if head, rest, ok := strings.Cut(raw, " "); ok {
		switch head {
		case string(KindUnary), string(KindStream):
			kind, raw = head, strings.TrimSpace(rest)
		case "*":
			raw = strings.TrimSpace(rest)
		default:
			return nil, fmt.Errorf(
				"grpcenv: invalid method pattern %q: leading token must be "+
					"%q, %q or %q", pattern, KindUnary, KindStream, "*",
			)
		}
	}

	if raw == "*" {
		return methodMatcher{pattern: pattern, kind: kind, all: true}, nil
	}
	if !strings.HasPrefix(raw, "/") {
		return nil, fmt.Errorf(
			"grpcenv: invalid method pattern %q: method must start with %q or be %q",
			pattern, "/", "*",
		)
	}
	if prefix, ok := strings.CutSuffix(raw, "/*"); ok {
		return methodMatcher{pattern: pattern, kind: kind, prefix: prefix + "/"}, nil
	}
	return methodMatcher{pattern: pattern, kind: kind, method: raw}, nil
}

type methodMatcher struct {
	pattern string
	kind    string
	method  string
	prefix  string
	all     bool
}

func (m methodMatcher) MatchCall(c *dokime.Call) bool {
	// Select only gRPC Calls, because all protocols share the recorder.
	if _, ok := dokime.ExchangeOf[*RPC](c); !ok {
		return false
	}
	if m.kind != "" && c.Op != m.kind {
		return false
	}
	switch {
	case m.all:
		return true
	case m.prefix != "":
		return strings.HasPrefix(c.Route, m.prefix)
	default:
		return c.Route == m.method
	}
}

func (m methodMatcher) String() string { return m.pattern }

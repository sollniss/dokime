package grpcenv

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/ext"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/proto"
)

// App is the app value of a gRPC environment. If you use
// [New], s.App is an App.
type App struct {
	// Conn is the in-process client connection. Use Conn to create generated
	// clients:
	//
	//	client := mypb.NewMyServiceClient(s.App.Conn)
	Conn *grpc.ClientConn
}

// Session is the session of a test in a gRPC environment from [New].
// It gets s.Wrap and s.GRPCUpstream from [RPCsAs] with the response type
// [*DefaultResponse].
type Session struct {
	dokime.SessionBase[*Session]
	RPCsAs[*DefaultResponse]

	App *App
}

// ClientSession is the session of a test in a gRPC environment from
// [NewWithClient]. C is the type of the generated client, for
// example userpb.UserServiceClient.
type ClientSession[C any] struct {
	dokime.SessionBase[*ClientSession[C]]
	RPCsAs[*DefaultResponse]

	App C
}

// ResponseSession is the session of a test in a gRPC environment from
// [NewWithResponse]. It is [Session] with the response type R of your own, so
// s.Wrap and s.GRPCUpstream return R.
type ResponseSession[R ResponseMixin] struct {
	dokime.SessionBase[*ResponseSession[R]]
	RPCsAs[R]

	App *App
}

// ClientResponseSession is the session of a test in a gRPC environment from
// [NewWithClientResponse]. It is [ClientSession] with the response type R of
// your own, so s.Wrap and s.GRPCUpstream return R.
type ClientResponseSession[R ResponseMixin, C any] struct {
	dokime.SessionBase[*ClientResponseSession[R, C]]
	RPCsAs[R]

	App C
}

// Environment is the environment type that creates [*Session] values.
type Environment = dokime.EnvironmentOf[*Session]

// New creates a gRPC test environment in which s.App is an [App]. The factory
// returns the *[grpc.Server] of the application. The environment serves the
// server in the process. Each test creates its clients from s.App.Conn.
func New(
	factory func(t *testing.T, c *dokime.FactoryContext) *grpc.Server,
	opts ...dokime.EnvironmentOption,
) (*Environment, error) {
	return NewCustom(factory,
		func(_ *testing.T, _ *dokime.FactoryContext, conn *grpc.ClientConn) *Session {
			return &Session{App: &App{Conn: conn}}
		},
		opts...,
	)
}

// NewWithClient is like [New], but s.App is the client of type C that
// clientCtor creates from the connection. If the application has only 1
// service, use NewWithClient.
func NewWithClient[C any](
	factory func(t *testing.T, c *dokime.FactoryContext) *grpc.Server,
	clientCtor func(c grpc.ClientConnInterface) C,
	opts ...dokime.EnvironmentOption,
) (*dokime.EnvironmentOf[*ClientSession[C]], error) {
	return NewCustom(factory,
		func(_ *testing.T, _ *dokime.FactoryContext, conn *grpc.ClientConn) *ClientSession[C] {
			return &ClientSession[C]{App: clientCtor(conn)}
		},
		opts...,
	)
}

// NewWithResponse is like [New], but s.Wrap and s.GRPCUpstream return the
// response type R of your own. If R does not embed [ResponseBase] correctly,
// NewWithResponse returns an error.
func NewWithResponse[R ResponseMixin](
	factory func(t *testing.T, c *dokime.FactoryContext) *grpc.Server,
	opts ...dokime.EnvironmentOption,
) (*dokime.EnvironmentOf[*ResponseSession[R]], error) {
	if err := checkResponse[R](); err != nil {
		return nil, err
	}
	return NewCustom(factory,
		func(_ *testing.T, _ *dokime.FactoryContext, conn *grpc.ClientConn) *ResponseSession[R] {
			return &ResponseSession[R]{App: &App{Conn: conn}}
		},
		opts...,
	)
}

// NewWithClientResponse is like [NewWithClient], but s.Wrap and s.GRPCUpstream
// return the response type R of your own. Go infers the client type C from
// clientCtor. If R does not embed [ResponseBase] correctly,
// NewWithClientResponse returns an error.
func NewWithClientResponse[R ResponseMixin, C any](
	factory func(t *testing.T, c *dokime.FactoryContext) *grpc.Server,
	clientCtor func(c grpc.ClientConnInterface) C,
	opts ...dokime.EnvironmentOption,
) (*dokime.EnvironmentOf[*ClientResponseSession[R, C]], error) {
	if err := checkResponse[R](); err != nil {
		return nil, err
	}
	return NewCustom(factory,
		func(_ *testing.T, _ *dokime.FactoryContext, conn *grpc.ClientConn) *ClientResponseSession[R, C] {
			return &ClientResponseSession[R, C]{App: clientCtor(conn)}
		},
		opts...,
	)
}

// NewCustom creates a gRPC test environment with a session type of your own,
// which usually embeds [RPCsAs]. newSession creates the session from the
// client connection. Leave SessionBase and the mixins at their zero values,
// because the environment sets them.
func NewCustom[S dokime.SessionPointer[T], T any](
	factory func(t *testing.T, c *dokime.FactoryContext) *grpc.Server,
	newSession func(t *testing.T, c *dokime.FactoryContext, conn *grpc.ClientConn) S,
	opts ...dokime.EnvironmentOption,
) (*dokime.EnvironmentOf[S], error) {
	return dokime.NewCustomEnvironment(
		func(t *testing.T, c *dokime.FactoryContext) S {
			return newSession(t, c, Serve(c, factory(t, c)))
		},
		opts...,
	)
}

// WithDialOptions adds [grpc.DialOption] values to the client connection of
// [Serve]. If a test serves no gRPC app, the option fails the test.
func WithDialOptions(opts ...grpc.DialOption) dokime.EnvironmentOption {
	return dokime.EnvironmentOptionFunc(func(c *dokime.EnvironmentConfig) error {
		cfg := ext.Config[envConfig](c)
		cfg.dialOpts = append(cfg.dialOpts, opts...)
		return ext.AddPart(c, optionsPart())
	})
}

// The options of type [dokime.EnvironmentOption] that this package adds. The
// compiler checks this list.
func _() {
	_ = []dokime.EnvironmentOption{
		WithDialOptions(),
		WithoutSessionMetadata(),
		WithDetachedServerContext(),
	}
}

// envConfig comes from ext.Config, so the options work in every environment.
type envConfig struct {
	dialOpts              []grpc.DialOption
	noSessionMetadata     bool
	detachedServerContext bool
}

type optionsPartKey struct{}

// served records whether [Serve] ran in a session tree and whether it served
// a server created by [NewServer].
type served struct {
	done          atomic.Bool
	sessionServer atomic.Bool
}

func newServed(*dokime.Core) *served { return &served{} }

// optionsPart fails the test if the test serves no gRPC app, because only
// [Serve] and [NewServer] read the options. Without the part, an option
// silently does nothing. Only [NewServer] reads [WithDetachedServerContext],
// so the part also fails a test with that option and without NewServer.
func optionsPart() ext.Part {
	return ext.Part{
		Key: optionsPartKey{},
		Start: func(s *dokime.Core) error {
			t := s.T()
			t.Cleanup(func() {
				if t.Skipped() {
					return
				}
				state := ext.TreeValue(s, newServed)
				if !state.done.Load() {
					t.Errorf("grpcenv: WithDialOptions, WithoutSessionMetadata, and " +
						"WithDetachedServerContext have no effect: " +
						"the test served no gRPC app; create the environment with an environment " +
						"function of grpcenv, or call grpcenv.Serve in the factory")
					return
				}
				if cfg, _ := dokime.EnvValue[*envConfig](s); cfg != nil && cfg.detachedServerContext &&
					!state.sessionServer.Load() {
					t.Errorf("grpcenv: WithDetachedServerContext has no effect: " +
						"the test served no server of grpcenv.NewServer; " +
						"create the server with grpcenv.NewServer in the factory, not with grpc.NewServer")
				}
			})
			return nil
		},
	}
}

// dialOptions returns the dial options of the client connection to the app.
//
// The interceptors that capture the RPCs are first, so they see the reply and
// the error of the generated client. The session metadata interceptors come
// after the options from [WithDialOptions], so those options never see the
// session metadata. The client sends the session metadata only to a server of
// [NewServer], see sessionServers.
func dialOptions(s *dokime.Core, sessionServer bool) []grpc.DialOption {
	dialOpts := []grpc.DialOption{
		grpc.WithChainUnaryInterceptor(captureUnaryClientInterceptor()),
		grpc.WithChainStreamInterceptor(captureStreamClientInterceptor()),
	}
	cfg, _ := dokime.EnvValue[*envConfig](s)
	if cfg != nil {
		dialOpts = append(dialOpts, cfg.dialOpts...)
	}
	if sessionServer && (cfg == nil || !cfg.noSessionMetadata) {
		dialOpts = append(dialOpts,
			grpc.WithChainUnaryInterceptor(sessionUnaryClientInterceptor()),
			grpc.WithChainStreamInterceptor(sessionStreamClientInterceptor()),
		)
	}
	return dialOpts
}

// Serve serves the gRPC server of the application in the process and returns
// a client connection to the server. If 1 application instance serves HTTP
// and gRPC, call Serve in the factory of the other package. The server stops
// when the test of s ends. If the server does not start, Serve fails the test
// and stops it.
func Serve(s dokime.Session, srv *grpc.Server) *grpc.ClientConn {
	core := dokime.CoreOf(s)
	t := core.T()
	t.Helper()
	sessionServer := isSessionServer(srv)
	state := ext.TreeValue(core, newServed)
	state.done.Store(true)
	if sessionServer {
		state.sessionServer.Store(true)
	}
	return startServer(t, core, srv, dialOptions(core, sessionServer))
}

// stopTimeout limits the time that the cleanup waits for [grpc.Server.Stop].
// After this time, the goroutines of the server continue after the test ends.
var stopTimeout = 5 * time.Second //nolint:gochecknoglobals // Tests can change this time limit.

func startServer(
	t *testing.T,
	s *dokime.Core,
	srv *grpc.Server,
	dialOpts []grpc.DialOption,
) *grpc.ClientConn {
	conn, err := startNetServer(t, s, "", srv, dialOpts)
	if err != nil {
		t.Fatalf("grpcenv: %v", err)
	}
	return conn
}

// startNetServer serves srv on the endpoint name of the network of the session
// tree and dials a client connection to it. It returns the error and does not
// fail the test, because a fake upstream runs inside the open function of an
// upstream. The endpoint of the application has no name.
func startNetServer(
	t *testing.T,
	s *dokime.Core,
	name string,
	srv *grpc.Server,
	dialOpts []grpc.DialOption,
) (*grpc.ClientConn, error) {
	lis, err := ext.NetworkFor(s).Listen(name)
	if err != nil {
		return nil, err
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(lis) }()

	// Register the cleanup before the dial. If the dial fails, the cleanup
	// still stops the server, so the Serve goroutine and the listener end with
	// the test.
	t.Cleanup(func() {
		stopped := stopServer(t, srv)
		_ = lis.Close()
		if !stopped {
			// While Stop blocks, Serve cannot return, so a read from serveErr
			// also blocks the cleanup.
			return
		}
		// After Stop, Serve returns nil. Without this log, another error shows
		// only as RPC errors with the code codes.Unavailable.
		if serr := <-serveErr; serr != nil {
			t.Logf("grpcenv: server Serve returned an error: %v", serr)
		}
	})

	target := name
	if target == "" {
		target = "app"
	}
	conn, err := grpc.NewClient(
		"passthrough:///"+target,
		append([]grpc.DialOption{
			grpc.WithContextDialer(func(ctx context.Context, addr string) (net.Conn, error) {
				return lis.Dial(ctx, "tcp", addr)
			}),
			grpc.WithTransportCredentials(insecure.NewCredentials()),
		}, dialOpts...)...,
	)
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", target, err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	return conn, nil
}

// stopServer stops the server with Stop and reports whether Stop completed
// within stopTimeout.
//
// stopServer does not use GracefulStop, because GracefulStop waits for each
// handler. A handler that ignores its context then blocks the cleanup until
// the timeout of the go test command stops all tests of the package. The
// timeout is for a server with grpc.WaitForHandlers(true), because then Stop
// also waits.
func stopServer(t *testing.T, srv *grpc.Server) bool {
	done := make(chan struct{})
	go func() {
		srv.Stop()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(stopTimeout):
		t.Logf("grpcenv: server Stop did not finish within %s (a handler is "+
			"likely ignoring its context and the server waits for handlers); "+
			"abandoning the server goroutines", stopTimeout)
		return false
	}
}

func wrapAs[R ResponseMixin](t dokime.TestingT, resp proto.Message, err error) R {
	t.Helper()
	return wrapWith[R](t, resp, err, nil)
}

// wrapWith is [wrapAs] with a function that adds the data of the RPC to the
// record. fill can be nil.
func wrapWith[R ResponseMixin](t dokime.TestingT, resp proto.Message, err error, fill func(*Response)) R {
	t.Helper()
	rec := newRecord(t, resp, err)
	if fill != nil {
		fill(rec)
	}
	return bindResponse[R](rec, newResponseChain(rec))
}

// Functions for stream RPCs
//
// The type argument of a generated grpc-go stream interface is the struct type,
// for example MyResponse. Only *MyResponse implements proto.Message, so a type
// parameter with the constraint proto.Message cannot take the named grpc type.
// The stream functions take an inline interface, for example
// interface{ Recv() (T, error) }, so Go infers T as *MyResponse.
//
// The type constraint of the request type is any, because the wrappers only
// give request messages to Send.

func wrapServerStreamAs[R ResponseMixin, T proto.Message](
	t dokime.TestingT,
	stream interface{ Recv() (T, error) },
	err error,
	renderer FailureRenderer,
) R {
	t.Helper()
	var rec *Response
	if err != nil {
		rec = newStreamRecord(t, statusOf(err))
	} else {
		rec = drainStream(t, stream.Recv)
		describeStream(rec, stream)
	}
	rec.renderer = renderer
	return bindResponse[R](rec, newResponseChain(rec))
}

// drainStream collects the messages of recv in a record. The error [io.EOF]
// gives the code codes.OK.
func drainStream[T proto.Message](t dokime.TestingT, recv func() (T, error)) *Response {
	t.Helper()
	rec := &Response{T: t, Messages: []proto.Message{}, stream: true}
	for {
		msg, err := recv()
		if errors.Is(err, io.EOF) {
			rec.Status = statusOf(nil)
			return rec
		}
		if err != nil {
			rec.Status = statusOf(err)
			return rec
		}
		rec.Messages = append(rec.Messages, msg)
	}
}

// ClientStreamOf wraps a client stream that [RPCsAs.WrapClientStream]
// creates. R is the response type that CloseAndRecv returns. [ClientStream] is
// the wrapper with the response type [*DefaultResponse].
type ClientStreamOf[Req any, Res proto.Message, R ResponseMixin] struct {
	stream interface {
		Send(*Req) error
		CloseAndRecv() (Res, error)
	}
	t dokime.TestingT
	// renderer can be nil.
	renderer FailureRenderer
	// openErr is the error of the open call, or an error for a nil stream. If
	// openErr is not nil, the wrapper never uses the stream.
	openErr error
	// openErrObserved is true after CloseAndRecv returned the status of
	// openErr. If it stays false, a cleanup fails the test.
	openErrObserved bool
}

// ClientStream is the client stream wrapper with the response type
// [*DefaultResponse].
type ClientStream[Req any, Res proto.Message] = ClientStreamOf[Req, Res, *DefaultResponse]

func wrapClientStreamAs[R ResponseMixin, Req any, Res proto.Message](
	t dokime.TestingT,
	tt *testing.T,
	renderer FailureRenderer,
	stream interface {
		Send(*Req) error
		CloseAndRecv() (Res, error)
	},
	err error,
) *ClientStreamOf[Req, Res, R] {
	t.Helper()
	if err == nil && stream == nil {
		err = errors.New("nil stream")
	}
	if err != nil {
		c := &ClientStreamOf[Req, Res, R]{t: t, renderer: renderer, openErr: err}
		tt.Cleanup(func() {
			if !c.openErrObserved {
				tt.Errorf("grpcenv: client stream open failed with %v, but the error "+
					"was never asserted (call CloseAndRecv and check its status)", err)
			}
		})
		return c
	}
	return &ClientStreamOf[Req, Res, R]{stream: stream, t: t, renderer: renderer}
}

// Send sends a message on the stream. Send returns the stream, so that you can
// call more methods on it. If the stream did not open, Send has no effect.
func (c *ClientStreamOf[Req, Res, R]) Send(req *Req) *ClientStreamOf[Req, Res, R] {
	c.t.Helper()
	if c.openErr != nil {
		return c
	}
	// After the server ended the stream, Send returns io.EOF. CloseAndRecv
	// then returns the status of the stream.
	if err := c.stream.Send(req); err != nil && !errors.Is(err, io.EOF) {
		c.t.Errorf("grpcenv: send on client stream: %v", err)
	}
	return c
}

// CloseAndRecv closes the send side of the stream and receives the response
// as an R value, so that all unary assertion methods apply. If the stream did
// not open, CloseAndRecv returns a response that holds the status of the
// error.
func (c *ClientStreamOf[Req, Res, R]) CloseAndRecv() R {
	c.t.Helper()
	if c.openErr != nil {
		c.openErrObserved = true
		var zero Res
		return wrapWith[R](c.t, zero, c.openErr, c.describe)
	}
	resp, err := c.stream.CloseAndRecv()
	return wrapWith[R](c.t, resp, err, c.describe)
}

// BidiStreamOf wraps a bidirectional stream. It has the methods Send and
// Expect for each step, and DrainAndClose to end the stream. R is the response
// type that Expect and DrainAndClose return. [BidiStream] is the wrapper with
// the response type [*DefaultResponse]. Create a BidiStreamOf with
// [RPCsAs.WrapBidiStream].
type BidiStreamOf[Req any, Res proto.Message, R ResponseMixin] struct {
	stream interface {
		Send(*Req) error
		Recv() (Res, error)
		CloseSend() error
	}
	t dokime.TestingT
	// renderer can be nil.
	renderer FailureRenderer
	// openErr is the error of the open call, or an error for a nil stream. If
	// openErr is not nil, the wrapper never uses the stream.
	openErr error
	// openErrObserved is true after DrainAndClose returned the status of
	// openErr. If it stays false, a cleanup fails the test.
	openErrObserved bool
}

// BidiStream is the bidirectional stream wrapper with the response type
// [*DefaultResponse].
type BidiStream[Req any, Res proto.Message] = BidiStreamOf[Req, Res, *DefaultResponse]

func wrapBidiStreamAs[R ResponseMixin, Req any, Res proto.Message](
	t dokime.TestingT,
	tt *testing.T,
	renderer FailureRenderer,
	stream interface {
		Send(*Req) error
		Recv() (Res, error)
		CloseSend() error
	},
	err error,
) *BidiStreamOf[Req, Res, R] {
	t.Helper()
	if err == nil && stream == nil {
		err = errors.New("nil stream")
	}
	if err != nil {
		b := &BidiStreamOf[Req, Res, R]{t: t, renderer: renderer, openErr: err}
		tt.Cleanup(func() {
			if !b.openErrObserved {
				tt.Errorf("grpcenv: bidi stream open failed with %v, but the error "+
					"was never asserted (call DrainAndClose and check its status)", err)
			}
		})
		return b
	}
	return &BidiStreamOf[Req, Res, R]{stream: stream, t: t, renderer: renderer}
}

// Send sends a message on the stream. Send returns the stream, so that you can
// call more methods on it. If the stream did not open, Send has no effect.
func (b *BidiStreamOf[Req, Res, R]) Send(req *Req) *BidiStreamOf[Req, Res, R] {
	b.t.Helper()
	if b.openErr != nil {
		return b
	}
	// After the server ended the stream, Send returns io.EOF. Expect and
	// DrainAndClose then return the status of the stream.
	if err := b.stream.Send(req); err != nil && !errors.Is(err, io.EOF) {
		b.t.Errorf("grpcenv: send on bidi stream: %v", err)
	}
	return b
}

// Expect receives the next message of the stream as an R value. Expect fails
// the test if the stream returns an error or ends before a message arrives.
// To test the status at the end of the stream, use
// [BidiStreamOf.DrainAndClose]. If the stream did not open, Expect does not
// fail the test. The response then holds the status of the error.
func (b *BidiStreamOf[Req, Res, R]) Expect() R {
	b.t.Helper()
	var zero Res
	if b.openErr != nil {
		return wrapWith[R](b.t, zero, b.openErr, b.describe)
	}
	msg, err := b.stream.Recv()
	if err == nil {
		return wrapWith[R](b.t, msg, nil, b.describe)
	}
	// The function status.FromError converts io.EOF into the code codes.Unknown,
	// which does not say what occurred.
	if errors.Is(err, io.EOF) {
		resp := wrapWith[R](b.t, zero, nil, b.describe)
		_, chain := resp.record()
		chain.Derive("Expect").Failf("recv", "the server closed the stream before it sent a message")
		return resp
	}
	resp := wrapWith[R](b.t, zero, err, b.describe)
	rec, chain := resp.record()
	chain.Derive("Expect").Failf("recv", "the stream failed with %v: %s",
		rec.Status.Code(), rec.Status.Message())
	return resp
}

// DrainAndClose closes the send side of the stream and reads the rest of the
// messages into an R value. If the stream did not open, DrainAndClose returns
// a response that holds the status of the error.
func (b *BidiStreamOf[Req, Res, R]) DrainAndClose() R {
	b.t.Helper()
	var rec *Response
	if b.openErr != nil {
		b.openErrObserved = true
		rec = newStreamRecord(b.t, statusOf(b.openErr))
	} else {
		if err := b.stream.CloseSend(); err != nil {
			b.t.Errorf("grpcenv: close bidi stream send side: %v", err)
		}
		rec = drainStream(b.t, b.stream.Recv)
	}
	b.describe(rec)
	return bindResponse[R](rec, newResponseChain(rec))
}

// describe adds the method, the metadata, and the failure renderer of the
// stream to a record. If the stream did not open, describe adds only the
// failure renderer.
func (c *ClientStreamOf[Req, Res, R]) describe(rec *Response) {
	describeStream(rec, c.stream)
	rec.renderer = c.renderer
}

func (b *BidiStreamOf[Req, Res, R]) describe(rec *Response) {
	describeStream(rec, b.stream)
	rec.renderer = b.renderer
}

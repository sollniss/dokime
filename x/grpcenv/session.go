package grpcenv

import (
	"context"
	"runtime"
	"sync"
	"weak"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/ext"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

// sessionMetadataKey is the key of the metadata that holds the ID of the
// session that sends the RPC. The client adds the metadata inside your client
// interceptors. [NewServer] removes it before your server code runs.
const sessionMetadataKey = "dokime-session"

// spanMetadataKey is the key of the metadata that holds the ID of the
// [dokime.Span] of the RPC context. It has the rules of sessionMetadataKey.
const spanMetadataKey = "dokime-span"

// withSessionMetadata adds the IDs of the session and of the span of ctx to
// the outgoing metadata.
func withSessionMetadata(ctx context.Context) context.Context {
	id, spanID := ext.IDs(ctx)
	if id == "" {
		return ctx
	}
	// 1 call with both pairs allocates less than 2 calls.
	if spanID != "" {
		return metadata.AppendToOutgoingContext(ctx, sessionMetadataKey, id, spanMetadataKey, spanID)
	}
	return metadata.AppendToOutgoingContext(ctx, sessionMetadataKey, id)
}

func sessionUnaryClientInterceptor() grpc.UnaryClientInterceptor {
	return func(
		ctx context.Context, method string, req, reply any,
		cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption,
	) error {
		return invoker(withSessionMetadata(ctx), method, req, reply, cc, opts...)
	}
}

func sessionStreamClientInterceptor() grpc.StreamClientInterceptor {
	return func(
		ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn,
		method string, streamer grpc.Streamer, opts ...grpc.CallOption,
	) (grpc.ClientStream, error) {
		return streamer(withSessionMetadata(ctx), desc, cc, method, opts...)
	}
}

// WithoutSessionMetadata disables the session metadata, so each RPC has
// exactly the bytes that the test sends. The handlers then get no session in
// their context, so [dokime.NewSlogHandler] attributes each log record to the
// deepest sub-session that runs at that time.
func WithoutSessionMetadata() dokime.EnvironmentOption {
	return dokime.EnvironmentOptionFunc(func(c *dokime.EnvironmentConfig) error {
		ext.Config[envConfig](c).noSessionMetadata = true
		return ext.AddPart(c, optionsPart())
	})
}

// ServerOption is an option of [NewServer].
type ServerOption interface {
	applyServer(c *serverConfig)
}

// Option is a [ServerOption] that is also a [dokime.EnvironmentOption]. You
// can give it to [NewServer] and to every function that creates an
// environment. An environment applies the option to every server of
// [NewServer] in the environment.
type Option interface {
	ServerOption
	dokime.EnvironmentOption
}

// The options of type [ServerOption].
func _() {
	_ = []ServerOption{
		WithServerOptions(),
		WithDetachedServerContext(),
	}
}

// The options of type [Option].
func _() {
	_ = []Option{
		WithDetachedServerContext(),
	}
}

// serverOption is a [ServerOption] that only [NewServer] accepts.
type serverOption func(*serverConfig)

func (o serverOption) applyServer(c *serverConfig) { o(c) }

// detachedOption is the option of [WithDetachedServerContext].
type detachedOption struct{}

// Apply implements [dokime.EnvironmentOption].
func (detachedOption) Apply(c *dokime.EnvironmentConfig) error {
	ext.Config[envConfig](c).detachedServerContext = true
	return ext.AddPart(c, optionsPart())
}

func (detachedOption) applyServer(c *serverConfig) { c.detachedContext = true }

type serverConfig struct {
	detachedContext bool
	grpcOpts        []grpc.ServerOption
}

// WithServerOptions gives [grpc.ServerOption] values to the [grpc.NewServer]
// call inside [NewServer].
//
// Interceptors from [grpc.ChainUnaryInterceptor] and
// [grpc.ChainStreamInterceptor] run after the interceptors of [NewServer], so
// their context holds the session. Interceptors from [grpc.UnaryInterceptor]
// and [grpc.StreamInterceptor] run first. Their context has no session yet.
func WithServerOptions(opts ...grpc.ServerOption) ServerOption {
	return serverOption(func(c *serverConfig) { c.grpcOpts = append(c.grpcOpts, opts...) })
}

// WithDetachedServerContext gives the handlers a detached server context.
// The end of the test then does not cancel the RPC contexts. See
// [github.com/sollniss/dokime/httpenv.WithDetachedServerContext] for when to
// use it. Give it to [NewServer] for 1 server, or to the environment for
// every server of NewServer. An environment option fails a test that serves
// no server of NewServer.
func WithDetachedServerContext() Option {
	return detachedOption{}
}

// NewServer creates a session-aware server. In the factory, use NewServer, not
// [grpc.NewServer]. Each handler context then holds the session that sent the
// RPC. The end of the test cancels the handler contexts.
func NewServer(s dokime.Session, opts ...ServerOption) *grpc.Server {
	core := dokime.CoreOf(s)
	cfg := serverConfig{}
	if env, _ := dokime.EnvValue[*envConfig](core); env != nil {
		cfg.detachedContext = env.detachedServerContext
	}
	for _, opt := range opts {
		opt.applyServer(&cfg)
	}
	serverOpts := []grpc.ServerOption{
		grpc.ChainUnaryInterceptor(sessionUnaryServerInterceptor(core, cfg.detachedContext)),
		grpc.ChainStreamInterceptor(sessionStreamServerInterceptor(core, cfg.detachedContext)),
	}
	srv := grpc.NewServer(append(serverOpts, cfg.grpcOpts...)...)
	key := weak.Make(srv)
	sessionServers.Store(key, struct{}{})
	runtime.AddCleanup(srv, func(k weak.Pointer[grpc.Server]) { sessionServers.Delete(k) }, key)
	return srv
}

// sessionServers holds the servers of [NewServer] by weak pointer. [Serve]
// sends the session metadata only to such a server, because only its
// interceptors take the metadata out of the RPC. The handlers of another
// server would see metadata that a real client does not send.
//
//nolint:gochecknoglobals // A registry of servers that the garbage collector cleans.
var sessionServers sync.Map

// isSessionServer reports whether [NewServer] created srv.
func isSessionServer(srv *grpc.Server) bool {
	_, ok := sessionServers.Load(weak.Make(srv))
	return ok
}

// attachSession moves the session and the span from the incoming metadata
// into the context.
func attachSession(ctx context.Context, s *dokime.Core) context.Context {
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return ctx
	}
	ids := md.Get(sessionMetadataKey)
	spans := md.Get(spanMetadataKey)
	if len(ids) == 0 && len(spans) == 0 {
		return ctx
	}
	// [metadata.FromIncomingContext] returns a copy, so the deletes do not
	// change the metadata of the context.
	delete(md, sessionMetadataKey)
	delete(md, spanMetadataKey)
	ctx = metadata.NewIncomingContext(ctx, md)
	var id, span string
	if len(ids) > 0 {
		id = ids[0]
	}
	if len(spans) > 0 {
		span = spans[0]
	}
	return ext.Attach(ctx, s, id, span)
}

// joinTestContext returns a context that also ends when tctx, the base context
// of the test, ends. See [ext.BaseContext].
func joinTestContext(ctx, tctx context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(ctx)
	unregister := context.AfterFunc(tctx, cancel)
	return ctx, func() {
		unregister()
		cancel()
	}
}

func sessionUnaryServerInterceptor(s *dokime.Core, detached bool) grpc.UnaryServerInterceptor {
	tctx := ext.BaseContext(s)
	return func(
		ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler,
	) (any, error) {
		ctx = attachSession(ctx, s)
		if !detached {
			var stop func()
			ctx, stop = joinTestContext(ctx, tctx)
			defer stop()
		}
		defer ext.StartHandlerRegion(ctx)()
		defer ext.LabelGoroutine(ctx)()
		return handler(ctx, req)
	}
}

func sessionStreamServerInterceptor(s *dokime.Core, detached bool) grpc.StreamServerInterceptor {
	tctx := ext.BaseContext(s)
	return func(
		srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler,
	) error {
		ctx := attachSession(ss.Context(), s)
		if !detached {
			var stop func()
			ctx, stop = joinTestContext(ctx, tctx)
			defer stop()
		}
		defer ext.StartHandlerRegion(ctx)()
		defer ext.LabelGoroutine(ctx)()
		return handler(srv, &wrappedServerStream{ServerStream: ss, ctx: ctx})
	}
}

type wrappedServerStream struct {
	grpc.ServerStream

	ctx context.Context
}

func (w *wrappedServerStream) Context() context.Context { return w.ctx }

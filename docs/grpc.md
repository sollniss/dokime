# gRPC

The module `github.com/sollniss/dokime/x/grpcenv` runs a gRPC application on
the in-process network. `s.App.Conn` is the client connection. `netfault` also
works on fake gRPC upstreams:

<!-- MDSYNC:go from:examples/grpc_test.go region:grpc_env -->
```go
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
```

With `grpcenv.NewWithClient`, `s.App` is the generated client:

<!-- MDSYNC:go from:examples/grpc_test.go region:grpc_with_client -->
```go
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
```

If 1 instance serves HTTP and gRPC, call `grpcenv.Serve` in the factory of
`dokime.NewCustomEnvironment`. The function starts the server and returns the
client connection:

```go
svc := myapp.New(sqlstore.DB(s))
srv := grpcenv.NewServer(s)
userpb.RegisterUserServiceServer(srv, svc)
return &Session{
  API:   httpenv.NewApp(s, svc.Handler()),
  Users: userpb.NewUserServiceClient(grpcenv.Serve(s, srv)),
}
```

`s.Wrap` takes the call of a unary client method and returns a response with
assertions. Streams use `s.WrapServerStream`, `s.WrapClientStream`, and
`s.WrapBidiStream`. The methods come from the mixin `grpcenv.RPCsAs`, which
other custom sessions can embed. The default session uses
`grpcenv.NewRPCsAs(s)`.

`As` stores the message in a variable of the generated type. `Header` and
`Trailer` check the metadata. A failure message shows the full RPC.
`grpcenv.WithFailureRenderer` changes that output, also for fake gRPC upstreams
in an HTTP environment.

## gRPC response types with extensions

As with HTTP, a composite response struct embeds `grpcenv.ResponseBase[*Self]`.
An extension embeds `*grpcenv.ResponseBase[Self]`.
`grpcenv.ClientResponseSession` combines such a type with a generated client:

<!-- MDSYNC:go from:examples/grpc_test.go region:grpc_response_ext -->
```go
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
```

`grpcenv.NewWithClientResponse` creates the environment for this session:

<!-- MDSYNC:go from:examples/grpc_test.go region:grpc_custom_env -->
```go
env, err := grpcenv.NewWithClientResponse[*GRPCResp](factory, userpb.NewUserServiceClient)
```

`grpcenv.NewWithResponse` is the same without a client. For a session with
your own fields, embed `grpcenv.RPCsAs`. Then use `grpcenv.NewCustom`. A test
can then call the methods of the extension and of the base in 1 expression:

<!-- MDSYNC:go from:examples/grpc_test.go region:grpc_response_ext_use -->
```go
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
```

A failed RPC causes 1 failure. The `Check` method of a gRPC response takes a
`grpcenv.CheckFunc` such as `ProtoEquals` or `ProtoSliceEquals`. `Check` also
takes the check functions of `jsonq` and `htmlq`, in a call of their own. If
no detail has the type, `DetailAs` stops the test. For `jsonq` and `htmlq`,
the body is the protojson form of the message with all zero-value fields. For
a stream, the body is a JSON array of the messages.

A `bytes` field is a base64 string in the protojson form. An assertion takes
that string: `JSON("data").String("aGVsbG8=")`.

### Messages of other codecs

`grpcenv` records only `proto.Message` values. An application can use a codec
with messages of another type, for example raw bytes or JSON structs. Such an
RPC runs, but its record has no message. The effects are:

- `ProtoEquals`, `ProtoSliceEquals`, and `As` fail, because they have no
  message to read.
- The body for `jsonq` and `htmlq` is empty. Their assertions and their check
  functions fail with a message that the body is not valid JSON.
- `Code`, `StatusMessage`, `Header`, `Trailer`, and `DetailAs` still work,
  because they read the status and the metadata.
- The calls of a fake upstream still appear in `Calls`, with their method and
  their status.

To check such a message, compare the value that the client method returned in
the test itself.

## `grpcenv.NewServer`

Create the server with `grpcenv.NewServer(s)` instead of `grpc.NewServer()`.
The handlers then get the dokime features of HTTP handlers:

<!-- MDSYNC:go from:examples/grpc_test.go region:grpc_new_server -->
```go
env, err := grpcenv.New(func(_ *testing.T, s *dokime.FactoryContext) *grpc.Server {
  srv := grpcenv.NewServer(s)
  userpb.RegisterUserServiceServer(srv, newUserServer(sqlstore.DB(s)))
  return srv
}, sqlstore.WithDB(db))
```

- Each handler context has the session of the RPC. So
  `dokime.SessionFromContextAs` and the attribution of `slog` records work for
  each sub-session.
- dokime passes the session in `dokime-session` metadata.
  `grpcenv.WithoutSessionMetadata()` disables the metadata. dokime then cannot
  find the session of an RPC.
- dokime cancels handler contexts at the end of the test.
  `grpcenv.WithDetachedServerContext()` disables the cancellation. Give it to
  `grpcenv.NewServer` for 1 server, or to the environment for every server.
  The option of the environment fails a test that serves no server of
  `grpcenv.NewServer`.
- `grpcenv.WithServerOptions(...)` adds `grpc.ServerOption` values. Your
  interceptors get contexts with the session.

A server from `grpc.NewServer` also works, but without these features. dokime
then sends no session metadata, so the handlers see only the metadata of the
client, as with a real client.

## gRPC upstreams

Register each fake gRPC service as its own upstream. The name identifies the
upstream, so 2 upstreams can serve the same service:

<!-- MDSYNC:go from:examples/grpc_upstream_test.go region:grpc_upstream -->
```go
env, err := httpenv.New(
  func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
    return newCheckoutHandler(
      grpcenv.ClientFor(s, "billing", grpc_health_v1.NewHealthClient),
      grpcenv.ClientFor(s, "ledger", grpc_health_v1.NewHealthClient),
    )
  },
  grpcenv.WithUpstream("billing", func(r grpc.ServiceRegistrar) {
    grpc_health_v1.RegisterHealthServer(r, fakeBilling{})
  }),
  grpcenv.WithUpstream("ledger", func(r grpc.ServiceRegistrar) {
    grpc_health_v1.RegisterHealthServer(r, fakeLedger{})
  }),
)
if err != nil {
  t.Fatal(err)
}
```

A recorded call has the assertion methods of a gRPC response, such as `Code`,
`StatusMessage`, and `ProtoEquals`:

<!-- MDSYNC:go from:examples/grpc_upstream_test.go region:grpc_upstream_assert -->
```go
billing := grpcenv.UpstreamFor(s, "billing")
billing.Calls("/grpc.health.v1.Health/Check").
  Count(1).
  LastResponse().
  Code(codes.OK)

// The second upstream is another fake of the same service. dokime finds
// it by the upstream name.
ledger := grpcenv.UpstreamFor(s, "ledger")
ledger.Calls("/grpc.health.v1.Health/*").
  Count(1).
  LastResponse().
  Code(codes.Unavailable)
```

The argument of `Calls` is a method pattern: `/pay.Billing/Charge` for 1
method, `/pay.Billing/*` for a service, or `*` for all methods. The optional
prefix `unary` or `stream` selects 1 kind of RPC. Each recorded call is 1 RPC.
To count the messages of a stream, use `MessageCount`.

`Upstream.On` adds a rule that overrides the fake for the RPCs of its pattern.
These methods of `grpcenv.UpstreamRule` give the response:

- `Respond`
- `Handle`
- `Wrap`
- `ReturnError`

`UpstreamRule.Times` limits the rule to the next n RPCs:

<!-- MDSYNC:go from:examples/grpc_upstream_test.go region:grpc_upstream_rule -->
```go
billing := grpcenv.UpstreamFor(s, "billing")
billing.On("/grpc.health.v1.Health/Check").
  Times(1).
  ReturnError(status.Error(codes.Unavailable, "billing down"))

// The rule fails the first RPC. The fake answers the second RPC.
s.App.POST("/checkout").Expect().Status(http.StatusBadGateway)
s.App.POST("/checkout").Expect().Status(http.StatusAccepted)
```

The newest rule applies first. dokime records the RPCs that rules answer. The
rules of a sub-session end with the sub-session. For a stream RPC, only
`UpstreamRule.ReturnError` applies, so the stream does not open. A
session that embeds `grpcenv.RPCsAs` has `s.GRPCUpstream(name)`.

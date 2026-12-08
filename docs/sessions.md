# Sessions and requests

## Environments and sessions

Create the `Environment` once, usually in `TestMain`. All tests share it. Each
call to `env.Run` creates a new `Session` for that test. The session has its
own context, random generator, and store handles.

<!-- MDSYNC:go from:examples/envsetup/envsetup_test.go region:env_setup -->
```go
// env is the environment for all tests. Create it once, in TestMain.
var env *httpenv.Environment

func TestMain(m *testing.M) {
  var err error
  env, err = httpenv.New(func(_ *testing.T, _ *dokime.FactoryContext) http.Handler {
    return newHandler()
  })
  if err != nil {
    panic(err)
  }
  os.Exit(m.Run())
}

// TestFoo uses the shared environment, as every other test does.
func TestFoo(t *testing.T) {
  env.Run(t, func(s *httpenv.Session) {
    // s.App is an *App that dokime binds to the session of this test.
    s.App.GET("/users/alice").Expect().Status(http.StatusOK)
  })
}
```

The server of `s.App` serves plain HTTP/1.1 on a real loopback TCP port. These
options change the server:

- `WithInProcessTransport()` uses a faster in-process transport without a
  socket. Only `s.App` and `s.App.Client()` can then reach the server.
- `WithTLS()` serves TLS and HTTP/2. `s.App.Client()` trusts the test
  certificate.

### An environment without `TestMain`

`dokime.NewLazyEnv` creates the environment on its first use. Use it in a
package without `TestMain`, for example a package of a Ginkgo suite. Use it
also in a package where only some tests need the environment. Then a test that
does not use it, for example with `go test -run`, does not start the database
or the containers:

<!-- MDSYNC:go from:examples/lazyenv/lazyenv_test.go region:lazy_env -->
```go
// env is the environment for the tests that use it. dokime calls the
// function once, when the first of these tests starts.
var env = dokime.NewLazyEnv(func() (*httpenv.Environment, error) {
  // Put the code that opens the database or starts the containers here.
  return httpenv.New(func(_ *testing.T, _ *dokime.FactoryContext) http.Handler {
    return newHandler()
  })
})

// TestFoo uses the environment. A test that does not use it, for example a
// unit test in the same package, does not create it.
func TestFoo(t *testing.T) {
  env.Run(t, func(s *httpenv.Session) {
    s.App.GET("/users/alice").Expect().Status(http.StatusOK)
  })
}
```

dokime calls the function once. Parallel tests wait for that call. If the
function returns an error, each test that uses the environment fails with the
error. The function gets no `*testing.T`, because the environment exists after
the end of the first test. So do not use `t.TempDir` or `t.Cleanup` for its
resources.

A package without `TestMain` has no hook after its last test. So the resources
that the function opens stay open until the process exits. If they need a
cleanup, create the environment in `TestMain`.

### An application that serves HTTP itself

Some applications have no `http.Handler` to give to dokime. They listen on an
address from their configuration. Start such an application in the factory.
Then return `httpenv.ServerAt` with the URL of the application.
`httpenv.FreeAddr` returns a free address on the loopback interface:

<!-- MDSYNC:go from:examples/selfserve/selfserve_test.go region:server_at -->
```go
env, err = httpenv.New(func(t *testing.T, c *dokime.FactoryContext) http.Handler {
  cfg, _ := dokime.EnvValue[selfserve.Config](c)
  cfg.Addr = httpenv.FreeAddr()
  cfg.DBDriver = "dokime"
  srv, startErr := selfserve.Start(cfg)
  if startErr != nil {
    t.Fatal(startErr)
  }
  t.Cleanup(srv.Stop)
  // The application serves HTTP itself, so the test sends its requests
  // to the address of the application.
  return httpenv.ServerAt("http://" + cfg.Addr)
}, sqlstore.WithDB(db), dokime.WithEnvValue(selfserve.Config{Signups: true}),
  // The application calls verify.example with http.DefaultClient. Each
  // session points the default transport to its fakes.
  httpenv.WithUpstream("verify.example", verifyFake(), dokime.WithName("verify")),
  dokime.WithGlobal(func(s dokime.Session) func() {
    prev := http.DefaultTransport
    http.DefaultTransport = httpenv.EgressClientFor(s).Transport
    return func() { http.DefaultTransport = prev }
  }),
  netfault.WithFaults("verify"))
```

The app sends the requests to the URL. It waits up to 10 seconds until the
server accepts connections. The server can also run in another process, or
start once in `TestMain`.

dokime does not see the inside of the server of the application. dokime
controls only the client of the test. So the requests have no session header.
The handlers of the application get no session in their context. Without the
session, dokime uses the test that runs now:

- The driver of
  [`sqlstore.RegisterDriver`](stores.md#an-application-that-opens-its-own-database),
  `dokime.WithGlobal`, and `dokime.WithLogOutput` use the test that runs now.
  So the tests must not call `t.Parallel`.
- If the application sends its calls through the transport of the session,
  fake upstreams, their assertions and rules, and network faults work. The
  example above sets `http.DefaultTransport` with `dokime.WithGlobal`.
- A response has no span, so `resp.Span()` and `resp.Calls(...)` fail the
  test. Check the calls of the session instead, for example
  `s.HTTPUpstream("verify").Calls(...)`.
- `WithTLS`, `WithInProcessTransport`, `WithDetachedServerContext`, and
  `RunInBubble` change the server of dokime, so they fail the test.

### Variants of an environment

Some tests need the application with another configuration, for example
smaller limits. `env.With` creates a new environment with these parts:

- The factory of `env`.
- The options of `env`.
- The hooks of `env`.
- The options that you give to `env.With`.

The factory above reads its configuration with `dokime.EnvValue`, so a later
`dokime.WithEnvValue` changes it:

<!-- MDSYNC:go from:examples/selfserve/selfserve_test.go region:env_with -->
```go
// The environment closed is env with another configuration of the
// application.
closed, err = env.With(dokime.WithEnvValue(selfserve.Config{Signups: false}))
```

`env.With` applies the options of `env` again. So the 2 environments share the
values that the options hold, for example the `*sql.DB` of `sqlstore.WithDB`
or a container. An option of `env.With` cannot register a store again. The
hooks that you add to `env` after `env.With` do not change the new
environment.

## The builder

Each HTTP method of `s.App` returns a builder. Each method of the builder
returns the builder, so you can write the calls as a chain:

<!-- MDSYNC:go from:examples/snippets_test.go region:request_builder -->
```go
s.App.GET("/users/alice").
  Header("Accept", "application/json").
  Query("v", "1").
  Expect().Status(http.StatusOK)
```

- Start a request with `GET`, `POST`, `PUT`, `PATCH`, `DELETE`, `HEAD`, or
  `OPTIONS`. For any other method, use `WithMethod(method, path)`.
- Set the headers with `.Header` and `.Headers`.
- Set the body with `.JSON`, `.Body`, `.RawBody`, or `.BodyStream`. `.JSON`
  encodes the value and sets `Content-Type: application/json`. `.Body` sends a
  string or a `[]byte` as it is, encodes other values as JSON, and sets no
  `Content-Type`. `.Body(v, xml.Marshal)` encodes with your own function.
- Set the query with `.Query` and `.QueryParams`.
- Set a form with `.FormData`, `.FormField`, and `.MultipartForm`.

`.QueryParams` and `.FormData` take a `map[string]string`, or a `url.Values` for
keys with more values. The Go compiler infers the type from the argument.

dokime sends the request only when you call `.Expect()` or `.Stream()`.

### Cookies and redirects

The client of the app has no cookie jar, so it does not send the cookies of a
login back. `httpenv.WithCookieJar(nil)` gives each test a new jar:

<!-- MDSYNC:go from:examples/snippets_test.go region:cookie_jar -->
```go
env, err := httpenv.New(func(_ *testing.T, _ *dokime.FactoryContext) http.Handler {
  return mux
}, httpenv.WithCookieJar(nil)) // With nil, each test gets a new jar.
```

The client follows redirects. `httpenv.NoRedirects()` returns the redirect
itself:

<!-- MDSYNC:go from:examples/snippets_test.go region:no_redirects -->
```go
// The client follows the redirect to /me. The jar sends the cookie.
s.App.POST("/login").Expect().Status(http.StatusOK)
// NoRedirects returns the redirect itself.
s.App.POST("/login").Expect(httpenv.NoRedirects()).
  Status(http.StatusSeeOther).
  Header("Location", "/me")
```

## Request templates

A `Request` is an immutable value, so a request also works as a template.
`s.Request()` returns an empty template. `s.App.Send(req)` returns the same
typed builder as `s.App.GET(...)`, so request mixins also work with a template:

<!-- MDSYNC:go from:examples/snippets_test.go region:request_template -->
```go
req := s.Request().Header("Authorization", "Bearer "+token)

s.App.Send(req.GET("/users/alice")).Expect().Status(http.StatusOK)
s.App.Send(req.POST("/users").JSON(newUser)).Expect().Status(http.StatusCreated)

s.Run("sub-tests reuse the template", func(_ *testing.T, s *httpenv.Session) {
  s.App.Send(req.GET("/users/alice")).Header("X-Extra", "1").Expect().
    Status(http.StatusOK)
})
```

## Streams

`.Expect()` reads the full body before any assertion runs. `.Stream()` returns
when the response head arrives, so the test reads the body while the handler
writes it. Use `.Stream()` for server-sent events, chunked output, and other
bodies that are not complete when the head arrives.

A stream response gives the body in 4 ways:

- `Lines()` returns each line when it arrives.
- `Events()` returns each server-sent event when it arrives.
- `NextLine()` and `NextEvent()` return the next line or event. They wait up
  to 5 s, or the timeout that you give. If nothing arrives, or the body ends
  first, they fail the test with the bytes that arrived.
- The stream response is an `io.Reader`.

`Lines()` and `Events()` have no timeout, so a range waits until the body
ends. A `Close()` from another goroutine ends a range over `Lines()` or
`Events()` without a failure. Use `NextLine()` and `NextEvent()` for a stream
that stays open, for example a subscription:

<!-- MDSYNC:go from:examples/snippets_test.go region:stream_next -->
```go
next := s.App.GET("/events").Stream()
// NextEvent fails the test if no event arrives within 5 s.
if ev := next.NextEvent(); ev.Data != "started" {
  t.Errorf("first event = %q", ev.Data)
}
if ev := next.NextEvent(time.Second); ev.Data != "done" {
  t.Errorf("second event = %q", ev.Data)
}
next.Close()
```

`Collect()` reads the rest of the body and returns the normal response type:

<!-- MDSYNC:go from:examples/snippets_test.go region:stream_events -->
```go
stream := s.App.GET("/events").Stream().
  Status(http.StatusOK).
  Header("Content-Type", "text/event-stream")
var seen []string
for ev := range stream.Events() {
  seen = append(seen, ev.Data)
  if ev.Data == "done" {
    break
  }
}
stream.Close()
if !slices.Equal(seen, []string{"started", "done"}) {
  t.Errorf("events = %q", seen)
}
```

`.BodyStream` streams a request body. The method takes a function that opens
the body, so the request stays a reusable template. If you do not give a size,
dokime sends the body chunked:

<!-- MDSYNC:go from:examples/snippets_test.go region:body_stream -->
```go
pr, pw := io.Pipe()
go func() {
  defer pw.Close()
  for range 3 {
    _, _ = io.WriteString(pw, "chunk")
  }
}()
resp := s.App.POST("/upload").
  BodyStream(func() (io.Reader, error) { return pr, nil }).
  Expect().Status(http.StatusOK)
// The handler answers with the number of bytes that it read.
if got := resp.String(); got != "15" {
  t.Errorf("handler read %s bytes, want 15", got)
}
```

Bodies between the application and a fake upstream also stream in both
directions.

> **NOTE:** The `WithAfterRequest` hooks and the `OnComplete` steps of the
> interceptors of a stream run only after `.Collect()` reads the whole body.

## WebSocket

`.Upgrade()` sends a request that switches protocols and returns when the head
arrives. After a `101 Switching Protocols` response, `Conn()` returns the
connection of the new protocol.

The module `github.com/sollniss/dokime/x/websocket` is a WebSocket client for
tests. `Dial` sends the handshake through a request of the app, so templates,
hooks, and transport wrappers apply:

<!-- MDSYNC:go from:examples/websocket_test.go region:websocket_dial -->
```go
ws := websocket.Dial(s, s.App.GET("/chat").Header("Authorization", "Bearer token"))
ws.Send("hello").Expect().Text("echo:hello")
ws.SendJSON(map[string]int{"n": 1}).Expect().Text(`echo:{"n":1}`)
ws.Close(websocket.StatusNormalClosure, "")
```

- `Expect()` returns the next message, or fails the test after a timeout of 5
  seconds. Inside a bubble, the timeout uses the fake clock.
- To change the defaults of `Dial` and `Accept`, give `websocket.WithDefaults`
  to the environment, for example
  `websocket.WithDefaults(websocket.Timeout(time.Second))`.
- The client takes its random values from `s.Rand()`, so the bytes are the same
  on every run.
- `RawFrame` sends any frame, also a frame that a correct client never sends.
- A custom session that embeds `websocket.DialMixin` has the method
  `s.Dial(s.App.GET("/chat"))`.

For typed messages, embed `websocket.MessageBase` and extensions such as
`jsonq.JSONExt` in a message type. A session that embeds `websocket.ConnsAs`
with that type gets connections with messages of that type:

<!-- MDSYNC:go from:examples/websocket_test.go region:websocket_message_type -->
```go
// WSMsg is a WebSocket message type with the JSON mixin of jsonq.
type WSMsg struct {
  websocket.MessageBase[*WSMsg]

  jsonq.JSONExt[*WSMsg]
}

// WSSession is a session whose connections return *WSMsg messages.
type WSSession struct {
  dokime.SessionBase[*WSSession]
  websocket.ConnsAs[*WSMsg]

  App httpenv.App
}
```

<!-- MDSYNC:go from:examples/websocket_test.go region:websocket_message_type_use -->
```go
ws := s.Dial(s.App.GET("/prices"))
ws.Expect().
  JSON("type").String("price").
  JSON("value").Int(100)
```

## Read a value from a response

The `Match` method of a response takes a regular expression and returns its
matches in the body. The assertions on the matches return the response, so
the chain of calls continues. The methods `First`, `Last`, and `At` of the
matches return 1 match with its groups:

```go
resp := s.App.GET("/invite").Expect().
  Match(`token=`).Exists().
  Match(`id=\d+`).Count(2)

token := resp.Match(`token=(\w+)`).First().Group(1)
```

The matches are a set, as the calls to an upstream and the attached files of a
mail are. Each set has the same methods:

- `Count`
- `AtLeast`
- `AtMost`
- `None`
- `Exists`
- `At`
- `First`
- `Last`
- `All`

If a set has no value at an index, `At` fails the test and returns an empty
value. The test then continues. The later assertions on that value do
nothing.

## Read JSON responses

Decode the body into a typed struct with `As(&dest)`. Then check the result
with plain Go or a library such as `go-cmp`. For another encoding, give `As`
another decode function:

<!-- MDSYNC:go from:examples/snippets_test.go region:decode_body -->
```go
var created struct {
  ID string `json:"id"`
}
s.App.POST("/users").JSON(createUserRequest{Name: "bob"}).Expect().
  Status(http.StatusCreated).
  As(&created) // Decode the body, then check it with plain Go.

if created.ID != "bob" {
  t.Errorf("expected id bob, got %q", created.ID)
}
```

The [`x/jsonq`](extensions.md#extension-packages) extension has a response
mixin with `gjson` path queries:

- `JSON("user.name").String("alice")` and `JSON("items.#").Int(3)` check the
  value at a path.
- `Equal` compares the full JSON structure at a path.
- `None` checks that a path has no value.
- `Get()` returns the value at a path.
- `JSONLines()` returns the lines of a body of JSON Lines, for example an
  NDJSON stream, as a set. Each line has the `JSON` method:
  `JSONLines().Last().JSON("status").String("done")`. A path that starts with
  `..` also reads JSON Lines, for example `JSON("..#").Int(3)` for the number
  of lines.

Without the mixin, give the same assertions as functions to the `Check` method
of the response, for example
`Check(jsonq.String("user.name", "alice"), jsonq.None("password"))`.

If each body of an API has an envelope, give the response type a method
`JSONRoot() string`. The paths of the `JSON` method of the response then start
below that root:

```go
// Each body has the form {"data": {...}}.
func (r *MyResp) JSONRoot() string { return "data" }

// Reads "data.user.name".
resp.JSON("user.name").String("alice")
```

## Open connections at the end of a test

At the end of each top-level test, dokime closes the connections without a
request and waits until every connection closes. A connection that is still open
after 5 seconds fails the test with its address. Usually the test left a
response body, a stream, or a WebSocket connection open. In a bubble, the bubble
also panics with a deadlock after the message of dokime.

## Request hooks and test hooks

### `WithBeforeRequest` / `WithAfterRequest`

The options `httpenv.WithBeforeRequest` and `httpenv.WithAfterRequest` register
hooks. A `WithBeforeRequest` hook runs before every request that a session
sends. A `WithAfterRequest` hook runs after every request. Give the hooks to
`httpenv.New` for all apps, or to `NewApp` for 1 app of a
[custom session](custom-sessions.md):

<!-- MDSYNC:go from:examples/snippets_test.go region:before_request -->
```go
token := dokime.NewKey[string](nil)
env, err := httpenv.New(
  func(_ *testing.T, _ *dokime.FactoryContext) http.Handler {
    return newHandler()
  },
  httpenv.WithBeforeRequest(func(s *httpenv.Session, r *http.Request) {
    r.Header.Set("Authorization", "Bearer "+token.Get(s))
  }),
  dokime.WithBeforeEach(func(s *httpenv.Session) { token.Set(s, "test-token") }),
)
```

The hook receives the session that sends the request. That session can belong
to the test body, a sub-session, or a worker of `Concurrent`. With a custom
session, the hook receives the custom type:

<!-- MDSYNC:go from:examples/lifecycle_test.go region:typed_before_request -->
```go
// Every request contains the tenant of the session that sends it.
httpenv.WithBeforeRequest(func(s *checkoutSession, r *http.Request) {
  r.Header.Set("X-Tenant", s.Tenant.ID)
}),
```

### `WithBeforeEach` / `WithAfterEach`

The options `dokime.WithBeforeEach` and `dokime.WithAfterEach` register hooks.
For each call to `env.Run`, a `BeforeEach` hook runs before the test body and
an `AfterEach` hook runs after it:

<!-- MDSYNC:go from:examples/snippets_test.go region:before_each -->
```go
userID := dokime.NewKey[string](nil)
env, err := httpenv.New(
  func(_ *testing.T, _ *dokime.FactoryContext) http.Handler {
    return newHandler()
  },
  dokime.WithBeforeEach(func(s *httpenv.Session) {
    userID.Set(s, "alice")
  }),
)
```

The hooks and the test body share values through a `dokime.Key`. See
[Values of a session](#values-of-a-session).

Each call to `env.Run` or `s.Run` creates a session. The hooks work like a
setup and a `t.Cleanup` of the session:

- `BeforeEach` runs when the session starts, before its body.
- `AfterEach` runs when the session ends: after its body and after its
  sub-sessions of `s.Run`, also the parallel ones. It runs before dokime closes
  the stores, the apps, and the upstreams, so a hook can still send requests
  and read the database.

Usually the session of `env.Run` ends before `env.Run` returns. A parallel
sub-session runs only after the function of the test returns. If the session has
one, `AfterEach` runs after it, in a cleanup, and Go already canceled
`t.Context()`. So use `s.Context()` in a hook, not `t.Context()`.

By default, a hook runs for the session of each `env.Run`. With
`dokime.EverySession()`, it also runs for the session of each `s.Run`:

```go
dokime.WithAfterEach(func(s *httpenv.Session) {
  s.Store[*sql.DB]().Calls("DELETE *").None()
}, dokime.EverySession())
```

The hooks run in the order of the options. `env.With` adds its options after
the options of `env`, so its hooks run after the hooks of `env`. A hook can
also take an interface that the session implements, for example
`func(s dokime.Session)`. For another type, the function that creates the
environment returns an error.

A plain `t.Run` creates no session, so no hook runs for it. The hooks do not
run for the workers of `Concurrent`.

A helper of a custom session can have its own `BeforeEach` and `AfterEach`
methods. See [Hooks of helpers](custom-sessions.md#hooks-of-helpers).

### Values of a session

A `dokime.Key` holds 1 typed value in each session. Hooks, helpers, and the
test body share values through keys. `key.Set(s, v)` sets the value.
`key.Get(s)` reads the value with its type.

Create a key once, for example in a package variable. The init function of
`dokime.NewKey` creates the value on the first `Get`. Without an init
function, the value is the zero value of the type until a `Set`:

```go
var clock = dokime.NewKey(func(s dokime.Session) *Clock { return NewClock() })

var token = dokime.NewKey[string](nil)
```

By default, a sub-session of `s.Run` uses the value of its parent session.
A `Set` in a sub-session changes the value only for that sub-session and its
own sub-sessions. The parent session and the sibling sessions keep their
value. 2 options change how a sub-session gets the value:

- `dokime.WithValuePerSession()` gives each session its own value. Each
  session calls the init function of the key itself.
- `dokime.WithForkPerSubSession(fork)` gives each sub-session a copy of the
  value of its parent session. On the first `Get` in the sub-session, `fork`
  receives the value of the parent session and returns the copy.

If the value is a pointer or a map, the sub-session uses the same object as
the parent session. So a change in the sub-session also changes the value of
the parent session. Use `WithForkPerSubSession` to give each sub-session its
own copy:

```go
var flags = dokime.NewKey(
  func(dokime.Session) map[string]bool { return map[string]bool{} },
  dokime.WithForkPerSubSession(func(_ dokime.Session, parent map[string]bool) map[string]bool {
    return maps.Clone(parent)
  }),
)
```

A worker of `Concurrent` always uses the value of its session.

### Process-global values

Some applications keep a value in a package variable, for example an HTTP
client that they create themselves. `WithGlobal` sets such a value for each
session. dokime calls your function before the `BeforeEach` hooks, also for
each sub-session of `s.Run`. When the session ends, dokime calls the function
that your function returns:

```go
dokime.WithGlobal(func(s dokime.Session) (restore func()) {
  return myapp.SetTransport(httpenv.EgressClientFor(s).Transport)
})
```

The workers of `Concurrent` use the value of their session. The value is
process-global, so no test and no sub-session can call `t.Parallel`. For a
logger, use [`WithLogOutput`](logs.md), which allows parallel sub-sessions.

## Invocations

A message from a queue or a scheduled job also starts work in an application.
`s.Invoke` runs such work as an invocation of the session. The application sees
the stores of the test. dokime attributes the logs of the work to the test. The
result holds the error and the outbound calls of the invocation:

<!-- MDSYNC:go from:examples/inbound_test.go region:invoke_job -->
```go
inv := s.Invoke("report", job.Run)
inv.OK()
inv.Calls("POST /v1/charges").None()
```

Inside a bubble, `s.Invoke` also waits until every other goroutine of the
bubble blocks, so the test needs no `Eventually`. If the function panics,
`s.Invoke` fails the test and stops it.

A consumer of messages is usually a method of the application. A custom
session holds the application next to its HTTP app:

<!-- MDSYNC:go from:examples/inbound_test.go region:invoke_session -->
```go
type OrderSession struct {
  dokime.SessionBase[*OrderSession]
  // CallsAs gives the session Egress, HTTPUpstream,
  // and EgressClient.
  httpenv.CallsAs[*httpenv.DefaultResponse]

  App    httpenv.App
  Orders *orders // The application. Its methods are the consumers.
}
```

<!-- MDSYNC:go from:examples/inbound_test.go region:invoke_env -->
```go
env, err := dokime.NewCustomEnvironment(
  func(_ *testing.T, s *dokime.FactoryContext) *OrderSession {
    app := newOrders(httpenv.EgressClientFor(s))
    return &OrderSession{
      App:    httpenv.NewApp(s, app.Handler()),
      Orders: app,
    }
  },
  httpenv.WithUpstream("pay.example", newPaymentsStub(),
    dokime.WithName("payments")),
)
```

The test gives a message to the consumer and checks the effects:

<!-- MDSYNC:go from:examples/inbound_test.go region:invoke -->
```go
msg := []byte(`{"id":"42"}`)
inv := s.Invoke("orders.created", func(ctx context.Context) error {
  return s.Orders.OnOrderCreated(ctx, msg)
}, dokime.WithPayload(msg))
inv.OK()

// The invocation caused 1 call to the payments upstream.
httpenv.SpanCalls(inv, "POST /v1/charges").Count(1)
// The application kept the order.
s.App.GET("/orders/42").Expect().Status(http.StatusOK)
```

An invocation is a span, as a request is (see
[Calls of 1 request](upstreams.md#calls-of-1-request)). The span also goes over the
network. So if the function sends an RPC, the calls of the gRPC handler belong
to the invocation. The context of the invocation ends when the function
returns.

### Invocations and direct calls

A test can also call the application with `s.Context()`. The call has the same
isolation and log attribution as an invocation:

<!-- MDSYNC:go from:examples/inbound_test.go region:invoke_direct -->
```go
msg := []byte(`{"id":"42"}`)
// The context holds the session.
callErr := s.Orders.OnOrderCreated(s.Context(), msg)
if callErr != nil {
  t.Fatal(callErr)
}

// The calls of the session, not of this call only.
s.HTTPUpstream("payments").Calls("POST /v1/charges").Count(1)
s.App.GET("/orders/42").Expect().Status(http.StatusOK)
```

Use the direct call when the test needs only the error. Use `s.Invoke` for
these parts:

- The calls of the work only. A direct call sees the calls of the session.
- Failure output with the name, the payload, the error, and the calls.
- A wait for the bubble, instead of `s.Eventually`.
- `inv.ErrorIs(target)` for an expected error, and `dokime.WithDeadline(d)`.

## Requests at the same time

`Concurrent` runs `n` workers concurrently and returns their results in index
order. Each worker receives its index and a session of the same type, with its
apps and helpers. Use `Concurrent` to test concurrent writes, idempotency
keys, and race conditions:

<!-- MDSYNC:go from:examples/snippets_test.go region:concurrent -->
```go
results := s.Concurrent(10, func(_ dokime.TestingT, s *httpenv.Session, _ int) *httpenv.DefaultResponse {
  return s.App.POST("/transfer").JSON(transferRequest{
    From: "account-1", To: "account-2", Amount: 1,
  }).Expect()
})

successes := slices.DeleteFunc(slices.Clone(results), func(r *httpenv.DefaultResponse) bool {
  return r.Raw().StatusCode != http.StatusOK
})
if len(successes) != 1 {
  t.Errorf("expected 1 winner, got %d", len(successes))
}
```

## Poll with `Eventually`

`Eventually` polls a condition until it returns `true`, or fails the test at
the timeout. The defaults are 5 s for `dokime.Timeout` and 50 ms for
`dokime.Interval`. Use `Eventually` instead of `time.Sleep` to wait for work
on another goroutine:

<!-- MDSYNC:go from:examples/snippets_test.go region:eventually -->
```go
s.App.POST("/trigger").Expect().Status(http.StatusAccepted)

s.Eventually(func() bool {
  return ready.Load() == 1
}, dokime.Timeout(2*time.Second), dokime.Interval(10*time.Millisecond))
```

Inside the condition, read values. Do not check the values, because an
assertion fails the test at the first poll. `Get().Result()` of jsonq never
fails, also for a path that does not exist yet:

```go
s.Eventually(func() bool {
  resp := s.App.GET("/api/memos/1").Expect()
  return resp.JSON("state").Get().Result().String() == "ARCHIVED"
})
```

The failure of `Eventually` says only that the condition never returned
`true`. `EventuallyWith` also shows the last state. Its condition returns a
text for the failure message:

<!-- MDSYNC:go from:examples/snippets_test.go region:eventually_with -->
```go
s.EventuallyWith(func() (bool, string) {
  if got := ready.Load(); got != 1 {
    return false, fmt.Sprintf("ready is %d, want 1", got)
  }
  return true, ""
})
```

To wait for an outbound call, use the `Await` method of the upstream. See
[Calls in the background](upstreams.md#calls-in-the-background).

## Tests without an environment

`httpenv.Run` runs 1 test on a handler without a shared environment:

<!-- MDSYNC:go from:examples/snippets_test.go region:standalone -->
```go
httpenv.Run(t, newHandler(), func(s *httpenv.Session) {
  s.App.GET("/users/alice").Expect().Status(http.StatusOK)
})
```

These parts of dokime need no session at all. They take a `*testing.T`.

`dokime.RandFor(t)` returns the generator of the test, with a seed from the
package, the test name, and `DOKIME_SEED`. If the test fails, dokime logs the
seed. `fake.New(t)` returns a gofakeit `Faker` that reads from this generator.
The values are not the values of `s.Rand()` in a session of the same test:

<!-- MDSYNC:go from:examples/snippets_test.go region:standalone_rand -->
```go
email := dokime.RandFor(t).String(8) + "@example.com"
name := fake.New(t).Name()
```

`jsonq.Of` and `htmlq.Of` run the assertions of the mixins on a body that is
not a dokime response. Examples are a file or a message of a queue:

<!-- MDSYNC:go from:examples/snippets_test.go region:standalone_json -->
```go
body := []byte(`{"user": {"name": "alice"}, "items": [1, 2, 3]}`)
jsonq.Of(t, body).
  JSON("user.name").String("alice").
  JSON("items.#").Int(3)
```

`sqlstore.Begin` wraps 1 transaction of a database as a `*sql.DB` and rolls it
back when the test ends. `sqlstore.Isolate` gives a sub-test a savepoint. The
`*sql.DB` has the same rules as the store of [`sqlstore.WithDB`](stores.md#sql-store),
for example 1 open transaction at a time. All savepoints are in 1 transaction,
so the sub-tests that call `Isolate` must not run in parallel:

<!-- MDSYNC:go from:examples/sql_test.go region:standalone_sql -->
```go
db := sqlstore.Begin(t, shared)
if _, err := db.Exec("INSERT INTO users (name) VALUES ('alice')"); err != nil {
  t.Fatal(err)
}

t.Run("create bob", func(t *testing.T) {
  sqlstore.Isolate(t, db)
  if _, err := db.Exec("INSERT INTO users (name) VALUES ('bob')"); err != nil {
    t.Fatal(err)
  }
})
// The rollback of the sub-test removed bob. When the test ends,
// Begin rolls back the user alice.
```

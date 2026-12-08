# Extensions

The modules in `x/` are optional. The `dokime` package does not import them.
The gRPC module `x/grpcenv` has its own section:
[gRPC](grpc.md).

## All extensions: `github.com/sollniss/dokime/x`

Import this package as `dokimex`. You get JSON queries, HTML queries, and
deterministic fake data.

### JSON queries

<!-- MDSYNC:go from:examples/snippets_test.go region:extensions_json -->
```go
resp := s.App.POST("/users").JSON(createUserRequest{Name: "alice"}).Expect()
resp.Status(http.StatusCreated).
  JSON("id").String("alice") // String is a typed assertion with a gjson path.

// Get ends the chain. String returns the value or stops the test with a
// failure.
id := resp.JSON("id").Get().String()
s.App.GET("/users/" + id).Expect().Status(http.StatusOK)
```

### HTML queries

<!-- MDSYNC:go from:examples/snippets_test.go region:extensions_html -->
```go
resp := s.App.GET("/html").Expect()

// HTML takes a CSS selector. The assertions continue the chain.
resp.HTML("h1").Text("Hello dokime").
  HTML("#items .item").Exists()

// The Get method ends the chain and returns the *goquery.Selection.
var items []string
resp.HTML("#items .item").Get().Each(func(_ int, sel *goquery.Selection) {
  items = append(items, sel.Text())
})
if want := []string{"Alpha", "Beta", "Gamma"}; !slices.Equal(items, want) {
  t.Errorf("items = %q, want %q", items, want)
}
```

### Deterministic fake data

<!-- MDSYNC:go from:examples/snippets_test.go region:extensions_fake -->
```go
s.App.POST("/users").JSON(createUserRequest{
  Name:  s.Fake.Name(),
  Email: s.Fake.Email(),
}).Expect().Status(http.StatusCreated)
```

`s.Fake` uses `gofakeit` with a seed from `s.Rand()`. So a test creates the same
data on every run. To get other data in all tests, set `DOKIME_SEED`.

## Extension packages

The package `dokimex` is the module `github.com/sollniss/dokime/x`. Each other
package is a module in `github.com/sollniss/dokime/x/`:

| Package      | Parts                                                                |
| ------------ | -------------------------------------------------------------------- |
| `dokimex`    | `App`, `Session`, and `Response` with `jsonq`, `htmlq`, and `fake`   |
| `jsonq`      | Response mixin `JSONExt[Self]` with [gjson][gjson] paths             |
| `htmlq`      | Response mixin `HTMLExt[Self]` with [goquery][goquery] selectors     |
| `fake`       | Session mixin `fake.FakeMixin` for `s.Fake.*`                        |
| `httpexpect` | `App.HTTPExpect()`, which returns `*httpexpect.Expect`               |
| `grpcenv`    | gRPC apps, fake gRPC upstreams, mixin `grpcenv.RPCsAs`: [gRPC][grpc] |
| `openapi`    | `WithAppSpec` checks requests and responses against OpenAPI          |
| `toxiproxy`  | Real TCP faults with [Toxiproxy][toxiproxy]                          |
| `websocket`  | Client `Dial`, fake `NewUpstream`, mixin `websocket.DialMixin`       |
| `mailenv`    | Fake SMTP server, matchers, rules: [Mail upstreams][mail]            |
| `pgxstore`   | Store `WithTemplate` for [pgx][pgx]                                  |
| `redisstore` | Store `WithFactory` for [go-redis][go-redis]                         |
| `mysqlstore` | SQL store with MySQL errors: `WithDB` and `WithFactory`              |
| `pqstore`    | SQL store with [lib/pq][pq] errors: `WithDB` and `WithFactory`       |
| `containers` | `Postgres` and `MySQL` in a container for `TestMain`                 |

[gjson]: https://github.com/tidwall/gjson
[goquery]: https://github.com/PuerkitoBio/goquery
[toxiproxy]: https://github.com/Shopify/toxiproxy
[pgx]: https://github.com/jackc/pgx
[go-redis]: https://github.com/redis/go-redis
[pq]: https://github.com/lib/pq
[grpc]: grpc.md
[mail]: upstreams.md#mail-upstreams

`websocket.DialMixin` gives a session `s.Dial` and `s.Accept`. The faults of
`mysqlstore` are `*mysql.MySQLError` values of
[go-sql-driver/mysql](https://github.com/go-sql-driver/mysql). The faults of
`pqstore` are `*pq.Error` values with the SQLSTATE code of Postgres.

The assertions of `jsonq` and `htmlq` also exist as functions for the `Check`
method, without a mixin. The functions are `assertion.PayloadCheck` values, so
they work with the `Check` method of each protocol. For example, these values
have such a `Check` method:

- An HTTP response.
- A sent request.
- A gRPC response.
- A WebSocket message.

To use the mixins, embed them with `httpenv.ResponseBase` in a struct. Then
give the struct to `httpenv.NewWithResponse`. `dokimex.Response` is such a
struct:

<!-- MDSYNC:go from:examples/mixin_test.go region:composite_response -->
```go
type MyResp struct {
  httpenv.ResponseBase[*MyResp]

  jsonq.JSONExt[*MyResp]
  htmlq.HTMLExt[*MyResp]
}
type Session = httpenv.ResponseSession[*MyResp]

env, err := httpenv.NewWithResponse[*MyResp](
  func(*testing.T, *dokime.FactoryContext) http.Handler { return newHandler() },
)
if err != nil {
  t.Fatal(err)
}

env.Run(t, func(s *Session) {
  s.App.GET("/users/alice").Expect().
    Status(http.StatusOK).
    JSON("name").String("alice")
})
```

These mixins work with HTTP responses, gRPC responses, and WebSocket messages.
To write a mixin of your own, see
[Your own assertions](#your-own-assertions-githubcomsollnissdokimeassertion).

The types of `fake` and `httpexpect` are fields of a custom session. dokime
binds them to sub-sessions and workers (see [Helpers](custom-sessions.md#helpers)).

## Your own assertions: `github.com/sollniss/dokime/assertion`

The tests of an application do not need this package. They use the
assertions through the methods of a response or a call set. Import the
package to write assertions of your own, for example a mixin like `jsonq`.

The package has 3 types:

- `assertion.Chain` holds the failure state of a chain of assertions. After 1
  assertion of the chain fails, the later assertions do nothing. So the test
  shows the first failure, and not the failures that follow from it. `Derive`
  adds a step to the path of the failure message. `Failf` records the failure.
  `Check` and `Decode` run functions as steps of the chain.
- `assertion.Set` has the assertions on the number of values, for example
  `Count` and `None`, and the access to the values, for example `At` and
  `Last`. A set type of your own embeds a `Set` from `assertion.NewSet`.
- `assertion.Payload` is the body of a message with the test handle. An
  `assertion.PayloadCheck` is a function that checks a payload. The `Check`
  method of each protocol accepts it. So 1 function works for an HTTP
  response, a sent request, a gRPC response, and a WebSocket message.
  `Payload.Cached` keeps a value that takes time to build, for example a
  parsed body, for all assertions on the message.

A mixin embeds `*ext.MixinBase[Self]`. It gives the mixin the payload, the
chain, and the owner that each method returns. A check function needs only
the payload:

<!-- MDSYNC:go from:examples/mixin_test.go region:own_assertions -->
```go
// BodyExt is a mixin with 1 assertion. It reads only the payload, so it works
// with the response of each protocol.
type BodyExt[Self any] struct {
  *ext.MixinBase[Self]
}

// BodyContains checks that the body contains want.
func (e *BodyExt[Self]) BodyContains(want string) Self {
  e.Payload.T.Helper()
  if e.Chain.Failed() {
    return e.Owner
  }
  if !bytes.Contains(e.Payload.Body, []byte(want)) {
    e.Chain.Derive("BodyContains").Failf("assert", "the body does not contain %q", want)
  }
  return e.Owner
}

// bodyContains is the same assertion as a function for the Check method.
func bodyContains(want string) assertion.PayloadCheck {
  return func(p *assertion.Payload) error {
    if !bytes.Contains(p.Body, []byte(want)) {
      return fmt.Errorf("the body does not contain %q", want)
    }
    return nil
  }
}
```

Embed the mixin with the base of a protocol in a response type. The check
function also works without the mixin:

<!-- MDSYNC:go from:examples/mixin_test.go region:own_assertions_use -->
```go
type MyResp struct {
  httpenv.ResponseBase[*MyResp]

  BodyExt[*MyResp]
}

env, err := httpenv.NewWithResponse[*MyResp](
  func(*testing.T, *dokime.FactoryContext) http.Handler { return newHandler() },
)
if err != nil {
  t.Fatal(err)
}

env.Run(t, func(s *httpenv.ResponseSession[*MyResp]) {
  s.App.GET("/users/alice").Expect().
    Status(http.StatusOK).
    BodyContains("alice").
    Check(bodyContains("alice"))
})
```

For data of 1 protocol, embed the base of that protocol in place of
`ext.MixinBase`. An example is the headers of an HTTP response, with the base
`*httpenv.ResponseBase[Self]`. [gRPC](grpc.md) shows such an extension for the
details of a gRPC status.

`assertion.TestingT` has the same methods as `dokime.TestingT`, so each test
handle of dokime works with the functions of the package.

A `dokime.Reporter`, for example from `s.Reporter()`, also reports after the
end of its sub-session, for example from a goroutine of the application. Then
the report goes to the nearest parent test that still runs. `Helper()` of the
handle marks its caller as a helper only of the test of the sub-session,
because `testing.T.Helper` works for 1 test. So such a late report names the
line in your helper or in the assertion package, and not the line that called
the helper.

## httpexpect: `github.com/sollniss/dokime/x/httpexpect`

`dokimex` does not include `httpexpect`, because `httpexpect` needs many
modules. `dokimehttpexpect.New` gives each session an `App` with both APIs. The
requests of both APIs use the test client of dokime, so `env.RunInBubble`
works:

<!-- MDSYNC:go from:examples/httpexpect_test.go region:httpexpect_standalone -->
```go
env, err := dokimehttpexpect.New(func(_ *testing.T, _ *dokime.FactoryContext) http.Handler {
  return newHandler()
})
if err != nil {
  t.Fatal(err)
}

env.Run(t, func(s *dokimehttpexpect.Session) {
  s.App.HTTPExpect().GET("/users/alice").
    Expect().
    Status(http.StatusOK).
    JSON().Object().HasValue("name", "alice")

  // The request methods of dokime, such as DELETE, are also available.
  // If you do not need a chain of httpexpect methods, use them.
  s.App.DELETE("/users/alice").Expect().Status(http.StatusNoContent)
})
```

> **NOTE:** `WithBeforeRequest` and `WithAfterRequest` hooks apply to these requests.
> Interceptors from `WithDefaultSendOptions`, such as the `openapi`
> interceptor, apply only to `Send`.

## Postgres with pgx: `github.com/sollniss/dokime/x/pgxstore`

This module has a store for an application that uses
[pgx](https://github.com/jackc/pgx) without `database/sql`. The store gives
the application a `*pgxpool.Pool`. Each test gets its own database, which
behaves as in production. dokime copies a template database for each test and
removes the copy at the end:

<!-- MDSYNC:go from:integration/pgx_template_test.go region:pgx_template -->
```go
env, err := httpenv.New(
  func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
    return newPoolHandler(pgxstore.Pool(s)) // pgxstore.Pool(s) returns the *pgxpool.Pool of the test.
  },
  pgxstore.WithTemplate(pgDSN, pgTemplate),
)
```

Each sub-session gets a copy of the database of its parent and can run in
parallel. dokime routes each call by the session in its context. So the
application must give the request context to pgx. While a sub-session has a copy,
a call without a session fails. `pgxstore.WithoutSubSessionCopies` disables the
sub-session copies.

On a small schema, a test took about 40 milliseconds. Larger templates take
longer to copy. `pgxstore.WithWarmCopies(n)` keeps n copies ready. The copies
stay on the server, so call `pgxstore.DropLeftoverCopies` in `TestMain`.

The fixture function receives the pool of the test:

<!-- MDSYNC:go from:integration/pgx_template_test.go region:pgx_fixtures -->
```go
dokime.WithFixture(func(ctx context.Context, pool *pgxpool.Pool, modFn func(*Item)) (Item, error) {
  item := Item{Name: "default-item"}
  modFn(&item) // The caller can change any field.
  id, err := insertItemPgx(ctx, pool, item.Name)
  if err != nil {
    return Item{}, err
  }
  item.ID = id
  return item, nil
}),
```

The store records statements. `Calls`, `SpanCalls`, and the rules work as on
the [SQL store](stores.md#statements-of-the-application). The rules of
`StoreHandle.On` apply to each call, but not to a `pgx.Batch` or to
`CopyFrom`. A string with 2 or more statements is 1 call. A fault in a
transaction aborts the transaction on the server. An injected fault is a
`*pgconn.PgError`, for example SQLSTATE 40001 for `FaultConflict`.

`pgxstore.WithMigrator` creates the template from your migrations and reuses
the template until the migrations change. The server must be Postgres 13 or
later. See the [package documentation](../x/pgxstore/template.go).

To run each test in 1 transaction, use the `database/sql` driver of pgx with
the SQL store. Give this dialect to the SQL store to get pgx errors:

<!-- MDSYNC:go from:integration/store_calls_test.go region:pgx_dialect -->
```go
sqlstore.WithDB(db,
  dokime.WithDialect(pgxstore.Dialect()), // Errors as *pgconn.PgError.
),
```

## TCP faults: `github.com/sollniss/dokime/x/toxiproxy`

This module tests the clients and drivers of the application during network
faults. The module embeds Toxiproxy, so it needs no Docker. `WithClient` uses
an external Toxiproxy server. `WithBackend` uses any other backend. The steps:

1. Add `toxiproxy.WithUpstream(name, dependencyAddress)` to the environment.
   `dependencyAddress` is the `host:port` of the real upstream.
2. In the factory, give the application `toxiproxy.AddrFor(s, name)` or the dialer
   from `toxiproxy.DialerFor(s, names...)`. The dialer uses the proxy only for
   registered addresses and keeps the URL, `Host`, and TLS server name.

Embed `toxiproxy.ProxyMixin` in a custom session for `s.Proxy("payments")` and
`s.Dialer(...)`. Otherwise use `toxiproxy.ProxyFor(s, name)`. A handle fails the
test on an error, as in `s.Proxy("payments").WhileDown(fn)`:

- `Add` applies 1 or more toxics as 1 fault.
- `During` applies toxics while a function runs.
- `Down` returns an outage. The proxy stays off until you restore all outages.
- `Control()` returns a control for other goroutines. A control returns
  errors, such as `ErrClosed` and `ErrInvalidToxic`. It does not fail the
  test.
- `History()` returns all tried changes. The extension logs them on a failure.

Each top-level test gets its own proxy. Sub-sessions and workers remove their own
faults. A failure in `Concurrent` stops only its worker.

> **CAUTION:** For independent sub-sessions, use separate proxies and clients.
> Sub-sessions and workers share the proxy and the connection pool of the
> application.

The proxy uses real TCP, so use `Run`, not `RunInBubble`. `DOKIME_SEED` does
not seed the jitter and the toxicity. After you remove a fault, lost data and closed
connections do not come back. For a deterministic failure of 1 request, use
egress rules. For deterministic faults on a fake upstream, use
[netfault](upstreams.md#network-faults). See [TCP faults](toxiproxy.md) and
the [examples](../x/toxiproxy/example_test.go).

## Redis with go-redis: `github.com/sollniss/dokime/x/redisstore`

This module registers a `*redis.Client` as a store. The store records commands
and applies the rules of `StoreHandle.On`, as the
[SQL store](stores.md#statements-of-the-application) does. The verb is the
command. The targets are the keys. dokime cannot roll back Redis. So
`WithFactory` creates a client for each test, for example on its own
[miniredis](https://github.com/alicebob/miniredis) server:

<!-- MDSYNC:go from:x/redisstore/example_test.go region:redis_store -->
```go
env, err := httpenv.New(
  func(
    _ *testing.T, s *dokime.FactoryContext,
  ) http.Handler {
    return newCartHandler(redisstore.Redis(s))
  },
  redisstore.WithFactory(func(t *testing.T) *redis.Client {
    mr := miniredis.RunT(t) // Each test gets its own server.
    return redis.NewClient(&redis.Options{Addr: mr.Addr()})
  }),
)
if err != nil {
  t.Fatal(err)
}

env.Run(t, func(s *httpenv.Session) {
  cache := s.Store[*redis.Client]()
  resp := s.App.POST("/cart/alice").Expect().Status(http.StatusNoContent)
  cache.SpanCalls(resp.Span(), "write cart:*").Count(1)

  // The server is a replica after a failover.
  cache.On("HSET").Fail(dokime.FaultReadOnly)
  s.App.POST("/cart/alice").Expect().Status(http.StatusServiceUnavailable)
})
```

`FaultConflict` on `EXEC` returns `redis.TxFailedErr` and runs no command of
the transaction. `FaultReadOnly` is a `READONLY` error. The store records the
commands of a pipeline, but no rule applies to them.

## Databases in containers: `github.com/sollniss/dokime/x/containers`

This module starts a database in a container for the `TestMain` of a package.
It uses the [testcontainers-go](https://golang.testcontainers.org/) library,
so it needs Docker or a compatible runtime:

```go
pg, err := containers.Postgres(context.Background())
if err != nil {
  return err
}
defer pg.Stop()
db, err := sql.Open("postgres", pg.DSN)
```

`containers.MySQL` starts MySQL. `containers.Image` and `containers.Database`
change the image and the name of the database. If a start fails, the module
tries again, up to 4 times.

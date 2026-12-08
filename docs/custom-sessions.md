# Custom sessions

If `*httpenv.Session` does not have the fields that you need, define your own
session type. Then create the environment with `NewCustomEnvironment`. For
example, give each HTTP API its own field:

<!-- MDSYNC:go from:examples/snippets_test.go region:custom_app -->
```go
type MySession struct {
  dokime.SessionBase[*MySession]

  API   httpenv.App
  Admin httpenv.App
}

env, err := dokime.NewCustomEnvironment(
  func(_ *testing.T, s *dokime.FactoryContext) *MySession {
    return &MySession{
      API:   httpenv.NewApp(s, newHandler()),
      Admin: httpenv.NewApp(s, newHandler()),
    }
  },
)
```

`dokime.SessionBase` gives the session its methods. `Run` and `Concurrent` use
the type `*MySession`. The factory leaves the session base at its zero value.
`NewCustomEnvironment` sets it.

For a response type of your own, use `httpenv.AppOf`. Also embed
`httpenv.CallsAs` with the same type. For only 1 app, use
`httpenv.NewWithResponse` instead:

<!-- MDSYNC:go from:examples/snippets_test.go region:custom_session_response -->
```go
type MySession struct {
  dokime.SessionBase[*MySession]
  // The recorded calls have the type *MyResp.
  httpenv.CallsAs[*MyResp]

  API   httpenv.AppOf[*httpenv.DefaultRequest[*MyResp], *MyResp]
  Admin httpenv.AppOf[*httpenv.DefaultRequest[*MyResp], *MyResp]
}

env, err := dokime.NewCustomEnvironment(
  func(_ *testing.T, s *dokime.FactoryContext) *MySession {
    return &MySession{
      API:   httpenv.NewAppOf[*httpenv.DefaultRequest[*MyResp], *MyResp](s, newHandler()),
      Admin: httpenv.NewAppOf[*httpenv.DefaultRequest[*MyResp], *MyResp](s, newHandler()),
    }
  },
)
```

Every session implements `dokime.Session`, also the `*dokime.FactoryContext`.
So each package gives a handle such as the database in 2 forms:

- A function that takes any `dokime.Session`, such as `sqlstore.DB(s)`. The
  function works in a test, a factory, a hook, and any session.
- A mixin that a custom session embeds, such as `sqlstore.DBMixin`. The mixin
  adds a short method, such as `s.DB()`. `httpenv.CallsAs`, `grpcenv.RPCsAs`,
  `mailenv.MessagesAs`, and `websocket.ConnsAs` also give the handle the
  type of the session.

## Helpers of other packages

To give a function of another package a short name, embed the mixin of that
package. A method of your own also works:

<!-- MDSYNC:go from:examples/session_mixin_test.go region:session_mixin -->
```go
type ShopSession struct {
  dokime.SessionBase[*ShopSession]
  // DBMixin is an embedded mixin, so its methods become methods of the
  // session: s.DB().
  sqlstore.DBMixin

  App httpenv.App
}

// Users is a method of your own, with a name of your choice.
func (s *ShopSession) Users() *sql.DB { return sqlstore.DB(s) }
```

These packages have a mixin:

| Mixin                     | Adds                                                     | Function                                                                             |
| ------------------------- | -------------------------------------------------------- | ------------------------------------------------------------------------------------ |
| `httpenv.CallsAs[R]`      | `s.Egress()`, `s.HTTPUpstream(name)`, `s.EgressClient()` | `httpenv.EgressFor(s)`, `httpenv.UpstreamFor(s, name)`, `httpenv.EgressClientFor(s)` |
| `sqlstore.DBMixin`        | `s.DB()`                                                 | `sqlstore.DB(s)`                                                                     |
| `netfault.NetworkMixin`   | `s.Network(name)`                                        | `netfault.NetworkFor(s, name)`                                                       |
| `x/grpcenv.RPCsAs[R]`     | `s.GRPCUpstream(name)` and `s.Wrap(...)`                 | `grpcenv.UpstreamFor(s, name)`                                                       |
| `x/mailenv.MailMixin`     | `s.MailUpstream(name)` and `s.Outbox()`                          | `mailenv.UpstreamFor(s, name)` and `mailenv.OutboxFor(s)`                            |
| `x/pgxstore.PoolMixin`    | `s.Pool()`                                               | `pgxstore.Pool(s)`                                                                   |
| `x/redisstore.RedisMixin` | `s.Redis()`                                              | `redisstore.Redis(s)`                                                                |
| `x/fake.FakeMixin`        | `s.Fake`                                                 | `fake.NewFakeMixin(s).Fake`                                                          |
| `x/websocket.DialMixin`   | `s.Dial(req)` and `s.Accept(upstream)`                   | `websocket.Dial(s, req)`                                                             |
| `x/toxiproxy.ProxyMixin`  | `s.Proxy(name)` and `s.Dialer(names...)`                 | `toxiproxy.ProxyFor(s, name)` and `toxiproxy.DialerFor(s, names...)`                 |

If 2 embedded mixins have a method with the same name, the call does not
compile. Then hold the mixins in named fields:

```go
type Session struct {
  dokime.SessionBase[*Session]

  SQL sqlstore.DBMixin   // s.SQL.DB()
  Main other.DBMixin     // s.Main.DB()
}
```

A method of a mixin replaces the method of `dokime.SessionBase` with the same
name. An example is the `Invoke` of `httpenv.CallsAs`, which gives typed calls
in the result. The methods of `SessionBase` are 1 level deeper in the session
than the mixins. So a call of such a method always compiles, also after a new
version of dokime adds a method with the same name to `SessionBase`. To call the method of
`SessionBase`, select it through the field: `s.SessionBase.Invoke(...)`.

`dokimex.Session` embeds these mixins:

- `httpenv.CallsAs`
- `fake.FakeMixin`
- `sqlstore.DBMixin`
- `netfault.NetworkMixin`

The default `httpenv.Session` embeds only `httpenv.CallsAs`.

Each sub-session and each worker gets a copy of the session. dokime binds the
mixins, helpers, and apps of the copy to the child session. So each helper and
each app must be in a value field of its own. It must not be behind one of
these types:

- A pointer.
- A slice.
- A map.
- An array.
- A channel.

If a helper or an app is behind one of these types, `NewCustomEnvironment`
returns an error. Fields without a helper or an app can have any type. To keep
a helper or an app behind such a type, add `dokime.WithRebind(...)`. The
function of `dokime.WithRebind` receives the parent session and the bound
child, sets these fields, and returns the child.

## Helpers

A helper is a field of a custom session whose methods use the session. A
helper that embeds `dokime.Self` gets an `Owner` field. dokime sets `Owner` to
the session of each copy, so a failure goes to the correct test. The zero value
of a helper is ready to use:

<!-- MDSYNC:go from:examples/lifecycle_test.go region:session_helpers -->
```go
// checkoutSession is the session of a checkout application that sends charges
// to a payments upstream.
type checkoutSession struct {
  dokime.SessionBase[*checkoutSession]
  httpenv.CallsAs[*httpenv.DefaultResponse]

  App      httpenv.App
  Tenant   tenant
  Payments payments
}

// tenant gives every test its own tenant. A typed request hook sends the tenant
// with every request. The fake of the payments upstream checks that the
// application forwarded the tenant.
type tenant struct {
  dokime.Self[*checkoutSession]

  ID string
}

// BeforeEach selects the tenant with the seeded random generator of the
// session, so the tenant is the same on every run.
func (tn *tenant) BeforeEach() {
  tn.ID = fmt.Sprintf("tenant-%d", tn.Owner.Rand().IntRange(1000, 9999))
}
```

In a worker, a call to `Fatal` through `Owner` stops only that worker. The rules for
fields above also apply to helpers. If a helper is behind an interface, the
test fails when dokime creates the session. A sub-session gets a copy of the
other fields. Its changes do not go back to the parent session.

A field that must create a value again for each copy implements
`dokime.Binder`. dokime calls its `Bind(t *testing.T, c *dokime.FactoryContext)`
method on every bound copy. Examples are a seeded source of fake data or an
assertion library that needs the `*testing.T` of the test.

## Hooks of helpers

`BeforeEach` and `AfterEach` methods of helpers run once for each top-level
test, on the root session, in this sequence:

1. `BeforeEach` of the helpers, in field order.
2. `BeforeEach` hooks of the environment.
3. The test body and all sub-sessions, also the parallel sub-sessions.
4. `AfterEach` hooks of the environment.
5. `AfterEach` of the helpers, in reverse field order.

Sub-sessions and workers start with a copy of the values that `BeforeEach` set.
`AfterEach` sees only the root helper. So a final check over all sub-sessions
reads shared data, such as the value of a `dokime.Key` or the call log of the
upstreams. `AfterEach`
also runs if the test failed:

<!-- MDSYNC:go from:examples/lifecycle_test.go region:helper_hooks -->
```go
// payments sets egress rules for the payments upstream. When the test ends,
// payments checks that the application got every failure that the test set.
type payments struct {
  dokime.Self[*checkoutSession]

  failures int
}

// FailNext fails the next n charges at the transport level. Later charges reach
// the fake.
func (p *payments) FailNext(n int) {
  p.failures += n
  p.Owner.Egress().On("POST " + chargesURL).Times(n).ReturnError(io.ErrUnexpectedEOF)
}

// AfterEach checks that the application sent more charges than the number of
// failures that the test set. Without this check, a test with too few charges
// passes but does not test the retry path.
func (p *payments) AfterEach() {
  attempts := p.Owner.Upstream[string]("payments").Calls("POST /v1/charges").Len()
  if p.failures > 0 && attempts <= p.failures {
    p.Owner.T().Errorf(
      "payments: %d failure(s) programmed, but only %d charge(s) attempted: the retry path was not exercised",
      p.failures, attempts,
    )
  }
}
```

Hooks and `Bind` follow the method promotion of Go. If 2 embedded helpers
have the same hook, `NewCustomEnvironment` returns an error.

# TCP faults

The module `github.com/sollniss/dokime/x/toxiproxy` adds TCP faults such as
latency, outages, and connection resets to tests. It puts a
[Shopify Toxiproxy](https://github.com/Shopify/toxiproxy) proxy between the
application and an upstream. The [extensions](extensions.md#tcp-faults-githubcomsollnissdokimextoxiproxy)
page shows the short version.

The module is a separate Go module. The `dokime` package and the `dokimex`
package do not import it. The default backend runs Toxiproxy `v2.12.0` in the
test process, so you do not need these things:

- Docker
- A second process
- A listener for an `HTTP` control API
- A global configuration of the logger or of the metrics of the process

## Start with a normal Go test

If you have the `host:port` address of a real upstream, a test needs only
this code:

<!-- MDSYNC:go from:x/toxiproxy/example_test.go region:toxiproxy_new -->
```go
proxy := toxiproxy.New(t, dependency.Listener.Addr().String())
// Give proxy.Addr() or proxy.DialContext to the client of the upstream.
fault := proxy.Add(toxiproxy.Latency(100*time.Millisecond, 0))
// Send requests through the proxy while the fault is active.
fault.Remove()
```

`New` registers the cleanup of the proxy immediately. Every fault also
registers its own cleanup, so you do not have to remove a fault. If a cleanup
fails, it fails the test. The other cleanups still run.

When `New` returns, the proxy listens, but `New` does not check that the
upstream is available. The application must connect through the proxy. A
connection that is already open to the upstream stays outside the proxy.

## Register with a dokime environment

Give the option `toxiproxy.WithUpstream("payments", dependencyAddress)` to
the function that creates the environment. The option is a
`dokime.EnvironmentOption`, so `HTTP` environments, gRPC environments, and
environments from `NewCustomEnvironment` all accept it. In the application
factory, configure the client of the upstream to use the proxy before the
client dials. Choose 1 of these 2 ways:

- `toxiproxy.AddrFor(s, "payments")` returns the proxy address. Give this address
  to the client.
- `toxiproxy.DialerFor(s, "payments", "orders")` returns a dialer. A dial to
  the address of a named upstream goes through the proxy of that upstream.
  Every other dial goes directly to its address, so 1 `http.Transport` can
  serve the whole application. Every request keeps its `URL`, its `Host`, and
  its TLS server name.

The dialer treats all loopback hosts as equal, so a dial to `localhost:5432`
goes to the upstream that you registered as `127.0.0.1:5432`. For gRPC, give
the `Dial` method of the dialer to `grpc.WithContextDialer`.

To use the proxies directly from the session, embed the mixin in your custom
session:

```go
type Session struct {
  dokime.SessionBase[*Session]
  toxiproxy.ProxyMixin

  App httpenv.App
}
```

The zero value of the mixin is ready to use. `NewCustomEnvironment` binds the
mixin to every session, and to the copy that every sub-test and every worker
gets. The mixin adds the `Proxy(name)` and `Dialer(names...)` methods. It
opens a proxy only at the first use of that proxy.

```go
env.Run(t, func(s *Session) {
  s.Proxy("payments").WhileDown(func() {
    s.App.GET("/charge").Expect().Status(http.StatusServiceUnavailable)
  })
  s.App.GET("/charge").Expect().Status(http.StatusOK)
})
```

Without a custom session, `toxiproxy.ProxyFor(s, "payments")` returns the
same handle. A custom session can also have a `toxiproxy.Proxy` field. Set the
field to `toxiproxy.Field("payments")` in the factory. dokime binds this field
to every sub-test and every worker, in the same way as the mixin.

The registry opens a proxy once for each top-level test, at the first use. If
each test starts its own upstream, use `WithUpstreamFunc`. The function of
`WithUpstreamFunc` returns the upstream address once for each top-level test. Register the
cleanup of that upstream through the `dokime.UpstreamContext`. The proxy
closes before the upstream closes.

## Faults and outages

| Function | Effect |
|---|---|
| `Latency(delay, jitter)` | The proxy delays the traffic by `delay`. The backend adds or removes a random time of at most `jitter` |
| `Bandwidth(rate)` | Each connection has a limit of `rate` KB per second |
| `Timeout(after)` | The proxy stops the data, then closes the connection after the timeout. The value 0 stops the data until you remove the toxic |
| `ResetPeer(after)` | The proxy resets the TCP connection immediately or after a delay |
| `SlowClose(delay)` | The proxy waits for `delay` before it closes a connection |
| `LimitData(bytes)` | The proxy closes the connection after the byte limit in the selected direction |
| `Slicer(averageSize, variation, delay)` | The proxy sends the data of the stream in small parts |
| `Custom(typeName, attributes)` | The toxic can have any type that the backend knows |

Every function in the table accepts `WithDirection(Upstream)` or
`WithDirection(Downstream)`, and `WithToxicity(probability)`. The default
direction is `Downstream`. The default toxicity is 1. The backend applies
the toxicity once for each connection, not for each request.

> **CAUTION:** Give `Toxicity` a value above 0 if you create a `Toxic`
> struct directly. A struct with a zero `Toxicity` never applies.

The package validates each duration against the time unit of the backend. For
most toxics, a duration must be a whole number of milliseconds. For `Slicer`,
it must be a whole number of microseconds. The package rejects an invalid
toxic before the toxic reaches the backend.

A proxy has these methods for faults and outages:

- `Add(toxics...)` applies 1 or more toxics as 1 `Fault`. After a successful
  `Remove()` call, later calls to `Remove()` do nothing. If `Remove()` fails,
  the cleanup retries it. If the backend rejects 1 toxic of a group, the
  package rolls back the whole group.
- `During(fn, toxics...)` applies a fault while a function runs. When the
  function returns, panics, or stops the test, `During` removes the fault.
- `Down()` returns an `Outage`. `Restore()` ends that outage. If more
  than 1 outage is open, the proxy stays down until every outage ends.
  `WhileDown(fn)` keeps an outage open while a function runs.
- `History()` returns every control change that the package tried, as a
  list of `Event` values. If a change failed, the `Err` field of its event is
  not nil. When the top-level test of the proxy fails, the package logs the
  history. The history records the configuration, not the traffic.

## Controls that return errors

The handles of the previous sections fail the test on an error and stop it.
Use them only on test goroutines. On every other goroutine, such as a
goroutine of the application, use the controls, which return errors:

| Handle | Control |
|---|---|
| `New(t, address, opts...)` | `NewControl(t, address, opts...)` |
| `ProxyFor(s, name)` | `ControlFor(s, name)` |
| `proxy.Add(toxics...)` | `proxy.Control().Add(toxics...)` |
| `proxy.Down()` | `proxy.Control().Down()` |
| `fault.Remove()` | `fault.Control().Remove()` |
| `outage.Restore()` | `outage.Control().Restore()` |

Use `errors.Is` to find `ErrClosed` and `ErrInvalidToxic` in the error of a
control. The `DialContext` methods of `Proxy` and `Control`, and the methods
of `Dialer`, always return errors. A failed dial can be the result that the
test expects.

## Workers and sub-tests

A proxy belongs to the top-level test that opened it. A handle from
`ProxyFor`, from the mixin, or from a bound field reports to the session that
got it. If such a handle fails in a `Concurrent` worker, it stops only that
worker. The other workers continue. A handle from `New` or from
`Proxy.ForTest` reports to a plain `*testing.T`.

When a sub-test ends, dokime removes the faults that the handles of that
sub-test added. The faults of the parent test stay active. A worker shares the
cleanup of the test that contains it. To end a fault in a worker before that
test ends, call `Remove()`. `During` also ends its fault before it returns.

> **CAUTION:** For independent sub-tests, use separate proxies and separate
> clients. Every handle controls the same proxy. The application uses 1
> connection pool.

When you remove a fault, the configuration returns to its state before the
fault. Lost bytes and closed connections do not come back.

## Backends and options

- `WithClient(toxiclient.NewClient(controlEndpoint))` uses an external
  Toxiproxy server. `toxiclient` is `github.com/Shopify/toxiproxy/v2/client`.
  The package creates proxies with unique names on that server and deletes
  only those proxies. The package never resets or stops the server. Control
  requests use the `HTTP` configuration of the client. The default timeout of
  the client is 30 s.
- `WithBackend(open)` replaces the backend. `Backend` is a small interface
  that adds and removes a toxic, starts or stops the listener, and closes the
  proxy.
- `WithListen(address)` sets the listen address. The default is `127.0.0.1:0`.
  With port 0, the proxy gets a free port below the ephemeral range of the
  system. An outage releases the port, but the system never gives such a port
  to a listener on port 0 or to an outgoing connection. So the restore finds
  the port free, also while parallel tests open sockets.
- `WithAddress(func(listen string) string)` converts the listen address into
  the address that the application dials. If Docker maps the port or the
  Toxiproxy server is on another host, use this option.
- `WithNamePrefix(prefix)` changes the prefix of the proxy names. The default
  is `dokime`. Use it to see which group of tests created a proxy on a shared
  Toxiproxy server.
- `WithLogger(logger)` sets the `zerolog` logger of the in-process Toxiproxy
  server.

Options are plain values, so you can create a slice of options once and reuse
it for every `WithUpstream` call. The listen address and the upstream address
are on the network of the Toxiproxy server. If you set a port that is not 0,
tests with the same configuration cannot run concurrently.

With an external Toxiproxy server, a response can fail to arrive after the
server applied the request. The package then rolls back the request. If the
rollback fails, the cleanup retries it. If the server does not become
available again, the package cannot remove its proxies.

> **CAUTION:** Use a new Toxiproxy server for each run if failed test
> processes must not affect other tests.

## Limits

- The package uses real TCP, not fake time. Use `env.Run`, not `RunInBubble`.
  In a dokime bubble, the registry returns an error before it opens a socket.
  `New` cannot detect a `testing/synctest` bubble, so do not call `New` in a
  bubble.
- The faults are not deterministic. `s.Rand()` and `DOKIME_SEED` have no effect
  on the backend, which selects its own random values for the toxicity and for
  `jitter`. In the test, check the result, not the exact times. For
  deterministic faults between the application and a fake upstream, use
  [netfault](upstreams.md#network-faults).
- The package applies faults only to TCP, not to UDP, QUIC, DNS, the CPU, the
  disk, or a process. `Slicer` sends a TCP stream in small parts, but it does
  not remove data from the stream.
- When the in-process Toxiproxy server stops, the cleanup blocks until the
  shutdown is complete. The shutdown can wait for a dial to the upstream. If
  you must be able to stop the cleanup, use an external Toxiproxy server.
- The egress rules of dokime still apply. Use the egress rules for these tests:
  - Deterministic failures of 1 request
  - Backoff tests with a fake clock
  - Tests that check the outbound requests of the application

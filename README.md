# dokime

dokime is a framework for integration tests of Go services:

- Real servers. Tests send requests to the real HTTP or gRPC handlers of the
  application. The test uses no fake of the application.
- Deterministic tests. Each test gets a random generator with a seed from the
  package and the name of the test. So a failed test fails again in the same
  way on the next run.
- Isolation for each test. Each test runs in its own SQL transaction, and
  each sub-session in a savepoint. dokime rolls them back, so you never write
  cleanup queries.

## Install

```sh
go get github.com/sollniss/dokime
```

dokime needs Go 1.27 or later. Each package under `x/` is a separate module,
for example `github.com/sollniss/dokime/x/grpcenv`. Get only the modules that
you use.

## Your first test

The test below is the complete test file of the
[`userapi`](examples/tour/userapi/userapi.go) service. This small service for
users keeps the users in SQLite:

<!-- MDSYNC:go from:examples/tour/step1/users_test.go -->
```go
package step1_test

import (
  "fmt"
  "net/http"
  "path/filepath"
  "testing"

  "github.com/sollniss/dokime/examples/tour/userapi"
  "github.com/sollniss/dokime/httpenv"
)

func TestCreateUser(t *testing.T) {
  db, err := userapi.Open(filepath.Join(t.TempDir(), "users.db"))
  if err != nil {
    t.Fatal(err)
  }
  t.Cleanup(func() { _ = db.Close() })

  // httpenv.Run serves the real handler of the application on an HTTP
  // server and gives the test a session. s.App sends requests to the
  // application. Expect sends the request. Status checks the response.
  httpenv.Run(t, userapi.New(db, http.DefaultClient), func(s *httpenv.Session) {
    var alice userapi.User
    s.App.POST("/users").
      JSON(userapi.NewUser{Name: "alice", Email: "alice@example.com"}).
      Expect().
      Status(http.StatusCreated).
      As(&alice) // Decode the JSON body into alice.

    s.App.GET(fmt.Sprintf("/users/%d", alice.ID)).Expect().Status(http.StatusOK)
    s.App.GET("/users/0").Expect().Status(http.StatusNotFound)
  })
}
```

The application runs on a real HTTP server. The requests go through a real
HTTP client. A request is sent only when the test calls the `Expect` method of
the request.

## The tour

The [tour](docs/tour.md) continues the first test in 5 more steps:

2. [1 environment, 1 transaction for each test](docs/tour.md#step-2-1-environment-1-transaction-for-each-test):
   `TestMain` creates the environment once. Each test runs in its own
   transaction.
3. [Fixtures and sub-sessions](docs/tour.md#step-3-fixtures-and-sub-sessions):
   entities with default values, and sub-tests in savepoints.
4. [Fake upstreams](docs/tour.md#step-4-fake-upstreams): fakes for the hosts
   that the application calls, checks of the calls, and errors for 1 test.
5. [Your own response type](docs/tour.md#step-5-your-own-response-type):
   assertions of your domain, and JSON queries.
6. [Your own session](docs/tour.md#step-6-your-own-session): helpers of your
   tests, and mixins of other packages.

The [showcase](examples/showcase/showcase_test.go) then uses everything
together in 1 test of a small orders service.

## Failures that repeat

Each test gets a random generator with a seed from the package path and the
test name. So a failed test gets the same data on the next run and fails in
the same way. [Determinism](docs/determinism.md) shows how to change the
seed, and the limitations.

## Limits

- The tests need a real database and a real server. The isolation needs a
  database with transactions, for example Postgres, MySQL, or SQLite.
- dokime does not control `math/rand` in the application.
  `WithDeterministicCrypto` can control `crypto/rand`.
- A `synctest` bubble works only with in-process transports, not with real TCP.
- dokime attributes the logs of the application to their test only for `slog`
  with `WithSlogDefault`, and for loggers that use `NewSlogHandler` or
  `s.Output()`.

## Documentation

The guide explains each topic in full:

- [Tour](docs/tour.md): from the first test to a session of your own, in 6
  steps.
- [Sessions and requests](docs/sessions.md): environments, requests,
  streams, WebSocket, hooks, invocations, and concurrent requests.
- [Logs and contexts](docs/logs.md): application logs in the test output, and
  the session in a context.
- [Stores and fixtures](docs/stores.md): store isolation, the SQL store,
  fixtures, links between entities, and faults in statements.
- [Upstreams](docs/upstreams.md): fake HTTP, WebSocket, and mail upstreams,
  assertions, rules, network faults, TLS, and adapters for other protocols.
- [gRPC](docs/grpc.md): tests of a gRPC application, and fake gRPC upstreams.
- [Custom sessions](docs/custom-sessions.md): sessions with your own fields,
  mixins, and helpers.
- [Extensions](docs/extensions.md): the packages under `x/`, for example JSON
  queries, pgx, Redis, Toxiproxy, and databases in containers, and your own
  assertions.
- [TCP faults](docs/toxiproxy.md): Toxiproxy faults and outages between the
  application and a real upstream.
- [Determinism](docs/determinism.md): seeds, the deterministic crypto, the fake
  clock of a bubble, and golden files.
- [Traces and profiles](docs/traces.md): the tasks of dokime in an execution
  trace, the profiler labels of the handlers, and observers for your own
  tools.

The [package documentation](https://pkg.go.dev/github.com/sollniss/dokime) has
the reference of each type and function.

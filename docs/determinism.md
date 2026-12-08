# Determinism

## Seeds

dokime seeds the generator of each test from the package path, the full test
name, and `DOKIME_SEED`. Without `DOKIME_SEED`, the value is 0. So 2 tests with the same name in 2 packages get different data. On a failure, dokime logs the seed:

```
dokime: RNG seed was 12345678 (from test name "TestFoo/create_user" in github.com/acme/app/users). A new run of the test gets the same seed.
```

Set `DOKIME_SEED` to a number to set the seed of the random generator in all tests. 
The failure message then names the value. The same value repeats the data, 
for any test order and
`-run` pattern:

```sh
DOKIME_SEED=42 go test -run TestFoo/create_user ./users
```

### Changes of the random values

A test gets the same random values on each run of the same code. These changes
give a test other values:

- A new name of the test or of a parent test, or a move to another package.
- A change in the number or the order of the values that the code reads from
  the same generator. If the factory gives `c.Rand()` to the application, the
  code of the application also counts.
- A new version of dokime, Go, or a library that reads from `s.Rand()`. A new
  version of dokime can change the seeds or how the internal code of dokime uses
  the generator.

Each sub-session and each worker of `Concurrent` has its own generator. So a
change in 1 sub-session does not change the values of the others.

If more than 1 goroutine reads from 1 generator at the same time, the scheduler
decides the order. Then the values can differ between runs. An example
is the application in parallel sub-sessions. The factory runs once for each
top-level test, so all requests use the generator of `c.Rand()`. For the
generator of the session that sent a request, use the `Rand` method of
`dokime.CoreOf(s)` in each request, with `s` from
`dokime.SessionFromContext(r.Context())`. A request from a
worker of `Concurrent` gets the session of the parent of the worker.

A seed from a failure log repeats a failure only with the same code and
versions. `go.mod` and `go.sum` fix the versions for a commit. A new version
can change the random values. So do not put them into golden files or expected
values. Compare the result with the values that the test created.

### Deterministic crypto

By default, values from `crypto/rand`, such as UUIDs and tokens, differ on each
run. `WithDeterministicCrypto` also seeds `crypto/rand` from the same seed. The
source of `crypto/rand` is global to the process, so the option is off by
default:

<!-- MDSYNC:go from:examples/snippets_test.go region:deterministic_crypto -->
```go
env, err := httpenv.New(func(_ *testing.T, _ *dokime.FactoryContext) http.Handler {
  return newHandler()
}, dokime.WithDeterministicCrypto())
```

- If the test or a parent calls `t.Parallel`, the test panics. If a sub-session
  calls `t.Parallel`, the sub-session fails.
- Sub-sessions continue the values of the parent.
- The option does not work with version 1.0.0 of the Go Cryptographic Module.
- The output is stable only within 1 Go version. Do not write golden files for
  signatures or ciphertexts.

## The fake clock of a bubble

`RunInBubble` runs the test in a `testing/synctest` bubble with a fake clock.
`s.Advance(d)` moves the clock forward by `d`:

<!-- MDSYNC:go from:examples/snippets_test.go region:bubble -->
```go
env.RunInBubble(t, func(s *httpenv.Session) {
  var contract struct {
    ID string `json:"id"`
  }
  s.App.POST("/contracts").JSON(data).Expect().
    Status(http.StatusCreated).
    As(&contract)
  id := contract.ID

  s.App.GET("/contracts/" + id).Expect().Status(http.StatusOK)

  s.Advance(2 * 365 * 24 * time.Hour)

  s.App.GET("/contracts/" + id).Expect().Status(http.StatusGone)
})
```

Inside a bubble, `Eventually` calls `synctest.Wait()` before each poll. HTTP
requests use an in-process transport, so server goroutines do not stop the
clock. A call to `s.Run` panics, because Go does not allow `t.Run` in a bubble.
Use `Concurrent` or separate top-level tests instead.

On an upstream with network faults of package `netfault`, the network moves the
fake clock. In a bubble, each part of the data arrives at least 1ns after the
part before it. Without this rule, HTTP/2 writes its control frames in an order
that changes on each run. Thus a request takes a few nanoseconds more than the
latency of its faults. HTTP/2 can group its frames differently on each run, so
the number of extra nanoseconds can change. Round a duration to microseconds
before a check of its value, for example with `d.Round(time.Microsecond)`.

## Golden files

dokime has no golden files of its own. Give a library for golden files a body
from dokime. The body can be the body of a response, of a sent request, or of
a mail part. This example uses [go-snaps](https://github.com/gkampitakis/go-snaps):

<!-- MDSYNC:go from:examples/golden/golden_test.go region:golden -->
```go
// The test sets the values that go into the snapshot. Values from
// s.Rand() can change with a new version of dokime.
alice := s.Fixture[userapi.User](fixture.Set(func(u *userapi.User) {
  u.Name = "alice"
  u.Email = "alice@example.com"
}))

resp := s.App.POST(fmt.Sprintf("/users/%d/verify", alice.ID)).Expect().
  Status(http.StatusOK)

// The response. match.Any replaces the ID, because on some databases
// the ID depends on the tests that ran before.
snaps.MatchJSON(t, resp.Body(), match.Any("id"))

// The request that the application sent to the fake upstream.
check := s.HTTPUpstream("verify").Calls("POST /v1/checks").Count(1).Last()
snaps.MatchJSON(t, check.Sent().Body())
```

go-snaps names each snapshot after the test. In a sub-session, give it the `t`
of the sub-session. `UPDATE_SNAPS=true go test` writes the snapshots again.
Call `snaps.Clean` in `TestMain` after `m.Run`. Then go-snaps finds the
snapshots of tests that no longer exist:

<!-- MDSYNC:go from:examples/golden/golden_test.go region:golden_clean -->
```go
code := m.Run()

// snaps.Clean reports the snapshots of tests that no longer exist. With
// UPDATE_SNAPS=clean, it removes them. Sort keeps the order of the
// snapshots in the file stable.
dirty, err := snaps.Clean(m, snaps.CleanOpts{Sort: true})
if err != nil {
  return setupFailed(err)
}
if dirty {
  return 1
}
return code
```

Other libraries for golden files, for example goldie or autogold, work in the
same way: give them the body.

### Values in golden files

A golden file needs the same values on each run, in each order of the tests,
and with `go test -run`. Values that the test sets, for example with
`fixture.Set`, are stable. So are the values that the application computes
from them.

The values below can change. Set these values in the test. You can also
replace them with a placeholder of go-snaps, for example `match.Any`:

- Values from `s.Rand()`. They are stable for 1 version of the code and of each
  library. A new version of dokime can change them. See
  [Changes of the random values](#changes-of-the-random-values).
- IDs from the database. The rollback at the end of a test resets them only on
  some databases:

  - SQLite with `sqlstore`. The IDs are stable. The rollback resets the row
    IDs.
  - Postgres with `sqlstore`. The IDs are not stable. A rollback does not
    reset a sequence.
  - MySQL with `sqlstore` or `mysqlstore`. The IDs are not stable. A rollback
    does not reset `AUTO_INCREMENT`.
  - Postgres with `pgxstore`. The IDs are stable. Each test gets its own copy
    of the template database.
  - `sqlstore.WithCopies`. The IDs are stable. Each test gets its own copy of
    the template database.

  If the IDs are not stable, they depend on the tests that ran before in the
  same process.
- Time values. The fake clock of a bubble starts at the same time on each run, but
  only for the code in the bubble. The clock of the database, for example
  `now()` in SQL, is always real.
- Headers. The `Date` header changes on each run. Compare only the headers
  that you need, not all headers.

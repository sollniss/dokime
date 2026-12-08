# Tour

The tour builds a test for a small service in 6 steps. Each step adds 1 idea to
the test of the step before. All steps test the same service for users, the
[`userapi`](../examples/tour/userapi/userapi.go) service. This service keeps
users in SQLite. One endpoint of the service calls the upstream
`verify.example`. Each step is a complete package in
[examples/tour](../examples/tour), so `go test ./tour/...` in `examples` runs
them all.

Step 1, the first test, is in the [README](../README.md#your-first-test).

## Step 2: 1 environment, 1 transaction for each test

Step 1 opens a new database for each test. Usually all tests share 1
database, for example on a Postgres server. Then each test needs its own
transaction. The application must use that transaction. So an environment
builds the application for each test.

The factory of the environment gets a `*dokime.FactoryContext`.
`sqlstore.DB(s)` returns the database inside the transaction of the test.
`TestMain` creates the environment once. All tests of the package share the
environment. `sqlstore.WithDB` registers the database:

<!-- MDSYNC:go from:examples/tour/step2/users_test.go region:tour_environment -->
```go
// env is the environment of all tests of the package.
var env *httpenv.Environment

func TestMain(m *testing.M) {
  os.Exit(run(m))
}

// run returns the exit code, so that its deferred cleanups run before
// [os.Exit].
func run(m *testing.M) int {
  dir, err := os.MkdirTemp("", "users")
  if err != nil {
    return setupFailed(err)
  }
  defer os.RemoveAll(dir)

  // 1 database for all tests.
  db, err := userapi.Open(filepath.Join(dir, "users.db"))
  if err != nil {
    return setupFailed(err)
  }
  defer db.Close()

  env, err = httpenv.New(
    func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
      // sqlstore.DB(s) is the database inside the transaction of
      // the test.
      return userapi.New(sqlstore.DB(s), http.DefaultClient)
    },
    sqlstore.WithDB(db),
  )
  if err != nil {
    return setupFailed(err)
  }
  return m.Run()
}
```

The tests share 1 database, but they do not see the data of each other:

<!-- MDSYNC:go from:examples/tour/step2/users_test.go region:tour_isolation -->
```go
// TestCreateUser and TestCreateUser_NameIsTaken both create the user "alice".
// The name must be unique. Each test runs in its own transaction. dokime rolls
// the transaction back at the end of the test. So no test sees the alice of
// the other test.
func TestCreateUser(t *testing.T) {
  env.Run(t, func(s *httpenv.Session) {
    s.App.POST("/users").JSON(userapi.NewUser{Name: "alice"}).Expect().
      Status(http.StatusCreated)
  })
}

func TestCreateUser_NameIsTaken(t *testing.T) {
  env.Run(t, func(s *httpenv.Session) {
    s.App.POST("/users").JSON(userapi.NewUser{Name: "alice"}).Expect().
      Status(http.StatusCreated)
    s.App.POST("/users").JSON(userapi.NewUser{Name: "alice"}).Expect().
      Status(http.StatusConflict)
  })
}
```

The isolation needs a database with transactions, for example Postgres,
MySQL, or SQLite. A package without `TestMain`, or with only some tests that
need the environment, can use
[`dokime.NewLazyEnv`](sessions.md#an-environment-without-testmain) in place of
`TestMain`.

## Step 3: Fixtures and sub-sessions

A fixture function creates an entity with default values:

<!-- MDSYNC:go from:examples/tour/step3/users_test.go region:tour_fixture -->
```go
// insertUser creates a user with default values. mod changes the fields that
// matter to a test. The defaults come from the Rand of the session, so each
// run of a test gets the same values.
func insertUser(ctx context.Context, db *sql.DB, mod func(*userapi.User)) (userapi.User, error) {
  s, _ := dokime.SessionFromContext(ctx)
  name := "user-" + dokime.CoreOf(s).Rand().String(6)
  u := userapi.User{Name: name, Email: name + "@example.com"}
  mod(&u)
  res, err := db.ExecContext(ctx,
    "INSERT INTO users (name, email) VALUES (?, ?)", u.Name, u.Email)
  if err != nil {
    return u, err
  }
  u.ID, err = res.LastInsertId()
  return u, err
}
```

Register it with the database:

<!-- MDSYNC:go from:examples/tour/step3/users_test.go region:tour_fixture_register -->
```go
env, err = httpenv.New(
  func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
    return userapi.New(sqlstore.DB(s), http.DefaultClient)
  },
  sqlstore.WithDB(db,
    dokime.WithFixture(insertUser), // s.Fixture[userapi.User] calls insertUser.
  ),
)
```

A test changes only the fields that matter to it. `s.Run` starts a
sub-session in a savepoint:

<!-- MDSYNC:go from:examples/tour/step3/users_test.go region:tour_subsessions -->
```go
func TestDeleteUser(t *testing.T) {
  env.Run(t, func(s *httpenv.Session) {
    alice := s.Fixture[userapi.User](fixture.Set(func(u *userapi.User) {
      u.Name = "alice"
    }))
    path := fmt.Sprintf("/users/%d", alice.ID)

    // s.Run starts a sub-session in a savepoint. A sub-session sees
    // alice, but not the changes of another sub-session.
    s.Run("deletes the user", func(_ *testing.T, s *httpenv.Session) {
      s.App.DELETE(path).Expect().Status(http.StatusNoContent)
      s.App.GET(path).Expect().Status(http.StatusNotFound)
    })
    s.Run("still finds the user", func(_ *testing.T, s *httpenv.Session) {
      s.App.GET(path).Expect().Status(http.StatusOK)
    })
  })
}
```

## Step 4: Fake upstreams

Give the application the HTTP client of dokime. Then register a fake for each
host that the application calls:

<!-- MDSYNC:go from:examples/tour/step4/users_test.go region:tour_upstream_register -->
```go
env, err = httpenv.New(
  func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
    // httpenv.EgressClientFor(s) sends the requests of the application
    // to the fakes. The application keeps its production URLs.
    return userapi.New(sqlstore.DB(s), httpenv.EgressClientFor(s))
  },
  sqlstore.WithDB(db, dokime.WithFixture(insertUser)),
  // A fake upstream for the host verify.example. The fake is a plain
  // http.Handler.
  httpenv.WithUpstream("verify.example", verifyFake(), dokime.WithName("verify")),
)
```

The test checks the calls of the application. A rule changes the answer of
the upstream for 1 test, for example to an error:

<!-- MDSYNC:go from:examples/tour/step4/users_test.go region:tour_upstream -->
```go
func TestVerifyUser(t *testing.T) {
  env.Run(t, func(s *httpenv.Session) {
    alice := s.Fixture[userapi.User]()

    var verified userapi.User
    s.App.POST(fmt.Sprintf("/users/%d/verify", alice.ID)).Expect().
      Status(http.StatusOK).
      As(&verified)
    if !verified.Verified {
      t.Error("the user is not verified")
    }

    // The fake recorded the call of the application.
    s.HTTPUpstream("verify").Calls("POST /v1/checks").Count(1).Last().
      Sent().ContentType("application/json")
  })
}

func TestVerifyUser_UpstreamIsDown(t *testing.T) {
  env.Run(t, func(s *httpenv.Session) {
    alice := s.Fixture[userapi.User]()

    // A rule answers in place of the fake, for this test only.
    s.Egress().On("POST https://verify.example/v1/checks").
      Respond(http.StatusServiceUnavailable, `{"error":"down"}`)

    s.App.POST(fmt.Sprintf("/users/%d/verify", alice.ID)).Expect().
      Status(http.StatusBadGateway)
  })
}
```

Package `netfault` adds network faults between the application and a fake,
for example a cut connection or a slow response.

## Step 5: Your own response type

A response type of your own holds the assertions of your domain. The
mixins of `x/` add more assertions, for example JSON queries:

<!-- MDSYNC:go from:examples/tour/step5/users_test.go region:tour_response -->
```go
// Resp is the response type of the tests. ResponseBase gives it the methods
// of a response, such as Status. JSONExt adds JSON queries, such as
// JSON("name").String("alice").
type Resp struct {
  httpenv.ResponseBase[*Resp]
  jsonq.JSONExt[*Resp]
}

// Verified checks that the response is the user with the verified flag. A
// failure points to the line that calls Verified.
func (r *Resp) Verified(name string) *Resp {
  r.Response.T.Helper()
  return r.Status(http.StatusOK).
    JSON("name").String(name).
    JSON("verified").Bool(true)
}

// Session is the session type of NewWithResponse.
type Session = httpenv.ResponseSession[*Resp]

var env *dokime.EnvironmentOf[*Session]
```

Create the environment with `httpenv.NewWithResponse[*Resp]` in place of
`httpenv.New`. The options stay the same. Then the `Expect` method of a
request returns a `*Resp`:

<!-- MDSYNC:go from:examples/tour/step5/users_test.go region:tour_response_use -->
```go
func TestVerifyUser(t *testing.T) {
  env.Run(t, func(s *Session) {
    alice := s.Fixture[userapi.User]()

    s.App.POST(fmt.Sprintf("/users/%d/verify", alice.ID)).Expect().
      Verified(alice.Name)

    s.HTTPUpstream("verify").Calls("POST /v1/checks").Count(1)
  })
}
```

## Step 6: Your own session

A session type of your own holds the helpers of your tests. Embedded mixins
add the methods of other packages:

<!-- MDSYNC:go from:examples/tour/step6/users_test.go region:tour_session -->
```go
// Session is the session of the tests. The embedded mixins add methods:
// CallsAs adds HTTPUpstream and Egress, with calls of the type *Resp.
// DBMixin adds DB.
type Session struct {
  dokime.SessionBase[*Session]
  httpenv.CallsAs[*Resp]
  sqlstore.DBMixin

  App httpenv.AppOf[*httpenv.DefaultRequest[*Resp], *Resp]
}

// Verify sends the request that verifies the user u.
func (s *Session) Verify(u userapi.User) *Resp {
  return s.App.POST(fmt.Sprintf("/users/%d/verify", u.ID)).Expect()
}

// VerifiedInDB reads the verified flag of the user u from the database.
func (s *Session) VerifiedInDB(u userapi.User) bool {
  s.T().Helper()
  var verified bool
  err := s.DB().QueryRowContext(s.Context(),
    "SELECT verified FROM users WHERE id = ?", u.ID).Scan(&verified)
  if err != nil {
    s.T().Fatal(err)
  }
  return verified
}

var env *dokime.EnvironmentOf[*Session]
```

`dokime.NewCustomEnvironment` takes a factory that returns the session:

<!-- MDSYNC:go from:examples/tour/step6/users_test.go region:tour_session_env -->
```go
env, err = dokime.NewCustomEnvironment(
  // The factory builds the application and returns the session.
  func(_ *testing.T, s *dokime.FactoryContext) *Session {
    app := userapi.New(sqlstore.DB(s), httpenv.EgressClientFor(s))
    return &Session{App: httpenv.NewAppOf[*httpenv.DefaultRequest[*Resp], *Resp](s, app)}
  },
  sqlstore.WithDB(db, dokime.WithFixture(insertUser)),
  httpenv.WithUpstream("verify.example", verifyFake(), dokime.WithName("verify")),
)
```

The tests then use the language of the domain:

<!-- MDSYNC:go from:examples/tour/step6/users_test.go region:tour_session_use -->
```go
func TestVerifyUser(t *testing.T) {
  env.Run(t, func(s *Session) {
    alice := s.Fixture[userapi.User]()

    s.Verify(alice).Verified(alice.Name)

    if !s.VerifiedInDB(alice) {
      t.Error("the database has no verified flag for the user")
    }
    // The recorded call has the type *Resp, so JSON works on the
    // response of the fake too.
    s.HTTPUpstream("verify").Calls("POST /v1/checks").Count(1).Last().
      JSON("valid").Bool(true)
  })
}
```

## All together

The [showcase](../examples/showcase/showcase_test.go) has 1 `TestMain` and 1
test of a small orders service. It uses the ideas of the 6 steps. It also uses
these features:

- A fake SMTP server.
- Links between fixtures.
- The calls and SQL statements of 1 request.
- Concurrent requests.

## Golden files

dokime has no golden files of its own, but each library for golden files works
with it. Give such a library the body of a response or of a call. This example
uses [go-snaps](https://github.com/gkampitakis/go-snaps):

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

[Golden files](determinism.md#golden-files) shows the cleanup of old
snapshots, and which values are stable enough for a golden file.

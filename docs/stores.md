# Stores and fixtures

## Sub-sessions and store isolation

`s.Run` starts a sub-session: a new session with a name, in its own Go
sub-test. The sub-session has its own context, random generator, and hooks.
With a SQL store, each sub-session runs in a savepoint that dokime rolls back
at the end. A sub-session sees the data of its parent, but not the data of
another sub-session:

<!-- MDSYNC:go from:examples/snippets_test.go region:subsessions -->
```go
s.App.POST("/users").JSON(createUserRequest{Name: "alice"}).Expect().
  Status(http.StatusCreated)

s.Run("can delete", func(_ *testing.T, s *httpenv.Session) {
  s.App.DELETE("/users/alice").Expect().Status(http.StatusNoContent)
})

s.Run("can fetch", func(_ *testing.T, s *httpenv.Session) {
  s.App.GET("/users/alice").Expect().Status(http.StatusOK)
})
```

A plain `t.Run` inside a session starts a sub-test without a sub-session. The
sub-test uses the session of its parent. The sub-test has no store isolation
and no hooks. dokime reports the failures of the sub-test to the parent test.
Use `s.Run`.

### Applications with state in memory

The stores roll back, but the application does not. All sub-sessions share
the application of the test. The application can keep state in memory, for
example a cache of users. Then a sub-session sees the cache of the previous
sub-session, also after the rollback of the data of that sub-session. With
`dokime.WithFactoryPerSubSession()`, the factory runs again for each
sub-session, with the stores of the sub-session:

```go
env, err := httpenv.New(newAppHandler, sqlstore.WithDB(db),
  dokime.WithFactoryPerSubSession()) // The application has a cache.
```

Each sub-session then has its own application. The cleanups of the factory
run when the sub-session ends, before the stores of the sub-session roll
back. The option needs 1 more run of the factory for each sub-session.

## SQL store

Register a `*sql.DB` that all tests share. dokime runs each test in a
transaction. When the test ends, dokime rolls back the transaction:

<!-- MDSYNC:go from:examples/sql_test.go region:sql_db -->
```go
env, err := httpenv.New(
  func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
    return newAppHandler(sqlstore.DB(s)) // sqlstore.DB(s) returns the per-test *sql.DB.
  },
  sqlstore.WithDB(db),
)
```

If the database cannot have concurrent transactions, for example SQLite, use
`sqlstore.WithFactory`. The function opens a database for each test:

<!-- MDSYNC:go from:examples/sql_test.go region:sql_factory -->
```go
env, err := httpenv.New(
  func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
    return newAppHandler(sqlstore.DB(s))
  },
  sqlstore.WithFactory(func(_ *testing.T) *sql.DB {
    return openTestDB() // For example, call sql.Open with the driver "sqlite".
  }),
)
```

On Postgres, dokime runs each statement outside a transaction of the
application in a savepoint. Thus a failed statement does not abort the
transaction of the test. The store detects Postgres by the dialect, or by the
pgx or lib/pq driver. For a driver in a wrapper, add
`sqlstore.WithStatementSavepoints()`. To save the 2 extra round trips, add
`sqlstore.WithoutStatementSavepoints()`.

`PingContext` uses the real driver's ping on the transaction's connection if
supported. It does not issue a synthetic `SELECT 1` or create a savepoint.
With a driver that has no ping hook, success does not prove that the server
responded. Use `sqlstore.WithCopies` when testing a ping that may break the
connection: on a transaction-backed store, that would also end test isolation.

When the context of a statement ends, a driver closes its connection or asks
the server to cancel the statement. On the connection of the transaction of
the test, either would end the test. So the store cancels the statement from
another connection of the `*sql.DB` of the store. The application gets the
error that its driver returns. The cancel needs a free connection in the pool
of that `*sql.DB`.

The store cancels only with the drivers pgx (`github.com/jackc/pgx/v5/stdlib`),
lib/pq, and go-sql-driver/mysql. The store finds these drivers by the type of
the driver of the `*sql.DB`, not by the dialect.

With another driver, a statement runs with the context of the application.
A known driver in a wrapper is also another driver. When that context ends
during the statement, the driver can end the transaction of the test, and
the test then fails. For such tests, open the `*sql.DB` of the store with
the driver without the wrapper. Or use `sqlstore.WithCopies`.

As with the real drivers, a statement whose context ends while it runs loses
its connection. A prepared statement of lib/pq is an exception: lib/pq keeps
its connection, so the transaction continues after the error of the cancel.
When the store loses a connection in a transaction of the application, it
rolls back the work of that transaction at once. The later statements, `Commit`, and
`Rollback` of the transaction get the error of the driver, and the pool
replaces the connection.

The store handles `BEGIN`, `COMMIT`, and `ROLLBACK` in the SQL text as
`db.BeginTx`, `tx.Commit`, and `tx.Rollback` on the same connection. The store fails the
test for a statement that it cannot handle, for example `COMMIT; INSERT ...` in
1 string, or `CREATE TABLE` on MySQL. The
[package documentation](../sqlstore/doc.go) has the details.

After the `BEGIN` of a block, the store reads each transaction word in the
rest of the string. Examples of such a `BEGIN` are `BEGIN TRY` in SQL Server
and the `BEGIN` of a trigger. The store does not find the end of the block.
So the store also fails the test for a `COMMIT` in the body of a procedure.
That `COMMIT` runs only when the procedure runs.

To use such a procedure, create the procedure in the schema of the database
before the tests run. Another solution is `sqlstore.WithCopies`.

For an application that uses pgx without `database/sql`, see
[the pgx store](extensions.md#postgres-with-pgx-githubcomsollnissdokimexpgxstore).

### Limits of the transaction of a test

All statements of a test run in 1 transaction of the database. Each
transaction of the application is a savepoint in that transaction. This
isolation is fast, but the database does not behave as in production in
these cases:

- The options of a transaction have no effect. These options are the
  isolation level and the read-only mode of `sql.TxOptions`, and the options
  in the text of a `BEGIN`.
- Only 1 transaction of the application can be open at a time. A second
  `BeginTx` fails the test.
- All connections of the application share 1 connection of the database. So
  a row lock never blocks. A deadlock never occurs. Each connection sees the
  rows that another connection did not commit.
- A statement in a transaction of the application waits while a statement
  of another goroutine runs. If its context ends during the wait, the
  statement fails with the error of the context, and the transaction stays
  usable. On a real database, the statement runs on the connection of its
  transaction without the wait.
- A statement outside a transaction can run while another goroutine has an
  open transaction. The statement then runs in that transaction. A rollback
  of the transaction also removes the changes of the statement. If the
  context of the transaction ended, the statement waits until `database/sql`
  rolled the transaction back.
- Postgres checks a deferred constraint only when the transaction of the test
  ends. A `Commit` of the application that breaks the constraint returns no
  error.
- A `SET LOCAL` of Postgres still applies after the transaction of the
  application ends.
- `now()` of Postgres returns the same time in the whole test.
- Postgres never delivers the messages of `NOTIFY`.
- A statement that cannot run in a transaction fails, for example
  `CREATE INDEX CONCURRENTLY` or `VACUUM`.
- The rollback does not reset the state outside a transaction, for example a
  sequence or an advisory lock of the connection.

The store reads the SQL text to find the statements that end a transaction.
It does not find them all, for example a `COMMIT` in a stored procedure. So at
the end of each test, the store checks that the transaction of the test is
still open. If the transaction ended, the test fails, because the database can
keep the data of the test.

#### Limits with pgx's database/sql driver

The `database/sql` driver of pgx (`github.com/jackc/pgx/v5/stdlib`) calls the
`Value` method of a `driver.Valuer` while it encodes the arguments of a
statement. At that time, the statement already holds its connection. In a
test, this differs from production in 2 cases:

- A `Value` method ends the context of its own statement. pgx then does not
  send the statement. In a test, the store sends it, cancels it on the
  server, and the transaction of the application is lost. A side effect that
  a rollback does not undo, for example a `nextval`, can happen.
- A `Value` method runs a statement on the same `*sql.DB`. pgx runs that
  statement on another connection. In a test, the first statement holds the
  only connection of the test. So the second statement waits until its
  context ends and then fails with the error of the context. Without a
  deadline, it waits forever.

pgx has a hook for the end of a context,
`pgconn.Config.BuildContextWatcherHandler`. pgx reads the hook when it opens a
connection. The store gets the connections already open from the `*sql.DB` of
the application, so it cannot set the hook. `x/pgxstore` gives each test its own
database and a real pgx pool, so pgx itself handles both cases there.

#### Limits with the MySQL driver and lib/pq

- The MySQL driver without `interpolateParams` makes `database/sql` prepare
  each statement with arguments. `database/sql` then converts the arguments
  a second time. So a `Value` method runs twice in production and once in a
  test.
- lib/pq with `binary_parameters=yes` sends a statement in 1 write. If a
  `Value` method ends the context of its statement, lib/pq still sends the
  statement and then closes the connection. In a test, the statement does not
  run, and the application gets `driver.ErrBadConn`. In both cases, the
  transaction of the application is lost.

#### How the store follows a driver

The store uses only the public interfaces of `database/sql/driver` and the
public hooks of a driver. Some behavior of a driver has no public hook, for
example what the driver does when the context of a statement ends. There the
store gives the same result as the driver: the same errors, and a lost
connection where the driver loses it. The store copies the result, not the
internals of the driver. The integration tests of dokime compare these
results with pgx v5.11.0, lib/pq v1.12.3, and go-sql-driver/mysql v1.10.1.
Where the store cannot give the same result, the limits above list the
difference.

If a limit matters for your application, ask the project of the driver for a
public hook:

- pgx: a hook for the end of a context that the `database/sql` driver can set
  on a connection that is already open. With pgx, `x/pgxstore` does not have
  these limits.
- lib/pq: a hook for the cancel of a statement.

The modules `x/pgxstore`, `x/pqstore`, and `x/mysqlstore` need a minimum
version of their driver. A Go build has 1 version of each module. So if you
add 1 of these modules, Go can raise the version of the driver in your
`go.mod`, also for the production build.

### A database for each test

`sqlstore.WithCopies` gives each test its own database, a copy of a template
database. The statements of the application run on the connections of the
real driver, so none of the limits above apply:

<!-- MDSYNC:go from:integration/sql_copies_test.go region:sql_copies -->
```go
env, err := httpenv.New(
  func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
    return newItemsHandler(sqlstore.DB(s), "postgres") // sqlstore.DB(s) is a *sql.DB of the pgx driver.
  },
  // pgTemplate is the name of a database with the schema of the application.
  sqlstore.WithCopies("pgx", sqlstore.PostgresCopier("pgx", pgDSN, pgTemplate)),
)
```

A copy takes more time than a transaction, so use `WithCopies` for the tests
that need the behavior of the database. A copy takes longer with more tables
and more rows in the template. On a schema with 50 tables, a test took these
times:

| Database | Transaction         | Copy                      |
| -------- | ------------------- | ------------------------- |
| Postgres | 0.4 milliseconds    | 55 to 75 milliseconds     |
| SQLite   | 0.2 milliseconds    | 15 to 20 milliseconds     |

The package has a copier for each of these databases:

- Postgres: `sqlstore.PostgresCopier` copies a template database with
  `CREATE DATABASE ... TEMPLATE`. The server must be Postgres 13 or later.
  The user needs the `CREATEDB` privilege. The names of the copies start with
  `dokime_copy_`. If a test process stops before the cleanups run, the copies
  of the process stay on the server. Call `sqlstore.DropLeftoverCopies` in
  `TestMain` to remove them. It takes a `*sql.DB` of a Postgres driver.
  `pgxstore.DropLeftoverCopies` of `x/pgxstore` takes a DSN instead and
  removes the same copies.
- SQLite: `sqlstore.SQLiteCopier` copies a template file into a new
  directory for temporary files. The store removes the directory when the
  test ends.

MySQL has no copier, because MySQL cannot copy a database in 1 statement. A
copy of each table took 200 milliseconds or more for 50 tables, also on a
server with its data in memory. For another database, implement
`sqlstore.Copier`.

At the start of a sub-session, the store saves the database. At the end of
the sub-session, the store puts the saved state back. So these rules apply to
sub-sessions:

- The sub-sessions cannot call `t.Parallel`. Parallel top-level tests work,
  because each has its own database.
- Each sub-session needs 1 more copy.
- Before it saves or restores the database, the store closes each connection
  that the application does not use. A connection with an open transaction
  or open rows stays open. After a restore, such a connection can still use
  the replaced database. So the connection closes when the application ends
  the transaction and closes the rows. The settings of the pool of the
  application do not change. A `*sql.Conn` without an open transaction that
  the application keeps from before the start of a sub-session returns
  `driver.ErrBadConn` after the start.
- Postgres copies only a database without connections. If the application
  has an open transaction or open rows when a sub-session starts, the
  sub-session fails after 5 seconds. When a sub-session ends, Postgres closes
  the connections that the application still uses.

The store records the statements and applies the store rules, as the other
SQL stores do. A string with 2 or more statements is 1 call. The store reads
the transaction only from the first statement of the string.

To record the statements, the store wraps the connections of the driver. So
`db.Driver()` does not return the driver. Also, `sql.Conn.Raw` does not give
the connection of the driver, for example the `*stdlib.Conn` of pgx. `WithCopies`
does not work with `sqlstore.RegisterDriver`.

### An application that opens its own database

Some applications open their database themselves with `sql.Open`. You cannot
give such an application the `*sql.DB` of `sqlstore.DB(s)`. Register a driver
for the SQL store with `sqlstore.RegisterDriver`. Then configure the
application to open the database with this driver:

<!-- MDSYNC:go from:examples/selfserve/selfserve_test.go region:register_driver -->
```go
// The application opens its database with sql.Open("dokime", ...). Each
// statement then runs in the transaction of its test.
sqlstore.RegisterDriver("dokime")
```

The driver ignores the DSN. It finds the test of each statement:

- If the context of the statement has a session, the driver uses the store of
  that session. A handler of a dokime server gets the session in its context.
- Otherwise, the driver uses the only test that runs now. So the application
  can run statements without a context, but the tests must not call
  `t.Parallel`.
- If no test runs, the statement fails. A `Ping` without a test does nothing.

The application can open its database before the first test, for example in
`TestMain`. The application can also prepare its statements there, because
the driver prepares each statement again in the transaction of its test. But
the application cannot run statements before the first test, for example
migrations. Run the migrations on the `*sql.DB` of `sqlstore.WithDB` first.
Another solution is to start the application in the factory. The application
then runs the migrations in the transaction of the test.

An application with a reader database and a writer database can open both
with the same driver. A test without dokime does the same when it gives both
databases the same DSN. Then both databases use
the transaction of the test. Unlike 2 connections, the reader also sees the
rows of an open transaction of the writer. For 2 different databases, register
a driver for each store, for example `sqlstore.RegisterDriver("dokime-audit",
"audit")`.

The `database/sql` package cannot replace a driver that has a name already.
So the application must read the driver name from its configuration. Some
libraries choose their SQL syntax by the driver name. Register the syntax for
the new name, for example `sqlx.BindDriver("dokime", sqlx.DOLLAR)` for
Postgres with `sqlx`.

### The database after the end of a test

Each session has its own `*sql.DB`. So the application can close the
`*sql.DB` of the session when the application stops. After the end of a test, a goroutine of the application that still
runs gets an error that names the test, for example
`dokime: the test TestCreateUser ended, but the application still uses its database`.
1 second later, dokime closes the database. The error is then the usual
`sql: database is closed`. Stop such goroutines when the application stops,
for example in a cleanup of the factory.

### Fixtures

A fixture function creates an entity of a type with default values. Register
each fixture function on the store with `dokime.WithFixture`:

<!-- MDSYNC:go from:examples/sql_test.go region:fixtures -->
```go
env, err := httpenv.New(
  func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
    return newAppHandler(sqlstore.DB(s))
  },
  sqlstore.WithDB(db,
    dokime.WithFixture(func(ctx context.Context, db *sql.DB, mod func(*User)) (User, error) {
      u := User{Name: "default-name"}
      mod(&u) // The caller can change any field.
      _, err := db.ExecContext(ctx, "INSERT INTO users (name) VALUES (?)", u.Name)
      return u, err
    }),
  ),
)
```

In a test, call `s.Fixture[T]()` to create an entity. The fixture options are
in package `github.com/sollniss/dokime/fixture`:

<!-- MDSYNC:go from:examples/sql_test.go region:fixture_use -->
```go
alice := s.Fixture[User](fixture.Set(func(u *User) { u.Name = "alice" }))

s.App.DELETE("/users/" + alice.Name).Expect().Status(http.StatusNoContent)
```

### Links between entities

A link connects a child entity to its parent entity. `s.Fixture[T]()` then sets
the foreign key of the child. With `fixture.Required()`, `s.Fixture[T]()` also
creates the parent:

<!-- MDSYNC:go from:examples/sql_test.go region:links -->
```go
// postAuthor says that a post needs an author. With Required, a call to
// s.Fixture for a Post also creates the user.
postAuthor := fixture.NewLink(func(p *Post, u User) { p.UserID = u.ID }, fixture.Required())
```

Register the links with `dokime.WithLinks(postAuthor, ...)`:

<!-- MDSYNC:go from:examples/sql_test.go region:link_use -->
```go
// One call creates the post and the user that the post needs. The Set
// function changes the user.
post := s.Fixture[Post](fixture.Set(func(u *User) { u.Name = "alice" }))

s.App.GET(fmt.Sprintf("/users/%d", post.UserID)).Expect().Status(http.StatusOK)

// The 3 posts share the same author.
author := s.Fixture[User]()
s.FixtureN[Post](3, fixture.For(author))

s.App.DELETE("/users/" + author.Name).Expect().Status(http.StatusNoContent)
```

Each fixture option selects its entities by the entity type. If an option
matches no entity of the call, the option fails the test.

| Option            | Effect                                                             |
| ----------------- | ------------------------------------------------------------------ |
| `Set` / `SetEach` | Changes the fields of the entity of that type.                     |
| `For` / `Via`     | Uses an entity that the test has, instead of a new entity.         |
| `Into`            | Writes an entity that the call creates to a pointer from the test. |
| `Bare`            | Creates only the entity that the call asks for.                    |
| `Record`          | Records every entity that the call creates.                        |
| `In`              | Selects the store that the call creates the entities in.           |

### Statements of the application

The SQL store records each statement of the application. `Calls` on the store
handle returns the statements. `SpanCalls` returns only the statements of 1
request or 1 invocation:

<!-- MDSYNC:go from:examples/sql_test.go region:store_calls -->
```go
db := s.Store[*sql.DB]()
resp := s.App.POST("/users").JSON(createUserRequest{Name: "alice"}).Expect().
  Status(http.StatusCreated)

db.SpanCalls(resp.Span(), "INSERT audit_log").Count(1)
db.SpanCalls(resp.Span(), "read *").AtMost(2) // No N+1 queries.
db.Calls("DELETE *").None()
```

A pattern has the form `OP TARGET`. Each store uses the same patterns, also
[the Redis store](extensions.md#redis-with-go-redis-githubcomsollnissdokimexredisstore):

- `OP` is a verb in any case, for example `SELECT` or `HSET`. `OP` can also be
  a kind in lower case (`read`, `write`, `tx`, `ddl`, `other`) or `*`.
- `TARGET` is a table or a key. `*` matches any text, for example `session:*`.
  Without `TARGET`, the pattern matches all targets. `users` also matches
  `public.users`.

A pattern cannot select by the arguments of a statement. For such a selection,
give a `dokime.CallMatcher` to `CallsMatching`, `SpanCallsMatching`, or
`OnMatching`. The matcher receives each statement of
the store as a `Call` whose exchange is a `*dokime.StoreCall`. `OnMatching`
calls the matcher before the statement runs, so the statement has no rows yet:

```go
accountTwo := dokime.MatcherFunc("account 2", func(c *dokime.Call) bool {
  st, ok := dokime.ExchangeOf[*dokime.StoreCall](c)
  return ok && slices.Contains(st.Args, any(int64(2)))
})
db.OnMatching(accountTwo).Fail(dokime.FaultConflict)
db.CallsMatching(accountTwo).Count(1)
```

A `dokime.StoreCallSet` has these assertions:

- `Count`
- `None`
- `AtMost`
- `AtLeast`
- `SameTx` checks that all statements are in 1 transaction of the
  application.

`At(i)` and `Last()` return a statement with these values:

- The verb.
- The tables.
- The arguments.
- The transaction.
- The number of rows.

dokime finds the tables without a full parse of the SQL. Thus dokime does not
see the tables of a function, a view, or a trigger. dokime does not record the
statements of fixtures. To not record the statements of the test body, use the
context from `dokime.ContextWithoutStoreCalls(ctx)`.

### Faults in statements

`StoreHandle.On` adds a rule for the statements that match a pattern. The rule
injects a fault, returns an error, or delays the statement:

<!-- MDSYNC:go from:examples/sql_test.go region:store_rules -->
```go
db := s.Store[*sql.DB]()
// The first INSERT fails, as after a conflict with another transaction.
db.On("INSERT audit_log").Times(1).Fail(dokime.FaultConflict)
// The COMMIT runs, but its answer does not reach the application.
db.On("COMMIT").AfterEffect().Fail(dokime.FaultConnLost)
// Each read waits for 2 seconds. In a bubble, the wait uses the fake clock.
db.On("read *").Delay(2 * time.Second)
```

The faults are:

- `FaultConflict`
- `FaultDeadlock`
- `FaultDuplicate`
- `FaultConnLost`
- `FaultTimeout`
- `FaultReadOnly`
- `FaultTxAborted`

The dialect of the store creates the error of the driver. Without
`dokime.WithDialect`, the application gets a `*dokime.StoreFaultError`. On
Postgres, MySQL, and SQLite, its text ends with the message of the database,
for example `UNIQUE constraint failed: users.email`. So an application that
checks the text of the error handles the fault as a real one. SQLite names a
unique constraint by its columns, so give `FailDuplicate("users.email")`.

An application that checks the type of the error needs the dialect of its
driver:

| Driver                   | Store                                    | Error               |
| ------------------------ | ---------------------------------------- | ------------------- |
| go-sql-driver/mysql      | `mysqlstore.WithDB` from `x/mysqlstore`  | `*mysql.MySQLError` |
| lib/pq                   | `pqstore.WithDB` from `x/pqstore`        | `*pq.Error`         |
| pgx under `database/sql` | `dokime.WithDialect(pgxstore.Dialect())` | `*pgconn.PgError`   |

For example, `FaultDuplicate` is then the number 1062 of MySQL, or the code
23505 of Postgres. For pgx without `database/sql`, see
[the pgx store](extensions.md#postgres-with-pgx-githubcomsollnissdokimexpgxstore).

By default, a fault stops the statement before the statement runs. With
`AfterEffect`, the statement runs first. Use `AfterEffect` to test a retry after
a lost answer. `Times(n)` limits a rule to `n` statements. `Skip(n)` lets the
next `n` statements through first. A rule of a sub-session ends with the sub-session.

With the dialect of Postgres, dokime also aborts the transaction on the database
after a fault. The database then rejects each later statement of the
transaction. The COMMIT then rolls back. The calls of these later statements
have the error of the database, not a fault.

package sqlstore_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/sqlstore"
	"github.com/sollniss/dokime/statement"
)

// recLog is the log of a [recDriver]. It holds each statement that the driver
// got, also the statements of transactions. A test can thus check the exact
// SQL of transactions and savepoints without a real database.
type recLog struct {
	mu      sync.Mutex
	entries []string
	// failOn makes Exec fail for each statement that contains it. If it is
	// empty, no statement fails.
	failOn string
}

func (l *recLog) add(s string) {
	l.mu.Lock()
	l.entries = append(l.entries, s)
	l.mu.Unlock()
}

func (l *recLog) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.entries)
}

// recDriver is a SQL driver that records statements in a [recLog] and uses
// no external packages.
type (
	recDriver struct{ log *recLog }
	recConn   struct{ log *recLog }
	recTx     struct{ log *recLog }
	recStmt   struct {
		query string
		log   *recLog
	}
	recResult struct{}
	recRows   struct{}
)

func (d recDriver) Open(string) (driver.Conn, error) { return recConn(d), nil }

func (c recConn) Prepare(q string) (driver.Stmt, error) { return recStmt{q, c.log}, nil }
func (c recConn) Close() error                          { return nil }
func (c recConn) Begin() (driver.Tx, error) {
	c.log.add("BEGIN")
	return recTx(c), nil
}

func (tx recTx) Commit() error   { tx.log.add("COMMIT"); return nil }
func (tx recTx) Rollback() error { tx.log.add("ROLLBACK"); return nil }

func (s recStmt) Close() error  { return nil }
func (s recStmt) NumInput() int { return -1 }
func (s recStmt) Exec([]driver.Value) (driver.Result, error) {
	s.log.add(s.query)
	if s.log.failOn != "" && strings.Contains(s.query, s.log.failOn) {
		return nil, fmt.Errorf("simulated failure for %q", s.query)
	}
	return recResult{}, nil
}
func (s recStmt) Query([]driver.Value) (driver.Rows, error) {
	s.log.add(s.query)
	return recRows{}, nil
}
func (recRows) Columns() []string              { return []string{"n"} }
func (recRows) Close() error                   { return nil }
func (recRows) Next([]driver.Value) error      { return io.EOF }
func (recResult) LastInsertId() (int64, error) { return 1, nil }
func (recResult) RowsAffected() (int64, error) { return 1, nil }

var recDriverSeq atomic.Int64 //nolint:gochecknoglobals // sql.Register needs a new name for each driver.

func openRecordingDB(t *testing.T, failOn string) (*sql.DB, *recLog) {
	t.Helper()
	name := fmt.Sprintf("sqlstore-recdrv-%d", recDriverSeq.Add(1))
	log := &recLog{failOn: failOn}
	sql.Register(name, recDriver{log})
	db, err := sql.Open(name, "")
	if err != nil {
		t.Fatal(err)
	}
	return db, log
}

// runInSubTest runs fn in a session of a new environment with opts. The
// session runs in a sub-test, so its cleanups run before the caller reads the
// log.
func runInSubTest(t *testing.T, fn func(s *httpenv.Session), opts ...dokime.EnvironmentOption) {
	t.Helper()
	t.Run("run", func(t *testing.T) {
		httpenv.Run(t, nil, fn, opts...)
	})
}

func exec(t *testing.T, s dokime.Session, query string) {
	core := dokime.CoreOf(s)
	t.Helper()
	if _, err := sqlstore.DB(core).ExecContext(t.Context(), query); err != nil {
		t.Errorf("%s: %v", query, err)
	}
}

func indexOf(log []string, sub string) int {
	for i, l := range log {
		if strings.Contains(l, sub) {
			return i
		}
	}
	return -1
}

func TestSQL_RollsBackSubTestToSavepoint(t *testing.T) {
	db, log := openRecordingDB(t, "")
	runInSubTest(t, func(s *httpenv.Session) {
		exec(t, s, "INSERT parent")
		s.Run("sub", func(t *testing.T, child *httpenv.Session) {
			exec(t, child, "INSERT child")
		})
		exec(t, s, "INSERT parent2")
	}, sqlstore.WithDB(db))

	got := log.all()
	want := []string{
		"BEGIN",
		"SAVEPOINT sqlstore_root",
		"INSERT parent",
		"SAVEPOINT dokime_",
		"INSERT child",
		"ROLLBACK TO SAVEPOINT dokime_",
		"INSERT parent2",
		"ROLLBACK TO SAVEPOINT sqlstore_root",
	}
	prev := -1
	for _, w := range want {
		i := indexOf(got, w)
		if i <= prev {
			t.Fatalf("expected %q after position %d, got index %d in log: %v", w, prev, i, got)
		}
		prev = i
	}
	// dokime rolls back the transaction of the top-level test last. The
	// rollback removes all data that the test wrote.
	if last := got[len(got)-1]; last != "ROLLBACK" {
		t.Errorf("expected root transaction ROLLBACK last, got %q in %v", last, got)
	}
}

func TestSQL_AppTransactionsBecomeSavepoints(t *testing.T) {
	db, log := openRecordingDB(t, "")
	runInSubTest(t, func(s *httpenv.Session) {
		ctx := t.Context()
		tx, err := sqlstore.DB(s).BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = tx.ExecContext(ctx, "INSERT committed")
		_ = tx.Commit()

		tx2, err := sqlstore.DB(s).BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = tx2.ExecContext(ctx, "INSERT rolled-back")
		_ = tx2.Rollback()
	}, sqlstore.WithDB(db))

	joined := strings.Join(log.all(), " | ")
	for _, want := range []string{"SAVEPOINT tx_1", "RELEASE SAVEPOINT tx_1", "SAVEPOINT tx_2", "ROLLBACK TO SAVEPOINT tx_2"} {
		if !strings.Contains(joined, want) {
			t.Errorf("app-level transaction did not emit %q, log: %s", want, joined)
		}
	}
}

func TestSQL_OverlappingTransactionsFailTest(t *testing.T) {
	var beginErr error
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		db, _ := openRecordingDB(t, "")
		httpenv.Run(t, nil, func(s *httpenv.Session) {
			tx1, err := sqlstore.DB(s).BeginTx(s.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx1.Rollback()
			// The application ignores the error. The test must still fail.
			_, beginErr = sqlstore.DB(s).BeginTx(s.Context(), nil)
		}, sqlstore.WithDB(db))
	})

	if !failed {
		t.Fatal("overlapping transactions must fail the test")
	}
	if beginErr == nil {
		t.Error("the second BeginTx must return an error")
	}
	if !strings.Contains(out, "cannot begin while another transaction is open") {
		t.Errorf("output must report the overlap, got:\n%s", out)
	}
	// The report has the call stack of each BeginTx. Both start in the body of
	// the test.
	if n := strings.Count(out, "sqlstore_test.TestSQL_OverlappingTransactionsFailTest.func1.1\n"); n != 2 {
		t.Errorf("output must have 2 stacks from the test body, got %d:\n%s", n, out)
	}
}

func TestSQL_OverlapInSubTestFailsSubTest(t *testing.T) {
	var subFailed bool
	failed := dokimetest.Failed(func(t *testing.T) {
		db, _ := openRecordingDB(t, "")
		httpenv.Run(t, nil, func(s *httpenv.Session) {
			var sub *testing.T
			s.Run("sub", func(t *testing.T, child *httpenv.Session) {
				sub = t
				tx1, err := sqlstore.DB(child).BeginTx(child.Context(), nil)
				if err != nil {
					t.Fatal(err)
				}
				defer tx1.Rollback()
				_, _ = sqlstore.DB(child).BeginTx(child.Context(), nil)
			})
			subFailed = sub.Failed()
		}, sqlstore.WithDB(db))
	})

	if !failed || !subFailed {
		t.Fatalf("the overlap must fail the sub-test, failed=%v subFailed=%v", failed, subFailed)
	}
}

type customSavepoint struct{}

func (customSavepoint) Create(id string) string   { return "MK SAVE " + id }
func (customSavepoint) Release(id string) string  { return "DROP SAVE " + id }
func (customSavepoint) Rollback(id string) string { return "UNDO SAVE " + id }

func TestSQL_SavepointDialectReplacesSavepoints(t *testing.T) {
	db, log := openRecordingDB(t, "")
	runInSubTest(t, func(s *httpenv.Session) {
		s.Run("sub", func(t *testing.T, child *httpenv.Session) {
			exec(t, child, "INSERT child")
		})
	}, sqlstore.WithDB(db, sqlstore.WithSavepointDialect(customSavepoint{})))

	joined := strings.Join(log.all(), " | ")
	if !strings.Contains(joined, "MK SAVE dokime_") || !strings.Contains(joined, "UNDO SAVE dokime_") {
		t.Errorf("expected custom savepoint dialect SQL, got log: %s", joined)
	}
	if strings.Contains(joined, "SAVEPOINT dokime_") {
		t.Errorf("default savepoint dialect leaked into log: %s", joined)
	}
}

func TestSQL_RejectsInvalidConfiguration(t *testing.T) {
	db, _ := openRecordingDB(t, "")
	for _, tc := range []struct {
		name string
		opt  dokime.EnvironmentOption
		want string
	}{
		{
			name: "WithOpen",
			opt: sqlstore.WithDB(db, dokime.WithOpen(func(_ *testing.T, _ *dokime.StoreOpenContext[*sql.DB], db *sql.DB) (*sql.DB, error) {
				return db, nil
			})),
			want: "WithOpen is not supported",
		},
		{
			name: "WithFork",
			opt: sqlstore.WithDB(db, dokime.WithFork(func(_ *testing.T, _ *dokime.StoreForkContext, db *sql.DB) (*sql.DB, error) {
				return db, nil
			})),
			want: "WithFork is not supported",
		},
		{
			name: "nil database",
			opt:  sqlstore.WithDB(nil),
			want: "sqlstore: WithDB: the database must not be nil",
		},
		{
			name: "nil factory",
			opt:  sqlstore.WithFactory(nil),
			want: "sqlstore: WithFactory: the factory must not be nil",
		},
		{
			name: "WithStatementSavepoints without savepoints",
			opt: sqlstore.WithDB(db,
				sqlstore.WithStatementSavepoints(),
				sqlstore.WithoutSavepoints(),
			),
			want: "WithStatementSavepoints needs savepoints",
		},
		// Only WithDB and WithFactory read the options of this package, so on
		// another store the option has no effect.
		{
			name: "WithSavepointDialect on another store",
			opt:  dokime.WithStore(db, sqlstore.WithSavepointDialect(nil)),
			want: "sqlstore: WithSavepointDialect: the option is for a SQL store",
		},
		{
			name: "WithoutSavepoints on another store",
			opt:  dokime.WithStore(db, sqlstore.WithoutSavepoints()),
			want: "sqlstore: WithoutSavepoints: the option is for a SQL store",
		},
		{
			name: "WithStatementSavepoints on another store",
			opt:  dokime.WithStore(db, sqlstore.WithStatementSavepoints()),
			want: "sqlstore: WithStatementSavepoints: the option is for a SQL store",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := httpenv.New(
				func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
				tc.opt,
			)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected an error with %q, got %v", tc.want, err)
			}
		})
	}
}

func TestWithoutSavepoints_SendsNoSavepoint(t *testing.T) {
	db, log := openRecordingDB(t, "")
	runInSubTest(t, func(s *httpenv.Session) {
		s.Run("sub", func(t *testing.T, child *httpenv.Session) {
			exec(t, child, "INSERT child")
		})
	}, sqlstore.WithDB(db, sqlstore.WithoutSavepoints()))

	got := log.all()
	if indexOf(got, "INSERT child") == -1 {
		t.Fatalf("the statement of the sub-test is not in the log: %v", got)
	}
	if i := indexOf(got, "SAVEPOINT"); i != -1 {
		t.Errorf("WithoutSavepoints still emitted a savepoint at index %d: %v", i, got)
	}
}

func TestSQL_WithFactoryOpensDBPerTest(t *testing.T) {
	var logs []*recLog
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
		sqlstore.WithFactory(func(t *testing.T) *sql.DB {
			db, log := openRecordingDB(t, "")
			logs = append(logs, log)
			return db
		}),
	)
	if err != nil {
		t.Fatal(err)
	}

	for range 2 {
		t.Run("run", func(t *testing.T) {
			env.Run(t, func(s *httpenv.Session) {
				exec(t, s, "INSERT x")
			})
		})
	}

	if len(logs) != 2 {
		t.Fatalf("expected factory called once per run (2), got %d", len(logs))
	}
	for i, log := range logs {
		joined := strings.Join(log.all(), " | ")
		if !strings.Contains(joined, "BEGIN") || !strings.Contains(joined, "INSERT x") ||
			!strings.Contains(joined, "ROLLBACK") {
			t.Errorf("run %d: expected BEGIN/INSERT/ROLLBACK lifecycle, got: %s", i, joined)
		}
	}
}

func TestSQL_ConcurrentWorkersShareDBWithoutRace(t *testing.T) {
	// The race detector finds the errors that this test is for.
	db, log := openRecordingDB(t, "")
	const workers = 16
	runInSubTest(t, func(s *httpenv.Session) {
		errs := s.Concurrent(workers, func(_ dokime.TestingT, s *httpenv.Session, i int) error {
			_, err := sqlstore.DB(s).ExecContext(t.Context(), fmt.Sprintf("INSERT c%d", i))
			return err
		})
		for i, err := range errs {
			if err != nil {
				t.Errorf("worker %d: %v", i, err)
			}
		}
	}, sqlstore.WithDB(db))

	inserts := 0
	for _, l := range log.all() {
		if strings.HasPrefix(l, "INSERT c") {
			inserts++
		}
	}
	if inserts != workers {
		t.Errorf("the driver got %d INSERT statements, want %d", inserts, workers)
	}
}

func TestSQL_FailedSavepointRollbackFailsSubTest(t *testing.T) {
	var subFailed bool
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		db, _ := openRecordingDB(t, "ROLLBACK TO SAVEPOINT")
		httpenv.Run(t, nil, func(s *httpenv.Session) {
			var sub *testing.T
			s.Run("sub", func(t *testing.T, _ *httpenv.Session) { sub = t })
			subFailed = sub.Failed()
		}, sqlstore.WithDB(db))
	})

	if !failed {
		t.Fatal("a failed savepoint rollback must fail the test")
	}
	// dokime reports the failure on the sub-test whose rollback failed, not
	// only on the top-level test.
	if !subFailed {
		t.Error("the failed savepoint rollback must fail the sub-test")
	}
	if !strings.Contains(out, "savepoint rollback") || !strings.Contains(out, "sub-session isolation may be broken") {
		t.Fatalf("expected the rollback failure to be reported, output:\n%s", out)
	}
}

// failConnector implements [driver.Connector]. Its connections never open, so
// BeginTx fails on an open database.
type failConnector struct{}

func (failConnector) Connect(context.Context) (driver.Conn, error) {
	return nil, errors.New("connect failed")
}
func (failConnector) Driver() driver.Driver { return recDriver{} }

func TestSQL_WithFactoryClosesDBWhenBeginTxFails(t *testing.T) {
	// Without the close, each failed test keeps a connection pool open.
	db := sql.OpenDB(failConnector{})

	failed := dokimetest.Failed(func(t *testing.T) {
		httpenv.Run(t, nil, func(*httpenv.Session) {},
			sqlstore.WithFactory(func(*testing.T) *sql.DB { return db }),
		)
	})

	if !failed {
		t.Fatal("a BeginTx failure must fail the test")
	}
	if err := db.PingContext(t.Context()); err == nil || err.Error() != "sql: database is closed" {
		t.Fatalf("the factory database must be closed when BeginTx fails, Ping returned %v", err)
	}
}

// closeLogConnector opens [recConn] connections. [sql.DB.Close] calls its
// Close method, which adds "DB CLOSE" to the log.
type closeLogConnector struct{ log *recLog }

func (c closeLogConnector) Connect(context.Context) (driver.Conn, error) { return recConn(c), nil }
func (c closeLogConnector) Driver() driver.Driver                        { return recDriver(c) }
func (c closeLogConnector) Close() error                                 { c.log.add("DB CLOSE"); return nil }

func TestSQL_WithFactoryRollsBackBeforeItClosesDB(t *testing.T) {
	// The cleanups of the open function run in the reverse order. If a
	// change puts them in another order, the root transaction rolls back on
	// a closed database.
	log := &recLog{}
	runInSubTest(t, func(s *httpenv.Session) {
		exec(t, s, "INSERT x")
	}, sqlstore.WithFactory(func(*testing.T) *sql.DB { return sql.OpenDB(closeLogConnector{log}) }))

	got := log.all()
	if !slices.Equal(got[len(got)-2:], []string{"ROLLBACK", "DB CLOSE"}) {
		t.Fatalf("want the ROLLBACK of the root transaction and then DB CLOSE, got %v", got)
	}
}

func TestSQL_StatementSavepointsWrapEachStatement(t *testing.T) {
	db, log := openRecordingDB(t, "")
	runInSubTest(t, func(s *httpenv.Session) {
		s.Run("sub", func(t *testing.T, child *httpenv.Session) {
			exec(t, child, "INSERT child")
		})
	}, sqlstore.WithDB(db, sqlstore.WithStatementSavepoints()))

	// The statement runs in its own savepoint inside the savepoint of the
	// sub-test.
	got := log.all()
	sub := indexOf(got, "SAVEPOINT dokime_")
	if sub < 0 {
		t.Fatalf("no savepoint for the sub-test in log: %v", got)
	}
	want := []string{"SAVEPOINT stmt_", "INSERT child", "RELEASE SAVEPOINT stmt_", "ROLLBACK TO SAVEPOINT dokime_"}
	prev := sub
	for _, w := range want {
		i := indexOf(got[prev+1:], w)
		if i < 0 {
			t.Fatalf("expected %q after index %d in log: %v", w, prev, got)
		}
		prev += i + 1
	}
}

// abortingDialect returns a dialect of a database that aborts a transaction after
// an error, as Postgres does.
func abortingDialect() dokime.StoreDialect {
	return dokime.StoreDialect{
		Classify:       statement.GenericSQL.Classify,
		AbortStatement: func() string { return "SELECT 1/0" },
	}
}

func TestSQL_StatementSavepointsFollowDialect(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts []dokime.StoreOption
		want bool
	}{
		{"default dialect", nil, false},
		{"dialect that aborts", []dokime.StoreOption{dokime.WithDialect(abortingDialect())}, true},
		{"opt-out", []dokime.StoreOption{
			dokime.WithDialect(abortingDialect()), sqlstore.WithoutStatementSavepoints(),
		}, false},
		{"no savepoints", []dokime.StoreOption{
			dokime.WithDialect(abortingDialect()), sqlstore.WithoutSavepoints(),
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, log := openRecordingDB(t, "")
			runInSubTest(t, func(s *httpenv.Session) {
				exec(t, s, "INSERT x")
			}, sqlstore.WithDB(db, tc.opts...))

			if got := indexOf(log.all(), "SAVEPOINT stmt_") >= 0; got != tc.want {
				t.Errorf("statement savepoint = %v, want %v, log: %v", got, tc.want, log.all())
			}
		})
	}
}

func TestSQL_StatementSavepointOptionsConflict(t *testing.T) {
	db, _ := openRecordingDB(t, "")
	_, err := httpenv.New(nil, sqlstore.WithDB(db,
		sqlstore.WithStatementSavepoints(), sqlstore.WithoutStatementSavepoints()))
	if err == nil || !strings.Contains(err.Error(), "do not work together") {
		t.Fatalf("want an error for both options, got %v", err)
	}
}

type mixinSession struct {
	dokime.SessionBase[*mixinSession]
	sqlstore.DBMixin

	// SQL holds a second mixin in a named field, as a session does that
	// needs 2 mixins with a method of the same name.
	SQL sqlstore.DBMixin
}

func TestMixin_DBWorksEmbeddedAndInNamedField(t *testing.T) {
	db, _ := openRecordingDB(t, "")
	env, err := dokime.NewCustomEnvironment(func(*testing.T, *dokime.FactoryContext) *mixinSession {
		return &mixinSession{}
	}, sqlstore.WithDB(db))
	if err != nil {
		t.Fatal(err)
	}
	check := func(t dokime.TestingT, s *mixinSession) {
		t.Helper()
		want := sqlstore.DB(s)
		if s.DB() != want || s.SQL.DB() != want {
			t.Error("the mixin returns the database of another session")
		}
	}
	env.Run(t, func(s *mixinSession) {
		check(t, s)
		// dokime binds the mixins of each copy. An unbound mixin panics.
		s.Run("child", func(t *testing.T, child *mixinSession) {
			check(t, child)
		})
		s.Concurrent(2, func(t dokime.TestingT, w *mixinSession, _ int) bool {
			check(t, w)
			return true
		})
	})
}

func TestWithFactory_NilDatabaseFailsTest(t *testing.T) {
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
		sqlstore.WithFactory(func(*testing.T) *sql.DB { return nil }),
	)
	if err != nil {
		t.Fatal(err)
	}

	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		env.Run(t, func(*httpenv.Session) {})
	})

	if !failed || !strings.Contains(out, "sqlstore: WithFactory: the factory returned a nil *sql.DB") {
		t.Errorf("failed = %v, want a failure that names the nil database; output:\n%s", failed, out)
	}
}

func TestDB_WithoutNameFindsOnlyNamedStore(t *testing.T) {
	db, _ := openRecordingDB(t, "")
	httpenv.Run(t, http.NewServeMux(), func(s *httpenv.Session) {
		if _, err := sqlstore.DB(s).ExecContext(s.Context(), "INSERT INTO items VALUES (1)"); err != nil {
			t.Fatal(err)
		}
		s.Store[*sql.DB]().Calls("INSERT items").Count(1)
	}, sqlstore.WithDB(db, dokime.WithName("main")))
}

// TestSQLParallelSubSessionsFailTheParent checks that parallel sub-sessions
// on a SQL store fail the parent test. All savepoints of the sub-sessions are
// in 1 transaction, so the rollback of 1 sub-session removes the savepoint and
// the data of its parallel sibling.
func TestSQLParallelSubSessionsFailTheParent(t *testing.T) {
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		db, _ := openRecordingDB(t, "")
		httpenv.Run(t, nil, func(s *httpenv.Session) {
			s.Run("p1", func(t *testing.T, child *httpenv.Session) {
				t.Parallel()
				exec(t, child, "INSERT p1")
			})
			s.Run("p2", func(t *testing.T, child *httpenv.Session) {
				t.Parallel()
				exec(t, child, "INSERT p2")
			})
		}, sqlstore.WithDB(db))
	})
	if !failed {
		t.Fatalf("parallel sub-sessions on 1 SQL transaction must fail the test, output:\n%s", out)
	}
	if !strings.Contains(out, "isolated in place") {
		t.Errorf("the failure must name the shared isolation, output:\n%s", out)
	}
}

func TestSQL_LostConnectionRecordsLaterAttempts(t *testing.T) {
	db, log := openRecordingDB(t, "")
	runInSubTest(t, func(s *httpenv.Session) {
		store := s.Store[*sql.DB]()
		store.On("INSERT t").Times(1).Fail(dokime.FaultConnLost)
		ctx := t.Context()
		tx, err := sqlstore.DB(s).BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if _, err = tx.ExecContext(ctx, "INSERT INTO t VALUES (1)"); err == nil {
				t.Error("a statement on the lost connection must fail")
			}
		}
		if err = tx.Rollback(); err == nil {
			t.Error("the rollback on the lost connection must fail")
		}
		// The retry and the rollback did not reach the database, but the
		// application attempted them.
		if n := store.Calls("INSERT t").Len(); n != 2 {
			t.Errorf("recorded %d INSERT calls, want 2", n)
		}
		if n := store.Calls("ROLLBACK").Len(); n != 1 {
			t.Errorf("recorded %d ROLLBACK calls, want 1", n)
		}
	}, sqlstore.WithDB(db))
	if n := countOf(log.all(), "INSERT INTO t"); n != 0 {
		t.Errorf("the database got %d INSERT statements, want 0", n)
	}
}

func countOf(log []string, sub string) int {
	n := 0
	for _, l := range log {
		if strings.Contains(l, sub) {
			n++
		}
	}
	return n
}

func TestSQL_LostConnectionKeepsRulesForHealthyConnections(t *testing.T) {
	db, _ := openRecordingDB(t, "")
	runInSubTest(t, func(s *httpenv.Session) {
		store := s.Store[*sql.DB]()
		store.On("INSERT t").Times(1).Fail(dokime.FaultConnLost)
		ctx := t.Context()
		tx, err := sqlstore.DB(s).BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO t VALUES (1)"); err == nil {
			t.Fatal("expected the loss to fail the statement")
		}
		store.On("INSERT t").Times(1).Fail(dokime.FaultDuplicate)
		// The retry fails on the lost connection before it reaches the
		// database, so the rule must stay for the next statement.
		if _, err = tx.ExecContext(ctx, "INSERT INTO t VALUES (1)"); !errors.Is(err, driver.ErrBadConn) {
			t.Errorf("retry on the lost connection: %v, want driver.ErrBadConn", err)
		}
		_ = tx.Rollback()
		_, err = sqlstore.DB(s).ExecContext(ctx, "INSERT INTO t VALUES (1)")
		if c := store.Calls("INSERT t").Last(); err == nil || c.Fault != dokime.FaultDuplicate {
			t.Errorf("statement on a healthy connection: %v, call %+v, want the duplicate fault", err, c)
		}
	}, sqlstore.WithDB(db))
}

package sqlstore_test

import (
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/sqlstore"
	"github.com/sollniss/dokime/statement"
)

var routeDriverSeq atomic.Int64 //nolint:gochecknoglobals // sql.Register needs a new name for each driver.

// openRouted registers a new driver that routes statements to the store. Then
// openRouted opens a database with this driver, as an application does.
func openRouted(t *testing.T, store ...string) *sql.DB {
	t.Helper()
	name := fmt.Sprintf("sqlstore-route-%d", routeDriverSeq.Add(1))
	sqlstore.RegisterDriver(name, store...)
	db, err := sql.Open(name, "ignored")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestRegisterDriver_RunsStatementsInTheTransactionOfTheTest(t *testing.T) {
	realDB, log := openRecordingDB(t, "")
	app := openRouted(t)
	runInSubTest(t, func(s *httpenv.Session) {
		if _, err := app.ExecContext(s.Context(), "INSERT with-session"); err != nil {
			t.Fatal(err)
		}
		if _, err := app.Exec("INSERT without-context"); err != nil {
			t.Fatal(err)
		}
		s.Run("sub", func(t *testing.T, s *httpenv.Session) {
			if _, err := app.ExecContext(s.Context(), "INSERT in-sub-session"); err != nil {
				t.Fatal(err)
			}
		})
	}, sqlstore.WithDB(realDB))

	assertOrder(t, log.all(), "BEGIN", "INSERT with-session", "INSERT without-context",
		"SAVEPOINT dokime_", "INSERT in-sub-session", "ROLLBACK TO SAVEPOINT dokime_", "ROLLBACK")
}

func TestRegisterDriver_RecordsStatementsInTheSession(t *testing.T) {
	realDB, _ := openRecordingDB(t, "")
	app := openRouted(t)
	runInSubTest(t, func(s *httpenv.Session) {
		if _, err := app.Exec("INSERT INTO users VALUES (1)"); err != nil {
			t.Fatal(err)
		}
		s.Store[*sql.DB]().Calls("INSERT users").Count(1)
	}, sqlstore.WithDB(realDB))
}

func TestRegisterDriver_PreparedStatementWorksInEachTest(t *testing.T) {
	realDB, log := openRecordingDB(t, "")
	app := openRouted(t)
	stmt, err := app.Prepare("INSERT prepared")
	if err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		runInSubTest(t, func(s *httpenv.Session) {
			if _, execErr := stmt.ExecContext(s.Context()); execErr != nil {
				t.Fatalf("test %d: %v", i, execErr)
			}
		}, sqlstore.WithDB(realDB))
	}

	if got := strings.Count(strings.Join(log.all(), "|"), "INSERT prepared"); got != 2 {
		t.Errorf("expected the prepared statement in both tests, got %d runs in %v", got, log.all())
	}
}

func TestRegisterDriver_TransactionOfTheAppBecomesSavepoint(t *testing.T) {
	realDB, log := openRecordingDB(t, "")
	app := openRouted(t)
	runInSubTest(t, func(s *httpenv.Session) {
		tx, err := app.BeginTx(s.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.ExecContext(s.Context(), "INSERT in-tx"); err != nil {
			t.Fatal(err)
		}
		if err = tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}, sqlstore.WithDB(realDB))

	assertOrder(t, log.all(), "BEGIN", "SAVEPOINT tx_1", "INSERT in-tx", "RELEASE SAVEPOINT tx_1", "ROLLBACK")
}

func TestRegisterDriver_FailsWithoutTest(t *testing.T) {
	app := openRouted(t)
	if err := app.Ping(); err != nil {
		t.Errorf("Ping without a test: expected no error, got %v", err)
	}
	_, err := app.Exec("INSERT outside")
	if err == nil || !strings.Contains(err.Error(), "no test runs now") {
		t.Errorf("expected the error for a statement without a test, got %v", err)
	}
}

func TestRegisterDriver_ParallelTestsNeedTheSessionInTheContext(t *testing.T) {
	realDB, _ := openRecordingDB(t, "")
	app := openRouted(t)
	env, err := httpenv.New(nil, sqlstore.WithDB(realDB))
	if err != nil {
		t.Fatal(err)
	}
	// Both tests wait for each other before and after the statements, so 2
	// tests run at the statements.
	var started, ran sync.WaitGroup
	started.Add(2)
	ran.Add(2)
	errs := make([]error, 2)
	t.Run("group", func(t *testing.T) {
		for i := range 2 {
			t.Run(strconv.Itoa(i), func(t *testing.T) {
				t.Parallel()
				env.Run(t, func(s *httpenv.Session) {
					started.Done()
					started.Wait()
					if _, execErr := app.ExecContext(s.Context(), "INSERT with-session"); execErr != nil {
						t.Errorf("with the session in the context: %v", execErr)
					}
					_, errs[i] = app.ExecContext(t.Context(), "INSERT without-session")
					ran.Done()
					ran.Wait()
				})
			})
		}
	})

	for i, err := range errs {
		if err == nil || !strings.Contains(err.Error(), "2 tests run now") {
			t.Errorf("test %d: expected the error for 2 running tests, got %v", i, err)
		}
	}
}

func TestRegisterDriver_UsesTheNamedStore(t *testing.T) {
	plain, plainLog := openRecordingDB(t, "")
	named, namedLog := openRecordingDB(t, "")
	app := openRouted(t, "audit")
	runInSubTest(t, func(*httpenv.Session) {
		if _, err := app.Exec("INSERT audit"); err != nil {
			t.Fatal(err)
		}
	}, sqlstore.WithDB(plain), sqlstore.WithDB(named, dokime.WithName("audit")))

	if indexOf(namedLog.all(), "INSERT audit") < 0 {
		t.Errorf("expected the statement in the named store, got %v", namedLog.all())
	}
	if indexOf(plainLog.all(), "INSERT audit") >= 0 {
		t.Errorf("expected no statement in the store without a name, got %v", plainLog.all())
	}
}

func TestRegisterDriver_SessionWithoutStoreFails(t *testing.T) {
	realDB, _ := openRecordingDB(t, "")
	app := openRouted(t, "other")
	runInSubTest(t, func(s *httpenv.Session) {
		_, err := app.ExecContext(s.Context(), "INSERT x")
		if err == nil || !strings.Contains(err.Error(), "has no SQL store") {
			t.Errorf("expected the error for a session without the store, got %v", err)
		}
	}, sqlstore.WithDB(realDB))
}

func TestRegisterDriver_PanicsForAnotherStore(t *testing.T) {
	name := fmt.Sprintf("sqlstore-route-%d", routeDriverSeq.Add(1))
	sqlstore.RegisterDriver(name)
	sqlstore.RegisterDriver(name) // The same arguments do nothing.
	defer func() {
		if r := recover(); r == nil || !strings.Contains(fmt.Sprint(r), "already registered") {
			t.Errorf("expected a panic for another store, got %v", r)
		}
	}()
	sqlstore.RegisterDriver(name, "other")
}

// assertOrder checks that each entry of want is in log after the entry
// before it.
func assertOrder(t *testing.T, log []string, want ...string) {
	t.Helper()
	prev := -1
	for _, w := range want {
		i := indexOfFrom(log, w, prev+1)
		if i < 0 {
			t.Fatalf("expected %q after position %d in log: %v", w, prev, log)
		}
		prev = i
	}
}

func indexOfFrom(log []string, sub string, from int) int {
	for i := from; i < len(log); i++ {
		if strings.Contains(log[i], sub) {
			return i
		}
	}
	return -1
}

// errInvalidConn is the error of a lost connection. As mysql.ErrInvalidConn,
// it is not [driver.ErrBadConn].
var errInvalidConn = errors.New("invalid connection")

// lossDialect gives errInvalidConn for a lost connection.
func lossDialect() dokime.StoreDialect {
	return dokime.StoreDialect{
		Classify: statement.GenericSQL.Classify,
		FaultError: func(fc dokime.FaultContext) error {
			if fc.Fault == dokime.FaultConnLost {
				return errInvalidConn
			}
			return nil
		},
	}
}

func TestRegisterDriver_PoolClosesLostConnection(t *testing.T) {
	realDB, _ := openRecordingDB(t, "")
	app := openRouted(t)
	// The pool has 1 connection. It must not give the lost one to the next
	// statement.
	app.SetMaxOpenConns(1)
	runInSubTest(t, func(s *httpenv.Session) {
		s.Store[*sql.DB]().On("INSERT t").Times(1).Fail(dokime.FaultConnLost)
		tx, err := app.BeginTx(s.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.ExecContext(s.Context(), "INSERT INTO t VALUES (1)"); !errors.Is(err, errInvalidConn) {
			t.Errorf("error %v, want the error of the lost connection", err)
		}
		if err = tx.Rollback(); !errors.Is(err, errInvalidConn) {
			t.Errorf("rollback: %v, want the error of the lost connection", err)
		}
		if _, err = app.ExecContext(s.Context(), "INSERT INTO t VALUES (2)"); err != nil {
			t.Errorf("statement after the rollback: %v", err)
		}
	}, sqlstore.WithDB(realDB, dokime.WithDialect(lossDialect())))
}

func TestRegisterDriver_RecordsPreparedStatementOnLostConnection(t *testing.T) {
	realDB, _ := openRecordingDB(t, "")
	app := openRouted(t)
	runInSubTest(t, func(s *httpenv.Session) {
		store := s.Store[*sql.DB]()
		store.On("INSERT t").Times(1).Fail(dokime.FaultConnLost)
		tx, err := app.BeginTx(s.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback() }()
		if _, err = tx.ExecContext(s.Context(), "INSERT INTO t VALUES (1)"); !errors.Is(err, errInvalidConn) {
			t.Fatalf("error %v, want the error of the lost connection", err)
		}
		stmt, err := tx.PrepareContext(s.Context(), "INSERT INTO u VALUES (1)")
		if err != nil {
			t.Fatal(err)
		}
		defer stmt.Close()
		if _, err = stmt.ExecContext(s.Context()); !errors.Is(err, errInvalidConn) {
			t.Errorf("exec: %v, want the error of the lost connection", err)
		}
		if err = stmt.QueryRowContext(s.Context()).Err(); !errors.Is(err, errInvalidConn) {
			t.Errorf("query: %v, want the error of the lost connection", err)
		}
		store.Calls("INSERT u").Count(2)
	}, sqlstore.WithDB(realDB, dokime.WithDialect(lossDialect())))
}

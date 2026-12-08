package sqlstore_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/sqlstore"
)

// fakeCopier is a [sqlstore.Copier] without a database. It writes each call
// to the log of the driver. So a test can check the order of the calls of the
// copier and the statements.
type fakeCopier struct {
	log *recLog
	n   int
	// snapshotErr is the error of Snapshot, or nil.
	snapshotErr error
	// open is the number of the open connections of a [countDriver], or nil.
	// The copier puts the number at each snapshot and each restore into
	// openAtCall.
	open       *atomic.Int64
	openAtCall []int64
}

func (c *fakeCopier) Create(context.Context) (string, error) {
	c.n++
	dsn := fmt.Sprintf("db%d", c.n)
	c.log.add("create " + dsn)
	return dsn, nil
}

func (c *fakeCopier) Snapshot(_ context.Context, dsn string) (func(context.Context) error, error) {
	if c.snapshotErr != nil {
		return nil, c.snapshotErr
	}
	c.countOpen()
	c.log.add("snapshot " + dsn)
	return func(context.Context) error {
		c.countOpen()
		c.log.add("restore " + dsn)
		return nil
	}, nil
}

func (c *fakeCopier) Remove(_ context.Context, dsn string) error {
	c.log.add("remove " + dsn)
	return nil
}

// countDriver is a [recDriver] that counts its open connections.
type countDriver struct {
	recDriver

	open *atomic.Int64
}

type countConn struct {
	recConn

	open *atomic.Int64
}

func (d countDriver) Open(string) (driver.Conn, error) {
	d.open.Add(1)
	return countConn{recConn: recConn(d.recDriver), open: d.open}, nil
}

func (c countConn) Close() error {
	c.open.Add(-1)
	return nil
}

// copyCountStore is [copyStore] with a [countDriver].
func copyCountStore(t *testing.T) (driverName string, log *recLog, copier *fakeCopier) {
	t.Helper()
	driverName = fmt.Sprintf("sqlstore-copydrv-%d", recDriverSeq.Add(1))
	log = &recLog{}
	open := &atomic.Int64{}
	sql.Register(driverName, countDriver{recDriver{log}, open})
	return driverName, log, &fakeCopier{log: log, open: open}
}

// holdConns takes n connections of db at the same time and then gives them
// back to the pool.
func holdConns(t *testing.T, db *sql.DB, n int) {
	t.Helper()
	conns := make([]*sql.Conn, 0, n)
	for range n {
		c, err := db.Conn(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		conns = append(conns, c)
	}
	for _, c := range conns {
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func (c *fakeCopier) countOpen() {
	if c.open != nil {
		c.openAtCall = append(c.openAtCall, c.open.Load())
	}
}

// copyStore registers a [recDriver] and returns its name, its log, and a
// copier that writes to the same log.
func copyStore(t *testing.T) (driverName string, log *recLog, copier *fakeCopier) {
	t.Helper()
	driverName = fmt.Sprintf("sqlstore-copydrv-%d", recDriverSeq.Add(1))
	log = &recLog{}
	sql.Register(driverName, recDriver{log})
	return driverName, log, &fakeCopier{log: log}
}

func TestCopies_EachTestGetsItsOwnDatabase(t *testing.T) {
	name, log, copier := copyStore(t)
	for range 2 {
		runInSubTest(t, func(s *httpenv.Session) {
			exec(t, s, "INSERT INTO items VALUES (1)")
		}, sqlstore.WithCopies(name, copier))
	}
	want := []string{
		"create db1", "INSERT INTO items VALUES (1)", "remove db1",
		"create db2", "INSERT INTO items VALUES (1)", "remove db2",
	}
	if got := log.all(); !slices.Equal(got, want) {
		t.Errorf("log = %q, want %q", got, want)
	}
}

func TestCopies_TransactionOfApplicationIsTransactionOfDatabase(t *testing.T) {
	name, log, copier := copyStore(t)
	runInSubTest(t, func(s *httpenv.Session) {
		db := sqlstore.DB(s)
		tx, err := db.BeginTx(s.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.ExecContext(s.Context(), "INSERT INTO items VALUES (1)"); err != nil {
			t.Fatal(err)
		}
		if err = tx.Commit(); err != nil {
			t.Fatal(err)
		}
		calls := s.Store[*sql.DB]().Calls("*")
		calls.Count(3)
		calls.SameTx()
		s.Store[*sql.DB]().Calls("INSERT items").Count(1)
	}, sqlstore.WithCopies(name, copier))

	want := []string{"create db1", "BEGIN", "INSERT INTO items VALUES (1)", "COMMIT", "remove db1"}
	if got := log.all(); !slices.Equal(got, want) {
		t.Errorf("log = %q, want %q", got, want)
	}
}

func TestCopies_SubSessionRestoresDatabase(t *testing.T) {
	name, log, copier := copyStore(t)
	runInSubTest(t, func(s *httpenv.Session) {
		exec(t, s, "INSERT parent")
		s.Run("sub", func(t *testing.T, child *httpenv.Session) {
			if sqlstore.DB(child) != sqlstore.DB(s) {
				t.Error("the sub-session got another *sql.DB than its parent")
			}
			exec(t, child, "INSERT child")
			child.Run("nested", func(t *testing.T, nested *httpenv.Session) {
				exec(t, nested, "INSERT nested")
			})
		})
		exec(t, s, "INSERT parent2")
	}, sqlstore.WithCopies(name, copier))

	want := []string{
		"create db1", "INSERT parent",
		"snapshot db1", "INSERT child",
		"snapshot db1", "INSERT nested", "restore db1",
		"restore db1",
		"INSERT parent2", "remove db1",
	}
	if got := log.all(); !slices.Equal(got, want) {
		t.Errorf("log = %q, want %q", got, want)
	}
}

func TestCopies_SubSessionClosesIdleConnectionsAndKeepsPoolSettings(t *testing.T) {
	name, _, copier := copyCountStore(t)
	runInSubTest(t, func(s *httpenv.Session) {
		db := sqlstore.DB(s)
		db.SetMaxIdleConns(5)
		holdConns(t, db, 3)
		s.Run("sub", func(t *testing.T, child *httpenv.Session) {
			exec(t, child, "INSERT child")
		})
		exec(t, s, "INSERT parent")
		holdConns(t, db, 4)
		if got := db.Stats().Idle; got != 4 {
			t.Errorf("idle connections after the sub-session = %d, want 4 of the limit 5 of the application", got)
		}
	}, sqlstore.WithCopies(name, copier))

	if want := []int64{0, 0}; !slices.Equal(copier.openAtCall, want) {
		t.Errorf("open connections at the snapshot and the restore = %v, want %v", copier.openAtCall, want)
	}
}

func TestCopies_SubSessionKeepsConnectionOfOpenTransaction(t *testing.T) {
	name, log, copier := copyCountStore(t)
	runInSubTest(t, func(s *httpenv.Session) {
		db := sqlstore.DB(s)
		holdConns(t, db, 2)
		tx, err := db.BeginTx(s.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		s.Run("sub", func(*testing.T, *httpenv.Session) {})
		if _, err = tx.ExecContext(s.Context(), "INSERT INTO items VALUES (1)"); err != nil {
			t.Fatalf("INSERT after the sub-session: %v", err)
		}
		if err = tx.Commit(); err != nil {
			t.Fatalf("Commit after the sub-session: %v", err)
		}
	}, sqlstore.WithCopies(name, copier))

	if want := []int64{1, 1}; !slices.Equal(copier.openAtCall, want) {
		t.Errorf("open connections at the snapshot and the restore = %v, want %v", copier.openAtCall, want)
	}
	if got := log.all(); !slices.Contains(got, "COMMIT") {
		t.Errorf("log = %q, want a COMMIT", got)
	}
}

// TestCopies_ConnectionInUseAtRestoreClosesAfterItsLastUse checks that the
// pool does not get back a connection that the application used during the
// restore. Such a connection can still use the replaced database, for example
// the deleted file of SQLite.
func TestCopies_ConnectionInUseAtRestoreClosesAfterItsLastUse(t *testing.T) {
	name, log, copier := copyCountStore(t)
	openAfterCommit := int64(-1)
	runInSubTest(t, func(s *httpenv.Session) {
		db := sqlstore.DB(s)
		tx, err := db.BeginTx(s.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		s.Run("sub", func(*testing.T, *httpenv.Session) {})
		if err = tx.Commit(); err != nil {
			t.Fatalf("Commit after the sub-session: %v", err)
		}
		openAfterCommit = copier.open.Load()
		exec(t, s, "INSERT parent")
	}, sqlstore.WithCopies(name, copier))

	if openAfterCommit != 0 {
		t.Errorf("open connections after the commit = %d, want 0", openAfterCommit)
	}
	if got := log.all(); !slices.Contains(got, "INSERT parent") {
		t.Errorf("log = %q, want the INSERT on a new connection", got)
	}
}

func TestCopies_RuleFailsStatementBeforeItRuns(t *testing.T) {
	name, log, copier := copyStore(t)
	errInjected := errors.New("injected")
	runInSubTest(t, func(s *httpenv.Session) {
		s.Store[*sql.DB]().On("INSERT items").Times(1).ReturnError(errInjected)
		db := sqlstore.DB(s)
		if _, err := db.ExecContext(s.Context(), "INSERT INTO items VALUES (1)"); !errors.Is(err, errInjected) {
			t.Errorf("first INSERT: err = %v, want the injected error", err)
		}
		if _, err := db.ExecContext(s.Context(), "INSERT INTO items VALUES (2)"); err != nil {
			t.Errorf("second INSERT: %v", err)
		}
		s.Store[*sql.DB]().Calls("INSERT items").Count(2)
	}, sqlstore.WithCopies(name, copier))

	if got := log.all(); slices.Contains(got, "INSERT INTO items VALUES (1)") {
		t.Errorf("the driver got the statement that the rule failed: %q", got)
	}
}

func TestCopies_RuleFailsCommitAndRollsBack(t *testing.T) {
	name, log, copier := copyStore(t)
	runInSubTest(t, func(s *httpenv.Session) {
		s.Store[*sql.DB]().On("COMMIT").Fail(dokime.FaultConflict)
		tx, err := sqlstore.DB(s).BeginTx(s.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.ExecContext(s.Context(), "INSERT INTO items VALUES (1)"); err != nil {
			t.Fatal(err)
		}
		if err = tx.Commit(); err == nil {
			t.Error("Commit returned no error, want the fault")
		}
	}, sqlstore.WithCopies(name, copier))

	want := []string{"create db1", "BEGIN", "INSERT INTO items VALUES (1)", "ROLLBACK", "remove db1"}
	if got := log.all(); !slices.Equal(got, want) {
		t.Errorf("log = %q, want %q", got, want)
	}
}

func TestCopies_QueryRecordsRowsThatApplicationRead(t *testing.T) {
	name, _, copier := copyStore(t)
	runInSubTest(t, func(s *httpenv.Session) {
		rows, err := sqlstore.DB(s).QueryContext(s.Context(), "SELECT n FROM items")
		if err != nil {
			t.Fatal(err)
		}
		func() {
			defer rows.Close()
			for rows.Next() {
				t.Error("the driver returned a row")
			}
			if err = rows.Err(); err != nil {
				t.Fatal(err)
			}
		}()
		calls := s.Store[*sql.DB]().Calls("SELECT items")
		calls.Count(1)
		if got := calls.At(0).Rows; got != 0 {
			t.Errorf("Rows = %d, want 0", got)
		}
	}, sqlstore.WithCopies(name, copier))
}

func TestCopies_ParallelSubSessionsFailTheParent(t *testing.T) {
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		name, _, copier := copyStore(t)
		httpenv.Run(t, nil, func(s *httpenv.Session) {
			s.Run("p1", func(t *testing.T, _ *httpenv.Session) { t.Parallel() })
		}, sqlstore.WithCopies(name, copier))
	})
	if !failed || !strings.Contains(out, "isolated in place") {
		t.Errorf("failed = %v, want a failure about isolation in place; output:\n%s", failed, out)
	}
}

func TestCopies_SnapshotErrorFailsSubSession(t *testing.T) {
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		name, _, copier := copyStore(t)
		copier.snapshotErr = errors.New("database in use")
		httpenv.Run(t, nil, func(s *httpenv.Session) {
			s.Run("sub", func(t *testing.T, _ *httpenv.Session) { t.Error("the sub-session ran") })
		}, sqlstore.WithCopies(name, copier))
	})
	if !failed || !strings.Contains(out, "save the database for the sub-session: database in use") ||
		strings.Contains(out, "the sub-session ran") {
		t.Errorf("failed = %v, want only the failure of the snapshot; output:\n%s", failed, out)
	}
}

func TestCopies_RejectsOptionsOfTransactionStore(t *testing.T) {
	name, _, copier := copyStore(t)
	for _, tc := range []struct {
		name string
		opt  dokime.EnvironmentOption
		want string
	}{
		{"nil copier", sqlstore.WithCopies(name, nil), "the copier must not be nil"},
		{
			"savepoint option",
			sqlstore.WithCopies(name, copier, sqlstore.WithStatementSavepoints()),
			"WithStatementSavepoints is an option for the transaction of a test",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := httpenv.New(nil, tc.opt)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want an error with %q", err, tc.want)
			}
		})
	}
}

package integration_test

import (
	"context"
	"database/sql"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/sqlstore"
)

// The tests in this file run the SQL store of sqlstore.WithCopies against
// real databases. Each test gets a copy of a template database.

// copyBackend is a database for the tests of WithCopies.
type copyBackend struct {
	name    string
	dialect string
	// option returns the store of a new environment.
	option func(t *testing.T) dokime.EnvironmentOption
}

func copyBackends() []copyBackend {
	postgres := func(driver string) func(*testing.T) dokime.EnvironmentOption {
		return func(*testing.T) dokime.EnvironmentOption {
			return sqlstore.WithCopies(driver, sqlstore.PostgresCopier(driver, pgDSN, pgTemplate))
		}
	}
	sqlite := func(wal bool) func(*testing.T) dokime.EnvironmentOption {
		return func(t *testing.T) dokime.EnvironmentOption {
			return sqlstore.WithCopies("sqlite", sqlstore.SQLiteCopier("sqlite", sqliteTemplate(t, wal), nil))
		}
	}
	return []copyBackend{
		{name: "postgres-pq", dialect: "postgres", option: postgres("postgres")},
		{name: "postgres-pgx", dialect: "postgres", option: postgres("pgx")},
		{name: "sqlite", dialect: "sqlite", option: sqlite(false)},
		{name: "sqlite-wal", dialect: "sqlite", option: sqlite(true)},
	}
}

// sqliteTemplate creates a template file with the items table. With wal, the
// template stays open in the mode with a write-ahead log, so a part of its
// data is only in the log.
func sqliteTemplate(t *testing.T, wal bool) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "template.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if wal {
		if _, err = db.ExecContext(t.Context(), "PRAGMA journal_mode = WAL"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
	}
	createSchema(t, db, "sqlite")
	if !wal {
		if err = db.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func newCopiesEnv(t *testing.T, backend copyBackend) *httpenv.Environment {
	t.Helper()
	env, err := httpenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			return newItemsHandler(sqlstore.DB(s), backend.dialect)
		},
		backend.option(t),
	)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func eachCopyBackend(t *testing.T, fn func(t *testing.T, backend copyBackend, env *httpenv.Environment)) {
	t.Helper()
	t.Parallel()
	for _, backend := range copyBackends() {
		t.Run(backend.name, func(t *testing.T) {
			t.Parallel()
			fn(t, backend, newCopiesEnv(t, backend))
		})
	}
}

func TestCopies_EachTestGetsAnEmptyDatabase(t *testing.T) {
	eachCopyBackend(t, func(t *testing.T, _ copyBackend, env *httpenv.Environment) {
		for _, name := range []string{"first", "second"} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				env.Run(t, func(s *httpenv.Session) {
					if got := countItems(t, s); got != 0 {
						t.Fatalf("expected an empty database, got %d rows", got)
					}
					postItem(s, name)
					postItem(s, name)
					if got := countItems(t, s); got != 2 {
						t.Fatalf("expected 2 rows, got %d", got)
					}
					s.Store[*sql.DB]().Calls("INSERT items").Count(2)
				})
			})
		}
	})
}

// wantItems fails the test if the database of the session does not have n
// rows in the items table.
func wantItems(t *testing.T, s *httpenv.Session, where string, n int64) {
	t.Helper()
	if got := countItems(t, s); got != n {
		t.Fatalf("%s: expected %d rows, got %d", where, n, got)
	}
}

func TestCopies_SubSessionRestoresDatabase(t *testing.T) {
	eachCopyBackend(t, func(t *testing.T, _ copyBackend, env *httpenv.Environment) {
		env.Run(t, func(s *httpenv.Session) {
			postItem(s, "level-0")

			s.Run("level-1", func(t *testing.T, l1 *httpenv.Session) {
				postItem(l1, "level-1")
				wantItems(t, l1, "level-1", 2)
				l1.Run("level-2", func(t *testing.T, l2 *httpenv.Session) {
					postItem(l2, "level-2")
					wantItems(t, l2, "level-2", 3)
				})
				wantItems(t, l1, "level-1 after level-2", 2)
			})

			s.Run("sibling", func(t *testing.T, c *httpenv.Session) {
				wantItems(t, c, "sibling", 1)
				postItem(c, "sibling")
			})

			wantItems(t, s, "top level after the sub-tests", 1)
			postItem(s, "after")
			wantItems(t, s, "top level", 2)
		})
	})
}

// TestCopies_TwoTransactionsAreOpenAtTheSameTime checks what the transaction
// of a test cannot give. The 2 open transactions do not see the rows of each
// other before the commit.
func TestCopies_TwoTransactionsAreOpenAtTheSameTime(t *testing.T) {
	eachCopyBackend(t, func(t *testing.T, backend copyBackend, env *httpenv.Environment) {
		if backend.dialect == "sqlite" {
			t.Skip("SQLite has 1 writer at a time")
		}
		env.Run(t, func(s *httpenv.Session) {
			db, ctx := sqlstore.DB(s), s.Context()
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			first, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
			must(err)
			defer func() { _ = first.Rollback() }()
			second, err := db.BeginTx(ctx, nil)
			must(err)
			defer func() { _ = second.Rollback() }()

			_, err = first.ExecContext(ctx, "INSERT INTO items (name) VALUES ('first')")
			must(err)
			var n int
			must(second.QueryRowContext(ctx, "SELECT COUNT(*) FROM items").Scan(&n))
			if n != 0 {
				t.Errorf("the second transaction saw %d rows of the open first transaction", n)
			}
			var level string
			must(first.QueryRowContext(ctx, "SHOW transaction_isolation").Scan(&level))
			if level != "serializable" {
				t.Errorf("isolation level = %q, want serializable", level)
			}
			must(first.Commit())
			must(second.Commit())

			calls := s.Store[*sql.DB]().Calls("tx")
			calls.Count(4)
			if tx := calls.At(0).Tx; tx == 0 || tx == calls.At(1).Tx {
				t.Errorf("the 2 BEGIN calls have the transactions %d and %d, want 2 different IDs", tx, calls.At(1).Tx)
			}
		})
	})
}

func TestCopies_DeferredConstraintFailsTheCommit(t *testing.T) {
	eachCopyBackend(t, func(t *testing.T, backend copyBackend, env *httpenv.Environment) {
		if backend.dialect != "postgres" {
			t.Skip("the test uses a deferred constraint of Postgres")
		}
		env.Run(t, func(s *httpenv.Session) {
			db, ctx := sqlstore.DB(s), s.Context()
			if _, err := db.ExecContext(ctx, `CREATE TABLE notes (
				item_id INT REFERENCES items (id) DEFERRABLE INITIALLY DEFERRED)`); err != nil {
				t.Fatal(err)
			}
			tx, err := db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = tx.ExecContext(ctx, "INSERT INTO notes (item_id) VALUES (12345)"); err != nil {
				t.Fatalf("the INSERT failed before the commit: %v", err)
			}
			if err = tx.Commit(); err == nil || !strings.Contains(err.Error(), "foreign key") {
				t.Errorf("Commit: err = %v, want the error of the foreign key", err)
			}
		})
	})
}

func TestCopies_FaultAbortsTheTransactionOfTheDatabase(t *testing.T) {
	eachCopyBackend(t, func(t *testing.T, backend copyBackend, env *httpenv.Environment) {
		if backend.dialect != "postgres" {
			t.Skip("only Postgres aborts a transaction after an error")
		}
		env.Run(t, func(s *httpenv.Session) {
			db, ctx := sqlstore.DB(s), s.Context()
			s.Store[*sql.DB]().On("INSERT items").Times(1).Fail(dokime.FaultConflict)
			tx, err := db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback() }()
			if _, err = tx.ExecContext(ctx, "INSERT INTO items (name) VALUES ('a')"); err == nil {
				t.Fatal("the INSERT returned no error, want the fault")
			}
			// The database rejects the next statement, as after a real error.
			_, err = tx.ExecContext(ctx, "INSERT INTO items (name) VALUES ('b')")
			if err == nil || !strings.Contains(err.Error(), "abort") {
				t.Errorf("statement after the fault: err = %v, want the error of an aborted transaction", err)
			}
			_ = tx.Rollback()
			if got := countItems(t, s); got != 0 {
				t.Errorf("expected no rows after the rollback, got %d", got)
			}
		})
	})
}

func TestPostgresCopier_SnapshotFailsWhileAConnectionIsOpen(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	copier := sqlstore.PostgresCopier("postgres", pgDSN, pgTemplate)
	dsn, err := copier.Create(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if rmErr := copier.Remove(ctx, dsn); rmErr != nil {
			t.Errorf("Remove: %v", rmErr)
		}
	}()
	held, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if err = held.PingContext(ctx); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	_, err = copier.Snapshot(ctx, dsn)
	if err == nil || !strings.Contains(err.Error(), "without connections") {
		t.Errorf("Snapshot with an open connection: err = %v, want an error that names the cause", err)
	}
	if d := time.Since(start); d > 30*time.Second {
		t.Errorf("Snapshot took %s", d)
	}
}

func TestCopies_ApplicationRunsOnItsOwnDatabase(t *testing.T) {
	t.Parallel()
	// #region sql_copies
	env, err := httpenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			return newItemsHandler(sqlstore.DB(s), "postgres") // sqlstore.DB(s) is a *sql.DB of the pgx driver.
		},
		// pgTemplate is the name of a database with the schema of the application.
		sqlstore.WithCopies("pgx", sqlstore.PostgresCopier("pgx", pgDSN, pgTemplate)),
	)
	// #endregion
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *httpenv.Session) {
		s.App.POST("/tx/commit").JSON(map[string]any{"name": "committed"}).Expect().Status(http.StatusCreated)
		s.App.POST("/tx/rollback").JSON(map[string]any{"name": "rolled-back"}).Expect().Status(http.StatusOK)
		if got := countItems(t, s); got != 1 {
			t.Fatalf("expected the row of the committed transaction, got %d rows", got)
		}
	})
}

func TestCopies_FaultAfterEffectKeepsTheRowAndHidesTheResult(t *testing.T) {
	eachCopyBackend(t, func(t *testing.T, backend copyBackend, env *httpenv.Environment) {
		env.Run(t, func(s *httpenv.Session) {
			db, ctx := sqlstore.DB(s), s.Context()
			s.Store[*sql.DB]().On("INSERT items").Times(1).AfterEffect().Fail(dokime.FaultConnLost)
			if _, err := insertItem(ctx, db, backend.dialect, "kept", 0); err == nil {
				t.Fatal("the INSERT returned no error, want the fault")
			}
			// The application lost the connection after the INSERT ran, so the
			// row is in the database. The pool opens a new connection.
			if got := countItems(t, s); got != 1 {
				t.Errorf("expected the row of the INSERT, got %d rows", got)
			}
			if _, err := insertItem(ctx, db, backend.dialect, "next", 0); err != nil {
				t.Errorf("INSERT after the lost connection: %v", err)
			}
			s.Store[*sql.DB]().Calls("INSERT items").Count(2)
		})
	})
}

func TestDropLeftoverCopies_KeepsCopiesOfRunningCopier(t *testing.T) {
	// Another test of the package can run at the same time, so the test
	// checks only its own databases.
	t.Parallel()
	ctx := t.Context()
	copier := sqlstore.PostgresCopier("pgx", pgDSN, pgTemplate)
	dsn, err := copier.Create(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = copier.Remove(context.WithoutCancel(ctx), dsn) })
	live := strings.TrimPrefix(mustParseURL(t, dsn).Path, "/")
	const dead = "dokime_copy_ended_sqlstore_process_1"

	db, err := sql.Open("pgx", pgDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err = db.ExecContext(ctx, "CREATE DATABASE "+dead); err != nil {
		t.Fatal(err)
	}

	// The connection of the copier has the run name as application_name, so
	// the copy of this process stays.
	if _, err = sqlstore.DropLeftoverCopies(ctx, db); err != nil {
		t.Fatal(err)
	}
	if !databaseExists(ctx, t, live) {
		t.Errorf("the copy of the running process %s must stay", live)
	}
	if databaseExists(ctx, t, dead) {
		t.Errorf("the copy of the ended process %s must be dropped", dead)
	}
}

func mustParseURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

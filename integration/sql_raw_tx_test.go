package integration_test

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/sqlstore"
)

// The tests in this file send BEGIN, COMMIT, and ROLLBACK as SQL text, not with
// BeginTx. Such a statement must not end the transaction of the test.

// rawTxDB opens the database of the backend with an own table, so a leaked row
// cannot change other tests.
func rawTxDB(t *testing.T, backend dbBackend) (*sql.DB, string) {
	t.Helper()
	db, err := sql.Open(backend.driver, backend.dsn(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	table := "raw_tx_" + strings.NewReplacer("/", "_", " ", "_").Replace(strings.ToLower(t.Name()))
	if len(table) > 60 {
		table = table[len(table)-60:]
	}
	if _, err = db.Exec("DROP TABLE IF EXISTS " + table); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("CREATE TABLE " + table + " (n int)"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = db.Exec("DROP TABLE IF EXISTS " + table) })
	return db, table
}

func rawTxEnv(t *testing.T, db *sql.DB) *httpenv.Environment {
	t.Helper()
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
		sqlstore.WithDB(db),
	)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func countRows(t *testing.T, q interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}, table string,
) int {
	t.Helper()
	var n int
	if err := q.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM "+table).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	return n
}

func TestSQL_RawTransactionOnConnIsSavepoint(t *testing.T) {
	t.Parallel()
	for _, backend := range allBackends(t) {
		t.Run(backend.name, func(t *testing.T) {
			t.Parallel()
			db, table := rawTxDB(t, backend)
			env := rawTxEnv(t, db)
			t.Run("test", func(t *testing.T) {
				env.Run(t, func(s *httpenv.Session) { runRawTransactions(t, s, table) })
			})
			if got := countRows(t, db, table); got != 0 {
				t.Fatalf("%d rows stayed after the test", got)
			}
		})
	}
}

// runRawTransactions commits 1 transaction and rolls back 1 transaction with
// SQL text on a [sql.Conn].
func runRawTransactions(t *testing.T, s *httpenv.Session, table string) {
	t.Helper()
	ctx := s.Context()
	conn, err := sqlstore.DB(s).Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, stmt := range []string{
		"BEGIN", "INSERT INTO " + table + " VALUES (1)", "COMMIT",
		"BEGIN", "INSERT INTO " + table + " VALUES (2)", "ROLLBACK",
	} {
		if _, err = conn.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	// A COMMIT without a transaction does nothing, as on Postgres and MySQL.
	if _, err = sqlstore.DB(s).ExecContext(ctx, "COMMIT"); err != nil {
		t.Fatalf("COMMIT without a transaction: %v", err)
	}
	if _, err = conn.ExecContext(ctx, "INSERT INTO "+table+" VALUES (3)"); err != nil {
		t.Fatal(err)
	}
	if got := countRows(t, conn, table); got != 2 {
		t.Fatalf("expected the committed row and the last row, got %d", got)
	}
	// The application sees the statements of the transaction.
	s.Store[*sql.DB]().Calls("tx").Count(4)
}

func TestSQL_RawTransactionMisuseFailsTest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		backends []string
		run      func(s *httpenv.Session, table string) error
	}{
		{
			name:     "nested BEGIN",
			backends: []string{"postgres", "mysql", "sqlite"},
			run: func(s *httpenv.Session, _ string) error {
				conn, err := sqlstore.DB(s).Conn(s.Context())
				if err != nil {
					return err
				}
				defer conn.Close()
				if _, err = conn.ExecContext(s.Context(), "BEGIN"); err != nil {
					return err
				}
				_, err = conn.ExecContext(s.Context(), "BEGIN")
				return err
			},
		},
		{
			// The MySQL driver rejects a string with 2 statements by default.
			name:     "COMMIT with another statement",
			backends: []string{"postgres", "sqlite"},
			run: func(s *httpenv.Session, table string) error {
				_, err := sqlstore.DB(s).ExecContext(s.Context(), "COMMIT; INSERT INTO "+table+" VALUES (1)")
				return err
			},
		},
		{
			name:     "MySQL DDL",
			backends: []string{"mysql"},
			run: func(s *httpenv.Session, table string) error {
				_, err := sqlstore.DB(s).ExecContext(s.Context(), "ALTER TABLE "+table+" ADD COLUMN m int")
				return err
			},
		},
		{
			name:     "MySQL autocommit",
			backends: []string{"mysql"},
			run: func(s *httpenv.Session, _ string) error {
				_, err := sqlstore.DB(s).ExecContext(s.Context(), "SET autocommit = 1")
				return err
			},
		},
	} {
		for _, backend := range allBackends(t) {
			if !strings.Contains(strings.Join(tc.backends, " "), backend.name) {
				continue
			}
			t.Run(tc.name+"/"+backend.name, func(t *testing.T) {
				t.Parallel()
				checkMisuseFails(t, backend, tc.run)
			})
		}
	}
}

// checkMisuseFails runs the statements after an INSERT. The statements must
// fail. The test must also fail. The INSERT must not stay.
func checkMisuseFails(t *testing.T, backend dbBackend, run func(s *httpenv.Session, table string) error) {
	t.Helper()
	db, table := rawTxDB(t, backend)
	env := rawTxEnv(t, db)
	var runErr error
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		env.Run(t, func(s *httpenv.Session) {
			if _, err := sqlstore.DB(s).ExecContext(s.Context(), "INSERT INTO "+table+" VALUES (1)"); err != nil {
				t.Fatal(err)
			}
			runErr = run(s, table)
		})
	})
	if runErr == nil || !failed || !strings.Contains(out, "test isolation") {
		t.Errorf("want an error and a failed test, got %v, failed %v, output:\n%s", runErr, failed, out)
	}
	if got := countRows(t, db, table); got != 0 {
		t.Fatalf("%d rows stayed after the test", got)
	}
}

func TestSQL_MySQLTemporaryTableKeepsTransaction(t *testing.T) {
	// CREATE TEMPORARY TABLE does not commit the transaction in MySQL. The
	// sub-test must end before the count, so it does not call t.Parallel.
	for _, backend := range allBackends(t) {
		if backend.name != "mysql" {
			continue
		}
		db, table := rawTxDB(t, backend)
		env := rawTxEnv(t, db)
		t.Run("test", func(t *testing.T) {
			env.Run(t, func(s *httpenv.Session) {
				ctx := s.Context()
				for _, sql := range []string{
					"INSERT INTO " + table + " VALUES (1)",
					"CREATE TEMPORARY TABLE raw_tx_tmp (n int)",
					"DROP TEMPORARY TABLE raw_tx_tmp",
				} {
					if _, err := sqlstore.DB(s).ExecContext(ctx, sql); err != nil {
						t.Fatalf("%s: %v", sql, err)
					}
				}
			})
		})
		if got := countRows(t, db, table); got != 0 {
			t.Fatalf("%d rows stayed after the test", got)
		}
	}
}

// TestSQL_FailsWhenStatementEndsTransactionOfTest runs a statement that
// commits the transaction of the test on MySQL without a COMMIT in its text.
// MySQL runs the text of a comment that starts with "/*!".
// The test writes no row, because the other tests share the database.
func TestSQL_FailsWhenStatementEndsTransactionOfTest(t *testing.T) {
	t.Parallel()
	admin, err := sql.Open("mysql", mysqlDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	defer func() {
		_, _ = admin.ExecContext(t.Context(), "DROP TABLE IF EXISTS hidden_ddl")
	}()

	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		db := sqlstore.Begin(t, admin)
		ctx := t.Context()
		if _, execErr := db.ExecContext(ctx, "/*!50001 CREATE TABLE hidden_ddl (id INT) */"); execErr != nil {
			t.Fatal(execErr)
		}
	})
	if !failed || !strings.Contains(out, "the transaction of the test ended before the end of the test") {
		t.Errorf("failed = %v, want the failure of the ended transaction; output:\n%s", failed, out)
	}
	if !strings.Contains(out, "/*!50001 CREATE TABLE hidden_ddl (id INT) */") {
		t.Errorf("the failure does not name the statement that ended the transaction; output:\n%s", out)
	}
}

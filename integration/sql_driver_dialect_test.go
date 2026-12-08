package integration_test

import (
	"database/sql"
	"errors"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/sqlstore"
	"github.com/sollniss/dokime/statement"
)

// The tests in this file use the SQL store without dokime.WithDialect. The
// store then finds the dialect from the driver.

func TestSQL_PostgresDriverAbortsTransactionAfterFault(t *testing.T) {
	t.Parallel()
	db, err := sql.Open("pgx", pgDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	var updateErr, selectErr, commitErr error
	env, err := httpenv.New(func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
		appDB := sqlstore.DB(s)
		mux := http.NewServeMux()
		mux.HandleFunc("POST /tx", func(_ http.ResponseWriter, r *http.Request) {
			tx, _ := appDB.BeginTx(r.Context(), nil)
			_, updateErr = tx.ExecContext(r.Context(), "UPDATE items SET name = 'x'")
			_, selectErr = tx.ExecContext(r.Context(), "SELECT 1")
			commitErr = tx.Commit()
		})
		return mux
	}, sqlstore.WithDB(db))
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		s.Store[*sql.DB]().On("UPDATE items").Fail(dokime.FaultDeadlock)
		s.App.POST("/tx").Expect().Status(http.StatusOK)
		if updateErr == nil {
			t.Fatal("the UPDATE must fail")
		}
		// The database rejects the statement after the fault itself.
		if pgErr, ok := errors.AsType[*pgconn.PgError](selectErr); !ok || pgErr.Code != "25P02" {
			t.Errorf("SELECT after the fault: %v, want SQLSTATE 25P02", selectErr)
		}
		if commitErr == nil {
			t.Error("the COMMIT of the aborted transaction must fail")
		}
		if c := s.Store[*sql.DB]().Calls("SELECT").Last(); c.Fault != "" || c.Injected {
			t.Errorf("the SELECT has the error of the database, not a fault: %+v", c)
		}
	})
}

func TestSQL_MySQLDriverClassifiesWithMySQLSyntax(t *testing.T) {
	t.Parallel()
	db, err := sql.Open("mysql", mysqlDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
		sqlstore.WithDB(db),
	)
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		// In MySQL, the backslash escapes the quote, so the text is 1 SELECT.
		const text = `SELECT 'it\'s; DELETE FROM items' AS note`
		if _, execErr := sqlstore.DB(s).ExecContext(s.Context(), text); execErr != nil {
			t.Fatal(execErr)
		}
		c := s.Store[*sql.DB]().Calls("*").Count(1).Last()
		if c.Statement.Kind != statement.Read || c.Statement.Verb != "SELECT" {
			t.Errorf("the statement is %s %s, want a read", c.Statement.Verb, c.Statement.Kind)
		}
	})
}

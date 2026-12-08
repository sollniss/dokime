package integration_test

import (
	"database/sql"
	"errors"
	"net/http"
	"testing"

	"github.com/go-sql-driver/mysql"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/sqlstore"
	"github.com/sollniss/dokime/x/mysqlstore"
)

func TestDialect_FaultsMatchMySQLErrors(t *testing.T) {
	db, err := sql.Open("mysql", mysqlDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	var insertErr error
	env, err := httpenv.New(func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
		appDB := sqlstore.DB(s)
		mux := http.NewServeMux()
		mux.HandleFunc("POST /items/{id}", func(_ http.ResponseWriter, r *http.Request) {
			_, insertErr = appDB.ExecContext(r.Context(),
				"INSERT INTO items (id, name) VALUES (?, 'x')", r.PathValue("id"))
		})
		return mux
	},
		// #region mysql_dialect
		mysqlstore.WithDB(db), // Errors as *mysql.MySQLError.
		// #endregion
	)
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		s.App.POST("/items/1").Expect()
		if insertErr != nil {
			t.Fatalf("first insert: %v", insertErr)
		}
		s.App.POST("/items/1").Expect()
		realErr, ok := errors.AsType[*mysql.MySQLError](insertErr)
		if !ok {
			t.Fatalf("real duplicate: %v, want *mysql.MySQLError", insertErr)
		}

		s.Store[*sql.DB]().On("INSERT items").Times(1).FailDuplicate("PRIMARY")
		s.App.POST("/items/2").Expect()
		if injected, isMySQL := errors.AsType[*mysql.MySQLError](insertErr); !isMySQL ||
			injected.Number != realErr.Number || injected.SQLState != realErr.SQLState {
			t.Errorf("injected duplicate: %v, want number %d and state %s as the real error %v",
				insertErr, realErr.Number, realErr.SQLState, realErr)
		}

		// database/sql must not retry the lost connection, so the
		// application sees the fault and the row is not there.
		s.Store[*sql.DB]().On("INSERT items").Times(1).Fail(dokime.FaultConnLost)
		s.App.POST("/items/3").Expect()
		if !errors.Is(insertErr, mysql.ErrInvalidConn) {
			t.Errorf("lost connection: %v, want mysql.ErrInvalidConn", insertErr)
		}
		if n := countItems(t, s); n != 1 {
			t.Errorf("items has %d rows, want 1", n)
		}
	})
}

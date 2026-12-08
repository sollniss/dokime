package integration_test

import (
	"database/sql"
	"errors"
	"net/http"
	"testing"

	"github.com/lib/pq"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/sqlstore"
	"github.com/sollniss/dokime/x/pqstore"
)

func TestDialect_FaultsMatchPqErrors(t *testing.T) {
	db, err := sql.Open("postgres", pgDSN)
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
				"INSERT INTO items (id, name) VALUES ($1, 'x')", r.PathValue("id"))
		})
		return mux
	},
		// #region pq_dialect
		pqstore.WithDB(db), // Errors as *pq.Error.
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
		realErr, ok := errors.AsType[*pq.Error](insertErr)
		if !ok {
			t.Fatalf("real duplicate: %v, want *pq.Error", insertErr)
		}

		s.Store[*sql.DB]().On("INSERT items").Times(1).FailDuplicate("items_pkey")
		s.App.POST("/items/2").Expect()
		injected, isPq := errors.AsType[*pq.Error](insertErr)
		if !isPq || injected.Code != realErr.Code || injected.Constraint != realErr.Constraint ||
			injected.Message != realErr.Message {
			t.Errorf("injected duplicate: %#v, want code, constraint, and message of the real error %#v",
				insertErr, realErr)
		}
	})
}

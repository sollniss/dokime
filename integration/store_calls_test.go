package integration_test

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/sqlstore"
	"github.com/sollniss/dokime/x/pgxstore"
)

func TestStoreCalls_RecordsRetriedTransaction(t *testing.T) {
	for _, b := range allBackends(t) {
		t.Run(b.name, func(t *testing.T) { testStoreCallsOn(t, b) })
	}
}

// testStoreCallsOn records the statements of a request on 1 backend and
// injects a conflict into the first INSERT.
func testStoreCallsOn(t *testing.T, b dbBackend) {
	t.Helper()
	db, err := sql.Open(b.driver, b.dsn(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	createSchema(t, db, b.dialect)

	// On Postgres, the store adds the statement savepoints by itself.
	env, err := httpenv.New(func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
		mux := http.NewServeMux()
		mux.HandleFunc("POST /items", retryInsertHandler(sqlstore.DB(s), b.dialect))
		return mux
	}, sqlstore.WithDB(db))
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		store := s.Store[*sql.DB]()
		store.On("INSERT items").Times(1).Fail(dokime.FaultConflict)
		resp := s.App.POST("/items").Expect().Status(http.StatusCreated)

		store.SpanCalls(resp.Span(), "INSERT items").Count(2)
		inserts := store.Calls("INSERT items")
		if first, second := inserts.At(0), inserts.At(1); !first.Injected || second.Injected || second.Tx == first.Tx {
			t.Errorf("first insert = %+v, second insert = %+v", first, second)
		}
		store.Calls("ROLLBACK").Count(1)
		store.Calls("COMMIT").Count(1)
		if rows := store.Calls("read items").Last().Rows; rows != 1 {
			t.Errorf("the SELECT returned %d rows, want 1", rows)
		}
		if n := countItems(t, s); n != 1 {
			t.Errorf("items has %d rows, want 1", n)
		}
	})
}

func retryInsertHandler(db *sql.DB, dialect string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var txErr error
		for range 3 {
			if txErr = insertInTx(r.Context(), db, dialect); txErr == nil {
				break
			}
		}
		if txErr != nil {
			http.Error(w, txErr.Error(), http.StatusInternalServerError)
			return
		}
		rows, err := db.QueryContext(r.Context(), "SELECT id FROM items")
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		defer rows.Close()
		for rows.Next() {
		}
		if rows.Err() != nil {
			http.Error(w, rows.Err().Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusCreated)
	}
}

func insertInTx(ctx context.Context, db *sql.DB, dialect string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err = insertItemTx(ctx, tx, dialect, "a", 1); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

func TestDialect_FaultsMatchPostgresErrors(t *testing.T) {
	db, err := sql.Open("pgx", pgDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	type result struct {
		insertErr, updateErr, selectErr, commitErr error
	}
	var got result
	env, err := httpenv.New(func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
		appDB := sqlstore.DB(s)
		mux := http.NewServeMux()
		mux.HandleFunc("POST /tx", func(_ http.ResponseWriter, r *http.Request) {
			tx, _ := appDB.BeginTx(r.Context(), nil)
			got.insertErr = insertItemTx(r.Context(), tx, "postgres", "in-tx", 1)
			_, got.updateErr = tx.ExecContext(r.Context(), "UPDATE items SET name = 'x'")
			var n int
			got.selectErr = tx.QueryRowContext(r.Context(), "SELECT count(*) FROM items").Scan(&n)
			got.commitErr = tx.Commit()
		})
		mux.HandleFunc("POST /commit", func(_ http.ResponseWriter, r *http.Request) {
			tx, _ := appDB.BeginTx(r.Context(), nil)
			got.insertErr = insertItemTx(r.Context(), tx, "postgres", "committed", 1)
			got.commitErr = tx.Commit()
		})
		return mux
	},
		// #region pgx_dialect
		sqlstore.WithDB(db,
			dokime.WithDialect(pgxstore.Dialect()), // Errors as *pgconn.PgError.
		),
		// #endregion
	)
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		s.Store[*sql.DB]().On("UPDATE items").Fail(dokime.FaultDeadlock)
		s.App.POST("/tx").Expect().Status(http.StatusOK)

		var pgErr *pgconn.PgError
		switch {
		case got.insertErr != nil:
			t.Errorf("insert: %v", got.insertErr)
		case !errors.As(got.updateErr, &pgErr) || pgErr.Code != "40P01":
			t.Errorf("update: %v, want SQLSTATE 40P01", got.updateErr)
		case !errors.As(got.selectErr, &pgErr) || pgErr.Code != "25P02":
			t.Errorf("select: %v, want SQLSTATE 25P02", got.selectErr)
		case !errors.Is(got.commitErr, pgx.ErrTxCommitRollback):
			t.Errorf("commit: %v, want pgx.ErrTxCommitRollback", got.commitErr)
		}
		// The commit rolled back, so the row of the transaction is not there,
		// and the transaction of the test still works.
		if n := countItems(t, s); n != 0 {
			t.Errorf("items has %d rows after the rollback, want 0", n)
		}
	})

	got = result{}
	env.Run(t, func(s *httpenv.Session) {
		s.Store[*sql.DB]().On("COMMIT").AfterEffect().Fail(dokime.FaultConnLost)
		s.App.POST("/commit").Expect().Status(http.StatusOK)
		if got.commitErr == nil {
			t.Error("commit: nil, want the error of a lost connection")
		}
		// The commit ran before the error, so the row is there.
		if n := countItems(t, s); n != 1 {
			t.Errorf("items has %d rows after the commit, want 1", n)
		}
	})
}

// insertWithRealError inserts an item. Then it sends an INSERT that the
// server rejects with 23505. The real error aborts the transaction.
func insertWithRealError(ctx context.Context, tx pgx.Tx) error {
	if _, err := insertItemPgx(ctx, tx, "a"); err != nil {
		return err
	}
	_, dupErr := tx.Exec(ctx, "INSERT INTO items (id, name) VALUES (1, 'x'), (1, 'y')")
	if pgErr, ok := errors.AsType[*pgconn.PgError](dupErr); !ok || pgErr.Code != "23505" {
		return errors.Join(errors.New("want a real 23505"), dupErr)
	}
	return nil
}

func TestStoreCalls_RecordsPgxRetry(t *testing.T) {
	var attempts int
	var got error
	env, err := httpenv.New(func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
		pool := pgxstore.Pool(s)
		mux := http.NewServeMux()
		mux.HandleFunc("POST /items", func(_ http.ResponseWriter, r *http.Request) {
			// The handler retries a serialization failure, as an application
			// must.
			for attempts = 1; attempts <= 3; attempts++ {
				got = pgx.BeginFunc(r.Context(), pool, func(tx pgx.Tx) error {
					return insertWithRealError(r.Context(), tx)
				})
				if pgErr, ok := errors.AsType[*pgconn.PgError](got); !ok || pgErr.Code != "40001" {
					return
				}
			}
		})
		return mux
	}, pgxstore.WithTemplate(pgDSN, pgTemplate))
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		pool := s.Store[*pgxpool.Pool]()
		// The first attempt fails at the INSERT. The second attempt passes the
		// INSERT. Then the real error of the server aborts the transaction, so
		// the COMMIT rolls back.
		pool.On("INSERT items").Times(1).Fail(dokime.FaultConflict)
		resp := s.App.POST("/items").Expect().Status(http.StatusOK)

		if attempts != 2 || !errors.Is(got, pgx.ErrTxCommitRollback) {
			t.Errorf("attempts = %d, error = %v; want 2 attempts and pgx.ErrTxCommitRollback", attempts, got)
		}
		pool.SpanCalls(resp.Span(), "BEGIN").Count(2)
		inserts := pool.SpanCalls(resp.Span(), "INSERT items").Count(3)
		calls := []*dokime.StoreCall{inserts.At(0), inserts.At(1), inserts.At(2)}
		dupErr, _ := errors.AsType[*pgconn.PgError](inserts.Calls().Err(2))
		if !calls[0].Injected || calls[1].Rows != 1 || dupErr == nil || dupErr.Code != "23505" ||
			calls[1].Tx != calls[2].Tx || calls[0].Tx == calls[1].Tx {
			t.Errorf("inserts = %+v, error of the third = %v", calls, inserts.Calls().Err(2))
		}
		if n := countItemsPool(t, s); n != 0 {
			t.Errorf("items has %d rows, want 0", n)
		}
	})
}

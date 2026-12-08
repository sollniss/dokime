package parity_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/x/pgxstore"
)

// pgxRun is what a pgx scenario gets. For arm, see [sqlRun].
type pgxRun struct {
	pool *pgxpool.Pool
	arm  func()
}

// countPgx records the number of rows in the table of the scenarios.
func (o *observation) countPgx(ctx context.Context, pool *pgxpool.Pool) {
	var n int
	err := pool.QueryRow(ctx, "SELECT count(*) FROM parity_items").Scan(&n)
	o.add("rows", n)
	o.sqlStep("count", err)
}

// beginPgx begins a transaction or stops the test.
//
//nolint:revive // t first, as in the other helpers.
func beginPgx(t *testing.T, ctx context.Context, pool *pgxpool.Pool) pgx.Tx {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return tx
}

const pgSleep = "SELECT pg_sleep(2)"

var pgxScenarios = []struct { //nolint:gochecknoglobals // A table of scenarios for 1 test.
	name  string
	known divergence
	run   func(t *testing.T, r pgxRun) observation
}{
	{name: "statement canceled by its context", run: func(t *testing.T, r pgxRun) observation {
		var o observation
		ctx, cancel := shortContext(t)
		defer cancel()
		_, err := r.pool.Exec(ctx, pgSleep)
		o.sqlStep("slow statement", err)
		_, err = r.pool.Exec(t.Context(), insertItem)
		o.sqlStep("next statement", err)
		o.countPgx(t.Context(), r.pool)
		return o
	}},
	{name: "statement in a transaction canceled by its context", run: func(t *testing.T, r pgxRun) observation {
		var o observation
		tx := beginPgx(t, t.Context(), r.pool)
		_, err := tx.Exec(t.Context(), insertItem)
		o.sqlStep("insert", err)
		ctx, cancel := shortContext(t)
		defer cancel()
		_, err = tx.Exec(ctx, pgSleep)
		o.sqlStep("slow statement", err)
		_, err = tx.Exec(t.Context(), insertItem)
		o.sqlStep("statement after the cancel", err)
		o.sqlStep("commit", tx.Commit(t.Context()))
		_, err = r.pool.Exec(t.Context(), insertItem)
		o.sqlStep("next statement", err)
		o.countPgx(t.Context(), r.pool)
		return o
	}},
	{name: "commit after a failed statement", run: func(t *testing.T, r pgxRun) observation {
		var o observation
		tx := beginPgx(t, t.Context(), r.pool)
		_, err := tx.Exec(t.Context(), insertItem)
		o.sqlStep("insert", err)
		_, err = tx.Exec(t.Context(), "SELECT 1/0")
		o.sqlStep("failed statement", err)
		o.sqlStep("commit", tx.Commit(t.Context()))
		o.countPgx(t.Context(), r.pool)
		return o
	}},
	{name: "lost connection in a transaction", run: func(t *testing.T, r pgxRun) observation {
		var o observation
		tx := beginPgx(t, t.Context(), r.pool)
		_, err := tx.Exec(t.Context(), insertItem)
		o.sqlStep("insert", err)
		r.arm()
		// The error of the loss itself differs between a kill and an
		// injected fault, so only its presence counts.
		_, err = tx.Exec(t.Context(), "SELECT pg_terminate_backend(pg_backend_pid())")
		o.add("loss fails", err != nil)
		_, err = tx.Exec(t.Context(), insertItem)
		o.sqlStep("statement after the loss", err)
		o.sqlStep("commit", tx.Commit(t.Context()))
		_, err = r.pool.Exec(t.Context(), insertItem)
		o.sqlStep("next statement", err)
		o.countPgx(t.Context(), r.pool)
		return o
	}},
	{name: "pool statement after a lost connection", run: func(t *testing.T, r pgxRun) observation {
		var o observation
		tx := beginPgx(t, t.Context(), r.pool)
		_, err := tx.Exec(t.Context(), insertItem)
		o.sqlStep("insert", err)
		r.arm()
		_, err = tx.Exec(t.Context(), "SELECT pg_terminate_backend(pg_backend_pid())")
		o.add("loss fails", err != nil)
		// The application still holds the lost transaction while the pool
		// runs statements on other connections.
		o.countPgx(t.Context(), r.pool)
		_, err = r.pool.Exec(t.Context(), insertItem)
		o.sqlStep("pool statement", err)
		tx2, err := r.pool.Begin(t.Context())
		o.sqlStep("begin", err)
		if err == nil {
			_, err = tx2.Exec(t.Context(), insertItem)
			o.sqlStep("insert in the new transaction", err)
			o.sqlStep("commit", tx2.Commit(t.Context()))
		}
		o.add("rollback fails", tx.Rollback(t.Context()) != nil)
		o.countPgx(t.Context(), r.pool)
		return o
	}},
}

func TestPgx(t *testing.T) {
	dsn := postgresContainer.dsn(t)
	createItems(t, "pgx", dsn)
	for _, sc := range pgxScenarios {
		t.Run(sc.name, func(t *testing.T) {
			want := runRealPgx(t, dsn, sc.run)
			var got observation
			httpenv.Run(t, nil, func(s *httpenv.Session) {
				store := s.Store[*pgxpool.Pool]()
				armed := false
				arm := func() {
					armed = true
					store.On("SELECT").Times(1).Fail(dokime.FaultConnLost)
				}
				got = sc.run(t, pgxRun{pool: pgxstore.Pool(s), arm: arm})
				if armed && !store.Calls("SELECT").At(0).Injected {
					t.Error("the rule did not fail the kill")
				}
			}, pgxstore.WithMigrator(dsn, pgxstore.SQLMigrator("CREATE TABLE parity_items (n int)")))
			compare(t, want, got, sc.known)
		})
	}
}

// runRealPgx runs a scenario on a pool without dokime. The table is empty
// before and after the run.
func runRealPgx(t *testing.T, dsn string, run func(*testing.T, pgxRun) observation) observation {
	t.Helper()
	pool, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	reset := func() {
		if _, execErr := pool.Exec(t.Context(), "DELETE FROM parity_items"); execErr != nil {
			t.Fatal(execErr)
		}
	}
	reset()
	defer reset()
	return run(t, pgxRun{pool: pool, arm: func() {}})
}

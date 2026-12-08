package integration_test

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/x/pgxstore"
)

// The tests in this file apply store rules on a template store. The database
// of the test is real, so a fault must have the effect of a real error.

func sqlState(err error) string {
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok {
		return pgErr.Code
	}
	return ""
}

const insertItemSQL = `INSERT INTO items (name) VALUES ('x')`

func TestPgxTemplateRule_FailsStatementOutsideTransaction(t *testing.T) {
	t.Parallel()
	newTemplateEnv(t).Run(t, func(s *httpenv.Session) {
		ctx := s.Context()
		pool := pgxstore.Pool(s)
		db := s.Store[*pgxpool.Pool]()
		db.On("INSERT items").Times(1).Fail(dokime.FaultConflict)

		_, err := pool.Exec(ctx, insertItemSQL)
		if sqlState(err) != "40001" {
			t.Fatalf("first INSERT: got %v, want SQLSTATE 40001", err)
		}
		if c := db.Calls("INSERT items").Count(1).Last(); c.Fault != dokime.FaultConflict || !c.Injected {
			t.Errorf("recorded call: fault %q, injected %v", c.Fault, c.Injected)
		}
		if got := countItemsPool(t, s); got != 0 {
			t.Fatalf("the statement must not run, got %d rows", got)
		}
		// The rule applied 1 time. The connection still works.
		if _, err = pool.Exec(ctx, insertItemSQL); err != nil {
			t.Fatalf("second INSERT: %v", err)
		}
		if got := countItemsPool(t, s); got != 1 {
			t.Fatalf("expected 1 row, got %d", got)
		}
	})
}

func TestPgxTemplateRule_FaultAbortsTransaction(t *testing.T) {
	// As with a real error, the server rejects the later statements. The
	// COMMIT rolls back.
	t.Parallel()
	newTemplateEnv(t).Run(t, func(s *httpenv.Session) {
		ctx := s.Context()
		pool := pgxstore.Pool(s)
		s.Store[*pgxpool.Pool]().On("UPDATE items").Fail(dokime.FaultDeadlock)

		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(ctx, insertItemSQL); err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(ctx, `UPDATE items SET name = 'y'`); sqlState(err) != "40P01" {
			t.Fatalf("UPDATE: got %v, want SQLSTATE 40P01", err)
		}
		if _, err = tx.Exec(ctx, "SELECT 1"); sqlState(err) != "25P02" {
			t.Fatalf("statement after the fault: got %v, want SQLSTATE 25P02", err)
		}
		if err = tx.Commit(ctx); !errors.Is(err, pgx.ErrTxCommitRollback) {
			t.Fatalf("Commit: got %v, want ErrTxCommitRollback", err)
		}
		if got := countItemsPool(t, s); got != 0 {
			t.Fatalf("the transaction must roll back, got %d rows", got)
		}
	})
}

func TestPgxTemplateRule_FailsCommit(t *testing.T) {
	// A failed COMMIT ends the transaction, as on the server.
	t.Parallel()
	newTemplateEnv(t).Run(t, func(s *httpenv.Session) {
		ctx := s.Context()
		pool := pgxstore.Pool(s)
		s.Store[*pgxpool.Pool]().On("COMMIT").Times(1).Fail(dokime.FaultConflict)

		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(ctx, insertItemSQL); err != nil {
			t.Fatal(err)
		}
		if err = tx.Commit(ctx); sqlState(err) != "40001" {
			t.Fatalf("Commit: got %v, want SQLSTATE 40001", err)
		}
		if got := countItemsPool(t, s); got != 0 {
			t.Fatalf("the failed COMMIT must roll back, got %d rows", got)
		}
	})
}

func TestPgxTemplateRule_AfterEffect(t *testing.T) {
	t.Parallel()
	newTemplateEnv(t).Run(t, func(s *httpenv.Session) {
		ctx := s.Context()
		pool := pgxstore.Pool(s)
		db := s.Store[*pgxpool.Pool]()

		// Outside a transaction, the row stays.
		db.On("INSERT items").Times(1).AfterEffect().Fail(dokime.FaultTimeout)
		if _, err := pool.Exec(ctx, insertItemSQL); err == nil {
			t.Fatal("expected the fault after the effect")
		}
		if got := countItemsPool(t, s); got != 1 {
			t.Fatalf("the statement must run, got %d rows", got)
		}

		// In a transaction, the error aborts the transaction.
		db.On("UPDATE items").Times(1).AfterEffect().Fail(dokime.FaultConflict)
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(ctx, `UPDATE items SET name = 'y'`); sqlState(err) != "40001" {
			t.Fatalf("UPDATE: got %v, want SQLSTATE 40001", err)
		}
		if _, err = tx.Exec(ctx, "SELECT 1"); sqlState(err) != "25P02" {
			t.Fatalf("statement after the fault: got %v, want SQLSTATE 25P02", err)
		}
		_ = tx.Rollback(ctx)

		// A COMMIT that fails after its effect keeps the rows.
		db.On("COMMIT").Times(1).AfterEffect().Fail(dokime.FaultConflict)
		if tx, err = pool.Begin(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(ctx, insertItemSQL); err != nil {
			t.Fatal(err)
		}
		if err = tx.Commit(ctx); sqlState(err) != "40001" {
			t.Fatalf("Commit: got %v, want SQLSTATE 40001", err)
		}
		if got := countItemsPool(t, s); got != 2 {
			t.Fatalf("expected 2 rows after the COMMIT, got %d", got)
		}

		// An error of the server stays the error of the statement.
		db.On("INSERT missing_table").AfterEffect().Fail(dokime.FaultConflict)
		if _, err = pool.Exec(ctx, `INSERT INTO missing_table VALUES (1)`); sqlState(err) != "42P01" {
			t.Fatalf("got %v, want the error of the server", err)
		}
	})
}

func TestPgxTemplateRule_ReturnsOtherActions(t *testing.T) {
	t.Parallel()
	newTemplateEnv(t).Run(t, func(s *httpenv.Session) {
		ctx := s.Context()
		pool := pgxstore.Pool(s)
		db := s.Store[*pgxpool.Pool]()

		db.On("INSERT items").Times(1).FailDuplicate("items_name_key")
		_, err := pool.Exec(ctx, insertItemSQL)
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.ConstraintName != "items_name_key" {
			t.Fatalf("FailDuplicate: got %v", err)
		}

		db.On("SELECT").Times(1).Delay(30 * time.Millisecond)
		start := time.Now()
		if _, err = pool.Exec(ctx, "SELECT 1"); err != nil {
			t.Fatal(err)
		}
		if d := time.Since(start); d < 30*time.Millisecond {
			t.Fatalf("Delay: the statement took %v", d)
		}

		db.On("DELETE items").Times(1).Fail(dokime.FaultConnLost)
		_, err = pool.Exec(ctx, `DELETE FROM items`)
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("FaultConnLost: got %v", err)
		}
		// The pool opens a new connection.
		if _, err = pool.Exec(ctx, `DELETE FROM items`); err != nil {
			t.Fatalf("statement after the lost connection: %v", err)
		}
	})
}

func TestPgxTemplateRule_AppliesToCachedStatement(t *testing.T) {
	// With a statement cache, pgx prepares the statement in its own request.
	// The fault applies to the statement, not to the Prepare.
	t.Parallel()
	newTemplateEnv(t).Run(t, func(s *httpenv.Session) {
		ctx := s.Context()
		pool := pgxstore.Pool(s)
		s.Store[*pgxpool.Pool]().On("SELECT").Times(1).Fail(dokime.FaultConflict)

		var n int
		err := pool.QueryRow(ctx, "SELECT 7", pgx.QueryExecModeCacheStatement).Scan(&n)
		if sqlState(err) != "40001" {
			t.Fatalf("first query: got %v, want SQLSTATE 40001", err)
		}
		if err = pool.QueryRow(ctx, "SELECT 7", pgx.QueryExecModeCacheStatement).Scan(&n); err != nil || n != 7 {
			t.Fatalf("second query: %d, %v", n, err)
		}
	})
}

func TestPgxTemplateRule_SubTestRuleEndsWithSubTest(t *testing.T) {
	t.Parallel()
	newTemplateEnv(t).Run(t, func(s *httpenv.Session) {
		s.Run("sub", func(t *testing.T, c *httpenv.Session) {
			c.Store[*pgxpool.Pool]().On("INSERT items").Fail(dokime.FaultConflict)
			_, err := pgxstore.Pool(c).Exec(c.Context(), insertItemSQL)
			if sqlState(err) != "40001" {
				t.Fatalf("INSERT in the sub-test: got %v, want SQLSTATE 40001", err)
			}
		})
		if _, err := pgxstore.Pool(s).Exec(s.Context(), insertItemSQL); err != nil {
			t.Fatalf("INSERT after the sub-test: %v", err)
		}
	})
}

func TestPgxTemplate_NotificationsReachConnection(t *testing.T) {
	// The wrapper of the stream must not change a connection without a fault.
	t.Parallel()
	newTemplateEnv(t).Run(t, func(s *httpenv.Session) {
		ctx, cancel := context.WithTimeout(s.Context(), 5*time.Second)
		defer cancel()
		pool := pgxstore.Pool(s)

		conn, err := pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Release()
		if _, err = conn.Exec(ctx, "LISTEN dokime_events"); err != nil {
			t.Fatal(err)
		}
		if _, err = pool.Exec(ctx, "NOTIFY dokime_events, 'hello'"); err != nil {
			t.Fatal(err)
		}
		n, err := conn.Conn().WaitForNotification(ctx)
		if err != nil || n.Payload != "hello" {
			t.Fatalf("notification: %+v, %v", n, err)
		}
	})
}

func TestPgxTemplate_PipelineRuns(t *testing.T) {
	// A pipeline sends the next request before the result of the last.
	t.Parallel()
	newTemplateEnv(t).Run(t, func(s *httpenv.Session) {
		ctx, cancel := context.WithTimeout(s.Context(), 5*time.Second)
		defer cancel()
		conn, err := pgxstore.Pool(s).Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Release()
		p := conn.Conn().PgConn().StartPipeline(ctx)
		p.SendQueryParams("SELECT 1", nil, nil, nil, nil)
		p.SendQueryParams("SELECT 2", nil, nil, nil, nil)
		if err = p.Sync(); err != nil {
			t.Fatal(err)
		}
		if got := pipelineResults(t, p); got != 2 {
			t.Fatalf("expected 2 results of the pipeline, got %d", got)
		}
		if err = p.Close(); err != nil {
			t.Fatal(err)
		}
	})
}

// pipelineResults reads the results of the pipeline up to the Sync message.
func pipelineResults(t *testing.T, p *pgconn.Pipeline) int {
	t.Helper()
	results := 0
	for {
		r, err := p.GetResults()
		if err != nil {
			t.Fatal(err)
		}
		if _, done := r.(*pgconn.PipelineSync); done {
			return results
		}
		if rr, ok := r.(*pgconn.ResultReader); ok {
			if _, err = rr.Close(); err != nil {
				t.Fatal(err)
			}
			results++
		}
	}
}

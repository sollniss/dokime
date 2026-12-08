package parity_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgtype"
	_ "github.com/jackc/pgx/v5/stdlib"
	_ "github.com/lib/pq"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/sqlstore"
	"github.com/sollniss/dokime/x/mysqlstore"
	"github.com/sollniss/dokime/x/pgxstore"
	"github.com/sollniss/dokime/x/pqstore"
)

// sqlBackend is a database and a database/sql driver for the scenarios.
type sqlBackend struct {
	name   string
	driver string
	db     *container
	// dialect is the dialect of dokime for the driver.
	dialect dokime.StoreDialect
	// sleep runs longer than the timeouts of the scenarios.
	sleep string
	// fail fails on the database.
	fail string
	// insertArg inserts the value of its parameter.
	insertArg string
	// params are the parameters that the backend adds to the DSN.
	params string
	// createEffect creates what effect changes. effect has a side effect that
	// a rollback does not undo, and it takes 1 parameter. effects returns the
	// number of side effects so far.
	createEffect, effect, effects string
	// kill ends the connection of the transaction on the server.
	kill func(ctx context.Context, tx sqlConn) error
	// killPattern is the pattern of a store rule that matches the statement
	// of kill.
	killPattern string
}

//nolint:gochecknoglobals // A table for 1 test.
var sqlBackends = []sqlBackend{
	{
		name: "postgres/pq", driver: "postgres", db: postgresContainer, dialect: pqstore.Dialect(),
		sleep: "SELECT pg_sleep(2)", fail: "SELECT 1/0", insertArg: "INSERT INTO parity_items VALUES ($1)",
		createEffect: postgresCreateEffect, effect: postgresEffect, effects: postgresEffects,
		kill: killPostgres, killPattern: "SELECT",
	},
	{
		name: "postgres/pq binary_parameters", driver: "postgres", db: postgresContainer, dialect: pqstore.Dialect(),
		params: "binary_parameters=yes", sleep: "SELECT pg_sleep(2)", fail: "SELECT 1/0",
		insertArg:    "INSERT INTO parity_items VALUES ($1)",
		createEffect: postgresCreateEffect, effect: postgresEffect, effects: postgresEffects,
		kill: killPostgres, killPattern: "SELECT",
	},
	{
		name: "postgres/pgx", driver: "pgx", db: postgresContainer, dialect: pgxstore.Dialect(),
		sleep: "SELECT pg_sleep(2)", fail: "SELECT 1/0", insertArg: "INSERT INTO parity_items VALUES ($1)",
		createEffect: postgresCreateEffect, effect: postgresEffect, effects: postgresEffects,
		kill: killPostgres, killPattern: "SELECT",
	},
	{
		name: "mysql", driver: "mysql", db: mysqlContainer, dialect: mysqlstore.Dialect(),
		sleep: "SELECT SLEEP(2)", fail: "SELECT * FROM no_such_table",
		insertArg:    "INSERT INTO parity_items VALUES (?)",
		createEffect: "CREATE TABLE IF NOT EXISTS parity_effects (n int) ENGINE=MyISAM",
		effect:       "INSERT INTO parity_effects VALUES (?)", effects: "SELECT count(*) FROM parity_effects",
		kill: killMySQL, killPattern: "KILL",
	},
}

// The side effect of the Postgres backends: a sequence, which a rollback does
// not reset.
const (
	postgresCreateEffect = "CREATE SEQUENCE IF NOT EXISTS parity_effects"
	postgresEffect       = "SELECT nextval('parity_effects') + $1"
	postgresEffects      = "SELECT CASE WHEN is_called THEN last_value ELSE 0 END FROM parity_effects"
)

// sqlConn is a connection of a scenario: a [*sql.Tx] or a [*sql.Conn].
type sqlConn interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func killPostgres(ctx context.Context, tx sqlConn) error {
	_, err := tx.ExecContext(ctx, "SELECT pg_terminate_backend(pg_backend_pid())")
	return err
}

func killMySQL(ctx context.Context, tx sqlConn) error {
	var id int64
	if err := tx.QueryRowContext(ctx, "SELECT CONNECTION_ID()").Scan(&id); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, fmt.Sprintf("KILL %d", id))
	return err
}

// sqlRun is what a scenario gets: the database and the backend. arm prepares
// the loss of the connection by the next kill. On the real database, the kill
// itself ends the connection. On dokime, arm adds a store rule that fails the
// kill with dokime.FaultConnLost, because a real kill would end the
// transaction of the test.
type sqlRun struct {
	db      *sql.DB
	backend sqlBackend
	arm     func()
}

// effects returns the number of side effects of the backend so far.
func (r sqlRun) effects(t *testing.T) int64 {
	t.Helper()
	var n int64
	if err := r.db.QueryRowContext(t.Context(), r.backend.effects).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// count records the number of rows in the table of the scenarios.
func (o *observation) count(ctx context.Context, db *sql.DB) {
	var n int
	err := db.QueryRowContext(ctx, "SELECT count(*) FROM parity_items").Scan(&n)
	o.add("rows", n)
	o.sqlStep("count", err)
}

// shortContext returns a context that ends before the sleep statement.
func shortContext(t *testing.T) (context.Context, context.CancelFunc) {
	t.Helper()
	return context.WithTimeout(t.Context(), 200*time.Millisecond)
}

const insertItem = "INSERT INTO parity_items VALUES (1)"

var sqlScenarios = []struct { //nolint:gochecknoglobals // A table of scenarios for 1 test.
	name string
	// known returns the known divergence for the backend. nil means no known
	// divergence.
	known func(b sqlBackend) divergence
	// knownBegin is known for sqlstore.Begin, which has no dialect.
	knownBegin func(b sqlBackend) divergence
	// needsRules is true for a scenario that needs store rules, which
	// sqlstore.Begin does not have.
	needsRules bool
	// routed is true for a scenario that also runs on a database of
	// sqlstore.RegisterDriver.
	routed bool
	run    func(t *testing.T, r sqlRun) observation
}{
	{name: "statement canceled by its context", run: func(t *testing.T, r sqlRun) observation {
		var o observation
		ctx, cancel := shortContext(t)
		defer cancel()
		_, err := r.db.ExecContext(ctx, r.backend.sleep)
		o.sqlStep("slow statement", err)
		_, err = r.db.ExecContext(t.Context(), insertItem)
		o.sqlStep("next statement", err)
		o.count(t.Context(), r.db)
		return o
	}},
	{name: "transaction canceled by its context", run: func(t *testing.T, r sqlRun) observation {
		var o observation
		ctx, cancel := shortContext(t)
		defer cancel()
		tx, err := r.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, err = tx.ExecContext(ctx, insertItem)
		o.sqlStep("insert", err)
		_, err = tx.ExecContext(ctx, r.backend.sleep)
		o.sqlStep("slow statement", err)
		// After the end of the context, database/sql returns sql.ErrTxDone if its
		// rollback in the background already ended, and the error of the context
		// otherwise. So only the failure counts.
		o.add("commit fails", tx.Commit() != nil)
		_, err = r.db.ExecContext(t.Context(), insertItem)
		o.sqlStep("next statement", err)
		o.count(t.Context(), r.db)
		return o
	}},
	{name: "failed prepare", run: func(t *testing.T, r sqlRun) observation {
		var o observation
		stmt, err := r.db.PrepareContext(t.Context(), "SELECT nosuchcolumn FROM parity_items")
		o.sqlStep("prepare", err)
		if stmt != nil {
			_ = stmt.Close()
		}
		_, err = r.db.ExecContext(t.Context(), insertItem)
		o.sqlStep("next statement", err)
		o.count(t.Context(), r.db)
		return o
	}},
	{name: "failed prepare in a transaction", run: func(t *testing.T, r sqlRun) observation {
		var o observation
		tx, err := r.db.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		_, err = tx.PrepareContext(t.Context(), "SELECT nosuchcolumn FROM parity_items")
		o.sqlStep("prepare", err)
		_, err = tx.ExecContext(t.Context(), insertItem)
		o.sqlStep("insert", err)
		o.sqlStep("rollback", tx.Rollback())
		o.count(t.Context(), r.db)
		return o
	}},
	{name: "failed statement", run: func(t *testing.T, r sqlRun) observation {
		var o observation
		_, err := r.db.ExecContext(t.Context(), r.backend.fail)
		o.sqlStep("failed statement", err)
		_, err = r.db.ExecContext(t.Context(), insertItem)
		o.sqlStep("next statement", err)
		o.count(t.Context(), r.db)
		return o
	}},
	{
		name: "commit after a failed statement",
		knownBegin: func(b sqlBackend) divergence {
			if b.db != postgresContainer {
				return divergence{}
			}
			return divergence{
				reason: "without a dialect, the commit returns the error of Postgres, not the error of the driver",
				steps:  []string{"commit"},
			}
		},
		run: func(t *testing.T, r sqlRun) observation {
			var o observation
			tx, err := r.db.BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			_, err = tx.ExecContext(t.Context(), insertItem)
			o.sqlStep("insert", err)
			_, err = tx.ExecContext(t.Context(), r.backend.fail)
			o.sqlStep("failed statement", err)
			o.commitStep(tx.Commit())
			o.count(t.Context(), r.db)
			return o
		},
	},
	{
		name:       "lost connection in a transaction",
		needsRules: true,
		routed:     true,
		known:      pgxCommitOnClosedConn,
		run: func(t *testing.T, r sqlRun) observation {
			var o observation
			// 1 connection, so the next statement gets the connection of
			// the transaction back if the pool keeps it.
			r.db.SetMaxOpenConns(1)
			tx, err := r.db.BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			_, err = tx.ExecContext(t.Context(), insertItem)
			o.sqlStep("insert", err)
			r.arm()
			// The error of the loss itself differs between a kill and an
			// injected fault, so only its presence counts.
			o.add("loss fails", r.backend.kill(t.Context(), tx) != nil)
			_, err = tx.ExecContext(t.Context(), insertItem)
			o.sqlStep("statement after the loss", err)
			o.commitStep(tx.Commit())
			_, err = r.db.ExecContext(t.Context(), insertItem)
			o.sqlStep("next statement", err)
			o.count(t.Context(), r.db)
			return o
		},
	},
	{
		name:       "statement in a transaction canceled by its context",
		known:      pgxCommitOnClosedConn,
		knownBegin: pgxCommitOnClosedConn,
		run: func(t *testing.T, r sqlRun) observation {
			var o observation
			// The transaction keeps its context. Each driver closes its
			// connection for the statement, so the transaction is lost.
			tx, err := r.db.BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			_, err = tx.ExecContext(t.Context(), insertItem)
			o.sqlStep("insert", err)
			ctx, cancel := shortContext(t)
			defer cancel()
			_, err = tx.ExecContext(ctx, r.backend.sleep)
			o.sqlStep("slow statement", err)
			_, err = tx.ExecContext(t.Context(), insertItem)
			o.sqlStep("statement after the cancel", err)
			o.commitStep(tx.Commit())
			_, err = r.db.ExecContext(t.Context(), insertItem)
			o.sqlStep("next statement", err)
			o.count(t.Context(), r.db)
			return o
		},
	},
	{
		name:       "statement canceled during argument conversion",
		routed:     true,
		known:      valuerCancel([]string{"side effects"}, []string{"canceled statement", "side effects"}),
		knownBegin: valuerCancel([]string{"side effects"}, []string{"canceled statement", "side effects"}),
		run: func(t *testing.T, r sqlRun) observation {
			var o observation
			before := r.effects(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			_, err := r.db.ExecContext(ctx, r.backend.effect, cancelingValuer{cancel: cancel})
			o.sqlStep("canceled statement", err)
			o.add("side effects", r.effects(t)-before)
			return o
		},
	},
	{name: "argument that fails its first conversion", routed: true, run: func(t *testing.T, r sqlRun) observation {
		var o observation
		v := &flakyValuer{}
		_, err := r.db.ExecContext(t.Context(), r.backend.insertArg, v)
		o.sqlStep("insert", err)
		o.add("conversions", v.calls)
		o.count(t.Context(), r.db)
		return o
	}},
	{name: "argument with a pgx codec and a Valuer", routed: true, run: func(t *testing.T, r sqlRun) observation {
		var o observation
		_, err := r.db.ExecContext(t.Context(), r.backend.insertArg, codecValuer{})
		o.sqlStep("insert", err)
		var sum int64
		err = r.db.QueryRowContext(t.Context(), "SELECT coalesce(sum(n), 0) FROM parity_items").Scan(&sum)
		o.add("sum", sum)
		o.sqlStep("sum", err)
		return o
	}},
	{name: "argument whose Valuer returns an int", routed: true, run: func(t *testing.T, r sqlRun) observation {
		var o observation
		_, err := r.db.ExecContext(t.Context(), r.backend.insertArg, intValuer{})
		o.sqlStep("insert", err)
		o.count(t.Context(), r.db)
		return o
	}},
	{
		name:       "argument that fails its second conversion",
		routed:     true,
		known:      mysqlPrepareConversion,
		knownBegin: mysqlPrepareConversion,
		run: func(t *testing.T, r sqlRun) observation {
			var o observation
			v := &flakyValuer{failOn: 2}
			_, err := r.db.ExecContext(t.Context(), r.backend.insertArg, v)
			o.sqlStep("insert", err)
			o.add("conversions", v.calls)
			o.count(t.Context(), r.db)
			return o
		},
	},
	{name: "argument with a binary encoding and a Valuer", routed: true, run: func(t *testing.T, r sqlRun) observation {
		var o observation
		_, err := r.db.ExecContext(t.Context(), r.backend.insertArg, binaryValuer{})
		o.sqlStep("insert", err)
		var sum int64
		err = r.db.QueryRowContext(t.Context(), "SELECT coalesce(sum(n), 0) FROM parity_items").Scan(&sum)
		o.add("sum", sum)
		o.sqlStep("sum", err)
		return o
	}},
	{
		name:       "argument whose Valuer queries the database",
		routed:     true,
		known:      pgxNestedStatement,
		knownBegin: pgxNestedStatement,
		run: func(t *testing.T, r sqlRun) observation {
			var o observation
			v := &queryingValuer{db: r.db}
			done := make(chan error, 1)
			go func() {
				_, err := r.db.ExecContext(t.Context(), r.backend.insertArg, v)
				done <- err
			}()
			select {
			case err := <-done:
				o.sqlStep("insert", err)
			case <-time.After(10 * time.Second):
				t.Fatal("the statement waits forever")
			}
			o.sqlStep("query of the Valuer", v.err)
			o.count(t.Context(), r.db)
			return o
		},
	},
	{
		name:       "prepared statement in a transaction canceled after a savepoint",
		routed:     true,
		known:      pgxCommitOnClosedConn,
		knownBegin: pgxCommitOnClosedConn,
		run: func(t *testing.T, r sqlRun) observation {
			var o observation
			tx, err := r.db.BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			_, err = tx.ExecContext(t.Context(), insertItem)
			o.sqlStep("insert", err)
			_, err = tx.ExecContext(t.Context(), "SAVEPOINT sp")
			o.sqlStep("savepoint", err)
			stmt, err := tx.PrepareContext(t.Context(), r.backend.sleep)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := shortContext(t)
			defer cancel()
			_, err = stmt.ExecContext(ctx)
			o.sqlStep("slow statement", err)
			_ = stmt.Close()
			_, err = tx.ExecContext(t.Context(), "ROLLBACK TO SAVEPOINT sp")
			o.sqlStep("rollback to the savepoint", err)
			o.commitStep(tx.Commit())
			o.count(t.Context(), r.db)
			return o
		},
	},
	{
		name:       "statement in a transaction canceled during argument conversion",
		known:      valuerCancel(pgxTxValuerCancel, []string{"canceled statement", "side effects"}),
		knownBegin: valuerCancel(pgxTxValuerCancel, []string{"canceled statement", "side effects"}),
		run: func(t *testing.T, r sqlRun) observation {
			var o observation
			before := r.effects(t)
			tx, err := r.db.BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			_, err = tx.ExecContext(ctx, r.backend.effect, cancelingValuer{cancel: cancel})
			o.sqlStep("canceled statement", err)
			_, err = tx.ExecContext(t.Context(), insertItem)
			o.sqlStep("statement after the cancel", err)
			o.sqlStep("commit", tx.Commit())
			o.count(t.Context(), r.db)
			o.add("side effects", r.effects(t)-before)
			return o
		},
	},
	{
		name:       "pool statement after a lost connection",
		needsRules: true,
		run: func(t *testing.T, r sqlRun) observation {
			var o observation
			tx, err := r.db.BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			_, err = tx.ExecContext(t.Context(), insertItem)
			o.sqlStep("insert", err)
			r.arm()
			o.add("loss fails", r.backend.kill(t.Context(), tx) != nil)
			// The application still holds the lost transaction while the
			// pool runs statements on other connections.
			o.count(t.Context(), r.db)
			_, err = r.db.ExecContext(t.Context(), insertItem)
			o.sqlStep("pool statement", err)
			tx2, err := r.db.BeginTx(t.Context(), nil)
			o.sqlStep("begin", err)
			if err == nil {
				_, err = tx2.ExecContext(t.Context(), insertItem)
				o.sqlStep("insert in the new transaction", err)
				o.sqlStep("commit", tx2.Commit())
			}
			o.add("rollback fails", tx.Rollback() != nil)
			o.count(t.Context(), r.db)
			return o
		},
	},
	{
		name:       "raw transaction closed after a canceled argument conversion",
		known:      valuerCancel(rawValuerCancel, rawValuerCancel),
		knownBegin: valuerCancel(rawValuerCancel, rawValuerCancel),
		run: func(t *testing.T, r sqlRun) observation {
			var o observation
			// 1 connection, so the count gets the connection of the raw
			// transaction back if the pool keeps it.
			r.db.SetMaxOpenConns(1)
			before := r.effects(t)
			conn, err := r.db.Conn(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			_, err = conn.ExecContext(t.Context(), "BEGIN")
			o.sqlStep("begin", err)
			_, err = conn.ExecContext(t.Context(), insertItem)
			o.sqlStep("insert", err)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			_, err = conn.ExecContext(ctx, r.backend.effect, cancelingValuer{cancel: cancel})
			o.sqlStep("canceled statement", err)
			o.add("close fails", conn.Close() != nil)
			o.count(t.Context(), r.db)
			o.add("side effects", r.effects(t)-before)
			return o
		},
	},
	{
		name:       "lost connection in a raw transaction",
		needsRules: true,
		run: func(t *testing.T, r sqlRun) observation {
			var o observation
			// 1 connection, so the next statement gets the connection of
			// the raw transaction back if the pool keeps it.
			r.db.SetMaxOpenConns(1)
			conn, err := r.db.Conn(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			_, err = conn.ExecContext(t.Context(), "BEGIN")
			o.sqlStep("begin", err)
			_, err = conn.ExecContext(t.Context(), insertItem)
			o.sqlStep("insert", err)
			r.arm()
			o.add("loss fails", r.backend.kill(t.Context(), conn) != nil)
			_, err = conn.ExecContext(t.Context(), "ROLLBACK")
			o.add("rollback fails", err != nil)
			o.sqlStep("close", conn.Close())
			_, err = r.db.ExecContext(t.Context(), insertItem)
			o.sqlStep("next statement", err)
			o.count(t.Context(), r.db)
			return o
		},
	},
}

// commitStep records the error of a commit in 2 steps: "commit fails" and the
// kind of the error. A known difference of the step "commit" then lets only
// the kind of the error differ. Both sides must fail or both must succeed.
func (o *observation) commitStep(err error) {
	o.add("commit fails", err != nil)
	o.sqlStep("commit", err)
}

// pgxCommitOnClosedConn is the known divergence of a commit after pgx closed
// its connection. Use it with [observation.commitStep].
func pgxCommitOnClosedConn(b sqlBackend) divergence {
	if b.driver != "pgx" {
		return divergence{}
	}
	return divergence{
		reason: "pgx returns an unexported error type for a commit on a closed connection",
		steps:  []string{"commit"},
	}
}

// pqBinaryValuerCancel returns the known divergence of a context that a
// [driver.Valuer] ends, for the steps.
func pqBinaryValuerCancel(steps ...string) func(b sqlBackend) divergence {
	return func(b sqlBackend) divergence {
		if b.driver != "postgres" || b.params == "" {
			return divergence{}
		}
		return divergence{
			reason: "lib/pq with binary_parameters sends the statement in 1 write, before the goroutine " +
				"that watches the context marks the connection as bad, so the statement runs. " +
				"dokime follows the watch and does not send the statement",
			steps: steps,
		}
	}
}

// mysqlPrepareConversion is the known divergence of the second conversion of
// the arguments on MySQL.
func mysqlPrepareConversion(b sqlBackend) divergence {
	if b.driver != "mysql" {
		return divergence{}
	}
	return divergence{
		reason: "without interpolateParams, the MySQL driver makes database/sql prepare a statement " +
			"with arguments, and database/sql converts the arguments again for it. dokime converts them once",
		steps: []string{"insert", "conversions", "rows"},
	}
}

// pgxNestedStatement is the known divergence of a statement of a
// [driver.Valuer] on pgx.
func pgxNestedStatement(b sqlBackend) divergence {
	if b.driver != "pgx" {
		return divergence{}
	}
	return divergence{
		reason: "pgx converts the arguments while the statement holds its connection. The transaction " +
			"of the test has 1 connection, so a statement of a driver.Valuer waits until its context ends",
		steps: []string{"query of the Valuer"},
	}
}

// pgxValuerCancel returns the known divergence of a context that a
// [driver.Valuer] ends on pgx, for the steps.
func pgxValuerCancel(steps ...string) func(b sqlBackend) divergence {
	return func(b sqlBackend) divergence {
		if b.driver != "pgx" {
			return divergence{}
		}
		return divergence{
			reason: "pgx calls a driver.Valuer while it encodes the arguments and then checks the context, " +
				"so it does not send the statement. dokime sends it with a context that does not end, " +
				"cancels it on the server, and loses the transaction",
			steps: steps,
		}
	}
}

// The steps of the known divergences of a context that a [driver.Valuer]
// ends in a transaction.
//
//nolint:gochecknoglobals // Constant tables of steps.
var (
	pgxTxValuerCancel = []string{"canceled statement", "statement after the cancel", "commit", "rows", "side effects"}
	rawValuerCancel   = []string{"canceled statement", "close fails", "side effects"}
)

// valuerCancel returns the known divergences of a context that a
// [driver.Valuer] ends, with the steps of pgx and of lib/pq with
// binary_parameters.
func valuerCancel(pgxSteps, pqSteps []string) func(b sqlBackend) divergence {
	return func(b sqlBackend) divergence {
		if d := pgxValuerCancel(pgxSteps...)(b); d.reason != "" {
			return d
		}
		return pqBinaryValuerCancel(pqSteps...)(b)
	}
}

// cancelingValuer cancels the context of its statement when database/sql
// converts it, so the context ends before the statement reaches the
// database.
type cancelingValuer struct {
	cancel context.CancelFunc
}

func (v cancelingValuer) Value() (driver.Value, error) {
	v.cancel()
	return int64(1), nil
}

// flakyValuer fails its conversion with the number failOn, or the first one
// for 0. calls counts the conversions.
type flakyValuer struct {
	failOn int
	calls  int
}

func (v *flakyValuer) Value() (driver.Value, error) {
	v.calls++
	if v.calls == max(v.failOn, 1) {
		return nil, errors.New("the conversion fails")
	}
	return int64(1), nil
}

// intValuer returns an int, which is not a [driver.Value].
type intValuer struct{}

func (intValuer) Value() (driver.Value, error) { return 42, nil }

// binaryValuer has a binary encoding of lib/pq and a Valuer with another
// value. lib/pq with binary_parameters prefers the binary encoding.
type binaryValuer struct{}

func (binaryValuer) BinaryValue() ([]byte, error) { return []byte{0, 0, 0, 7}, nil }
func (binaryValuer) Value() (driver.Value, error) { return int64(8), nil }

// queryingValuer queries its database in its conversion, while the statement
// of the argument holds a connection. The query has a timeout, so it cannot
// wait forever.
type queryingValuer struct {
	db  *sql.DB
	err error
}

func (v *queryingValuer) Value() (driver.Value, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var n int64
	v.err = v.db.QueryRowContext(ctx, "SELECT 1").Scan(&n)
	return int64(1), nil
}

// codecValuer has an encoding of pgx and a Valuer with another value. pgx
// prefers its own encoding, database/sql uses the Valuer.
type codecValuer struct{}

func (codecValuer) Int64Value() (pgtype.Int8, error) { return pgtype.Int8{Int64: 7, Valid: true}, nil }
func (codecValuer) Value() (driver.Value, error)     { return int64(8), nil }

func TestSQL(t *testing.T) {
	for _, b := range sqlBackends {
		t.Run(b.name, func(t *testing.T) {
			dsn := b.db.dsn(t)
			if b.params != "" {
				dsn += "&" + b.params
			}
			createItems(t, b.driver, dsn, b.createEffect)
			for _, sc := range sqlScenarios {
				t.Run(sc.name, func(t *testing.T) {
					want := runReal(t, b, dsn, sc.run)
					var got observation
					t.Run("session", func(t *testing.T) {
						got = runDokime(t, b, dsn, sc.run)
					})
					compare(t, want, got, knownFor(sc.known, b))
					if sc.needsRules {
						return
					}
					t.Run("Begin", func(t *testing.T) {
						got = runBegin(t, b, dsn, sc.run)
					})
					compare(t, want, got, knownFor(sc.knownBegin, b))
				})
				if !sc.routed {
					continue
				}
				t.Run(sc.name+"/RegisterDriver", func(t *testing.T) {
					want := runReal(t, b, dsn, sc.run)
					var got observation
					t.Run("session", func(t *testing.T) {
						got = runRouted(t, b, dsn, sc.run)
					})
					compare(t, want, got, knownFor(sc.known, b))
				})
			}
		})
	}
}

// knownFor returns the known divergence of a scenario for the backend.
func knownFor(known func(sqlBackend) divergence, b sqlBackend) divergence {
	if known == nil {
		return divergence{}
	}
	return known(b)
}

// createItems creates the table of the scenarios and then runs the statements
// in more. A CREATE TABLE commits the transaction on MySQL, so the table
// exists before dokime runs.
func createItems(t *testing.T, driverName, dsn string, more ...string) {
	t.Helper()
	db := openSQL(t, driverName, dsn)
	defer db.Close()
	for _, query := range append([]string{"CREATE TABLE IF NOT EXISTS parity_items (n int)"}, more...) {
		if _, err := db.ExecContext(t.Context(), query); err != nil {
			t.Fatal(err)
		}
	}
}

// runReal runs a scenario on the database without dokime. The table is empty
// before and after the run.
func runReal(t *testing.T, b sqlBackend, dsn string, run func(*testing.T, sqlRun) observation) observation {
	t.Helper()
	db := openSQL(t, b.driver, dsn)
	defer db.Close()
	reset := func() {
		if _, err := db.ExecContext(t.Context(), "DELETE FROM parity_items"); err != nil {
			t.Fatal(err)
		}
	}
	reset()
	defer reset()
	return run(t, sqlRun{db: db, backend: b, arm: func() {}})
}

// runDokime runs a scenario on the [*sql.DB] of a session of the SQL store
// with the dialect of the driver.
func runDokime(t *testing.T, b sqlBackend, dsn string, run func(*testing.T, sqlRun) observation) observation {
	t.Helper()
	base := openSQL(t, b.driver, dsn)
	t.Cleanup(func() { _ = base.Close() })
	var o observation
	httpenv.Run(t, nil, func(s *httpenv.Session) {
		store := s.Store[*sql.DB]()
		armed := false
		arm := func() {
			armed = true
			store.On(b.killPattern).Times(1).Fail(dokime.FaultConnLost)
		}
		o = run(t, sqlRun{db: sqlstore.DB(s), backend: b, arm: arm})
		if armed && !store.Calls(b.killPattern).At(0).Injected {
			t.Error("the rule did not fail the kill")
		}
	}, sqlstore.WithDB(base, dokime.WithDialect(b.dialect)))
	return o
}

// routeDriver is the name of the driver of sqlstore.RegisterDriver.
const routeDriver = "parity-route"

// runRouted runs a scenario on a database of the driver of
// sqlstore.RegisterDriver, which sends its statements to the SQL store of the
// session.
func runRouted(t *testing.T, b sqlBackend, dsn string, run func(*testing.T, sqlRun) observation) observation {
	t.Helper()
	sqlstore.RegisterDriver(routeDriver)
	base := openSQL(t, b.driver, dsn)
	t.Cleanup(func() { _ = base.Close() })
	var o observation
	httpenv.Run(t, nil, func(s *httpenv.Session) {
		store := s.Store[*sql.DB]()
		db := openSQL(t, routeDriver, "")
		defer db.Close()
		armed := false
		arm := func() {
			armed = true
			store.On(b.killPattern).Times(1).Fail(dokime.FaultConnLost)
		}
		o = run(t, sqlRun{db: db, backend: b, arm: arm})
		if armed && !store.Calls(b.killPattern).At(0).Injected {
			t.Error("the rule did not fail the kill")
		}
	}, sqlstore.WithDB(base, dokime.WithDialect(b.dialect)))
	return o
}

// runBegin runs a scenario on the [*sql.DB] of sqlstore.Begin, without a
// dialect.
func runBegin(t *testing.T, b sqlBackend, dsn string, run func(*testing.T, sqlRun) observation) observation {
	t.Helper()
	base := openSQL(t, b.driver, dsn)
	t.Cleanup(func() { _ = base.Close() })
	return run(t, sqlRun{db: sqlstore.Begin(t, base), backend: b, arm: func() {}})
}

func openSQL(t *testing.T, driverName, dsn string) *sql.DB {
	t.Helper()
	db, err := sql.Open(driverName, dsn)
	if err != nil {
		t.Fatal(err)
	}
	return db
}

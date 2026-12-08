package txwrap

import (
	"context"
	"database/sql/driver"
)

// SavepointSQL provides the SQL statements that create, release, and roll back
// savepoints in a transaction.
type SavepointSQL interface {
	Create(id string) string
	Release(id string) string
	Rollback(id string) string
}

type defaultSavepoint struct{}

func (dsp *defaultSavepoint) Create(id string) string {
	return "SAVEPOINT " + id
}
func (dsp *defaultSavepoint) Release(id string) string {
	return "RELEASE SAVEPOINT " + id
}
func (dsp *defaultSavepoint) Rollback(id string) string {
	return "ROLLBACK TO SAVEPOINT " + id
}

// WrapOption is an option function for [WrapTx].
type WrapOption = func(*state) error

// The options of type [WrapOption].
func _() {
	_ = []WrapOption{
		SavepointOption(nil),
		StatementSavepoints(),
		ReportOverlap(nil),
		ReportIsolation(nil),
		Dialect(nil),
		ObserveStatements(nil),
		CancelStatements(nil, nil),
		CheckArguments(nil),
		PingConnection(nil),
	}
}

// SavepointOption sets the SQL statements for savepoints. If the driver has no
// savepoint support, give nil. Commit and Rollback of a transaction on the
// wrapped [sql.DB] then do nothing, so a rollback does not remove the changes
// of that transaction.
func SavepointOption(sp SavepointSQL) WrapOption {
	return func(c *state) error {
		c.savepoint = sp
		return nil
	}
}

// StatementSavepoints runs each statement outside a transaction of the code in
// a savepoint. If the statement fails, txwrap rolls back to the savepoint.
//
// Postgres aborts a transaction after an error. Without this option, an error
// outside a transaction of the code therefore aborts the wrapped transaction.
// With this option, each such statement needs 2 more round trips.
func StatementSavepoints() WrapOption {
	return func(c *state) error {
		c.stmtSavepoints = true
		return nil
	}
}

// ObserveStatements calls fn after each statement of the code that ran on the
// wrapped transaction, with the error of the database. An error of an
// [Interceptor] without a run does not reach fn. txwrap holds its lock during
// the call, so fn must return fast.
func ObserveStatements(fn func(query string, err error)) WrapOption {
	return func(c *state) error {
		c.observe = fn
		return nil
	}
}

// CancelStatements makes a statement of the code end when its context ends,
// as with the driver of the application, while the connection of the wrapped
// transaction stays open. A driver closes its connection or sends a cancel
// request when the context ends. On the wrapped transaction, that ends the
// transaction of the test.
//
// With this option, the statement runs with a context that does not end. When
// the context of the code ends, txwrap calls cancel, which stops the running
// statement from another connection, for example with pg_cancel_backend. The
// statement then gets the error of the database, and react gives the reaction
// of the driver of the code.
func CancelStatements(cancel func(ctx context.Context) error, react func(CancelEvent) CancelOutcome) WrapOption {
	return func(c *state) error {
		c.cancel, c.react = cancel, react
		return nil
	}
}

// CancelEvent is the end of the context of 1 statement of the code.
type CancelEvent struct {
	// CtxErr is the error of the context.
	CtxErr error
	// Started reports that the context ended while the statement ran.
	// Otherwise the context ended before the statement started.
	Started bool
	// DBErr is the error of a statement that ran, or nil.
	DBErr error
	// Prepared reports that the statement runs a prepared statement of the
	// code.
	Prepared bool
}

// CancelOutcome is the reaction of the driver of the code to a
// [CancelEvent].
type CancelOutcome struct {
	// Err is the error that the code gets.
	Err error
	// Run reports for a context that ended before the statement that the
	// driver still runs the statement. txwrap then ignores Err and runs the
	// statement as for a context that ends while it runs.
	Run bool
	// Lost reports that the driver closes its connection. LostStmtErr is the
	// error of a later statement on the connection, LostEndErr the error of a
	// later Commit or Rollback.
	Lost                    bool
	LostStmtErr, LostEndErr error
}

// PingConnection delegates ping to the connection that owns the wrapped
// transaction. Without it, ping only checks the logical connection and context.
func PingConnection(ping func(context.Context) error) WrapOption {
	return func(st *state) error {
		st.ping = ping
		return nil
	}
}

// CheckArguments gives txwrap the argument check of the driver of the wrapped
// transaction, which database/sql calls for each argument of the code. The
// check of a txwrap connection then gives the result of check, so database/sql
// converts the arguments as for that driver, before the statement starts. For
// a driver without a check, check returns [driver.ErrSkip]. database/sql then
// uses its default conversion. Without the option, the check accepts each
// argument, and the wrapped transaction converts it.
//
// check must not change the state of a connection, because txwrap calls it
// while the wrapped transaction runs a statement.
func CheckArguments(check func(*driver.NamedValue) error) WrapOption {
	return func(c *state) error {
		c.check = check
		return nil
	}
}

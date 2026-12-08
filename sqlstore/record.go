package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/internal/txwrap"
	"github.com/sollniss/dokime/statement"
)

const (
	verbBegin    = "BEGIN"
	verbCommit   = "COMMIT"
	verbRollback = "ROLLBACK"
)

// driverDialect is the default dialect of the SQL store. It uses the SQL
// dialect of the driver of the database: the syntax for the statements, and
// on Postgres the abort statement. [dokime.WithDialect] replaces it.
type driverDialect struct {
	sql atomic.Pointer[statement.SQLDialect]
}

// resolve sets the SQL dialect from the driver of db. The first database
// decides, because all databases of a store have the same driver.
func (d *driverDialect) resolve(db *sql.DB) { d.sql.CompareAndSwap(nil, sqlDialect(db)) }

func (d *driverDialect) dialect() *statement.SQLDialect {
	if s := d.sql.Load(); s != nil {
		return s
	}
	return statement.GenericSQL
}

func (d *driverDialect) classify(in statement.Input) statement.Statement {
	return d.dialect().Classify(in)
}

func (d *driverDialect) abortStatement() string { return d.dialect().AbortStatement }

// faultError returns a [*dokime.StoreFaultError] with the message of the
// database for the fault. If the dialect has no message for the fault,
// faultError returns nil.
func (d *driverDialect) faultError(fc dokime.FaultContext) error {
	msg := faultMessage(d.dialect(), fc)
	if msg == "" {
		return nil
	}
	return &dokime.StoreFaultError{FaultContext: fc, Message: msg}
}

// faultMessage returns the message of the database of the SQL dialect for the
// fault, or "".
func faultMessage(d *statement.SQLDialect, fc dokime.FaultContext) string {
	switch d {
	case statement.Postgres:
		return postgresFaultMessage(fc)
	case statement.MySQL:
		return mysqlFaultMessage(fc)
	case statement.SQLite:
		return sqliteFaultMessage(fc)
	default:
		return ""
	}
}

func postgresFaultMessage(fc dokime.FaultContext) string {
	switch fc.Fault { //nolint:exhaustive // The other faults have no message.
	case dokime.FaultConflict:
		return "could not serialize access due to concurrent update"
	case dokime.FaultDeadlock:
		return "deadlock detected"
	case dokime.FaultDuplicate:
		return fmt.Sprintf("duplicate key value violates unique constraint %q", fc.Constraint)
	case dokime.FaultReadOnly:
		return fmt.Sprintf("cannot execute %s in a read-only transaction", fc.Statement.Verb)
	case dokime.FaultTimeout:
		return "canceling statement due to statement timeout"
	case dokime.FaultTxAborted:
		return "current transaction is aborted, commands ignored until end of transaction block"
	default:
		return ""
	}
}

func mysqlFaultMessage(fc dokime.FaultContext) string {
	switch fc.Fault { //nolint:exhaustive // The other faults have no message.
	case dokime.FaultConflict:
		return "Lock wait timeout exceeded; try restarting transaction"
	case dokime.FaultDeadlock:
		return "Deadlock found when trying to get lock; try restarting transaction"
	case dokime.FaultDuplicate:
		return fmt.Sprintf("Duplicate entry for key '%s'", fc.Constraint)
	case dokime.FaultReadOnly:
		return "The MySQL server is running with the --read-only option so it cannot execute this statement"
	case dokime.FaultTimeout:
		return "Query execution was interrupted, maximum statement execution time exceeded"
	default:
		return ""
	}
}

// sqliteFaultMessage returns the messages of SQLite. SQLite names a unique
// constraint by its columns, for example "users.email", so give that to
// FailDuplicate.
func sqliteFaultMessage(fc dokime.FaultContext) string {
	switch fc.Fault { //nolint:exhaustive // The other faults have no message.
	case dokime.FaultConflict, dokime.FaultDeadlock:
		return "database is locked"
	case dokime.FaultDuplicate:
		if fc.Constraint == "" {
			return "UNIQUE constraint failed"
		}
		return "UNIQUE constraint failed: " + fc.Constraint
	case dokime.FaultReadOnly:
		return "attempt to write a readonly database"
	case dokime.FaultTimeout:
		return "interrupted"
	default:
		return ""
	}
}

func recordOption(d *driverDialect) dokime.StoreOption {
	sd := dokime.StoreDialect{Classify: d.classify, AbortStatement: d.abortStatement, FaultError: d.faultError}
	return dokime.WithStatementRecorder(sd, func(_ *testing.T, c *dokime.StoreRecorderContext, db *sql.DB) error {
		r := &recorder{rec: c.Recorder(), aborted: map[uint64]bool{}}
		return txwrap.Intercept(db, r.intercept)
	})
}

// recorder records each operation of the wrapped *[sql.DB] and applies the
// rules of the store. txwrap knows the transactions of the application, so
// the recorder uses its transaction IDs.
type recorder struct {
	rec *dokime.StatementRecorder

	mu sync.Mutex
	// aborted holds the transactions that the recorder aborted on the
	// database after an injected fault.
	aborted map[uint64]bool
}

// opStatements are the statements of the operations without SQL text.
//
//nolint:gochecknoglobals // A read-only table.
var opStatements = map[txwrap.OpKind]statement.Statement{ //nolint:exhaustive // The other kinds have SQL text.
	txwrap.OpBegin:    {Verb: verbBegin, Kind: statement.Tx, Text: verbBegin, TxEffect: statement.TxBegin},
	txwrap.OpCommit:   {Verb: verbCommit, Kind: statement.Tx, Text: verbCommit, TxEffect: statement.TxCommit},
	txwrap.OpRollback: {Verb: verbRollback, Kind: statement.Tx, Text: verbRollback, TxEffect: statement.TxRollback},
}

// intercept records 1 operation and runs it. txwrap reuses top after the
// return, so the recorder keeps only the values of its fields.
func (r *recorder) intercept(ctx context.Context, top *txwrap.Op) error {
	st, ok := opStatements[top.Kind]
	if !ok {
		st = r.rec.Dialect().Classify(statement.Input{Text: top.Query})
		st.Text = top.Query
	}
	start := r.rec.Start
	if top.Lost {
		// The statement fails on the lost connection before it reaches the
		// database. So the store records it, but no rule applies to it.
		start = r.rec.Observe
	}
	op := start(ctx, dokime.StatementStart{Statement: st, Args: top.Args, Tx: top.Tx})
	if err := op.Before(); err != nil {
		r.repair(ctx, top, op)
		op.End(dokime.StatementEnd{Err: err})
		return err
	}
	err := r.commitError(top, st, top.Run())
	rows := top.Rows
	if err == nil {
		if err = op.After(); err != nil {
			r.repair(ctx, top, op)
		}
	}
	if err != nil && !op.Injected() {
		rows = -1
	}
	op.End(statementEnd(rows, err))
	return err
}

// repair gives the transaction the state after the injected error. After a
// lost connection, the transaction is lost as well. Its later statements get
// the error of the dialect for a lost connection, for example
// mysql.ErrInvalidConn, or [driver.ErrBadConn].
func (r *recorder) repair(ctx context.Context, top *txwrap.Op, op *dokime.StatementOp) {
	if op.Fault() == dokime.FaultConnLost {
		lostErr := r.rec.Dialect().FaultError(dokime.FaultContext{Fault: dokime.FaultConnLost})
		if _, injected := errors.AsType[*dokime.StoreFaultError](lostErr); injected {
			lostErr = nil
		}
		top.LoseConnection(lostErr)
	}
	_ = op.Repair(dokime.TxRepair{
		Abort: func(stmt string) error {
			err := top.Abort(context.WithoutCancel(ctx), stmt)
			r.mu.Lock()
			defer r.mu.Unlock()
			r.aborted[top.Tx] = true
			return err
		},
		// txwrap rolls back a COMMIT that failed before it ran.
		Rollback: func() error { return nil },
	})
}

// commitError returns the error of the end of a transaction. txwrap runs a
// COMMIT as the release of a savepoint. After an abort, the release fails
// with another error than a COMMIT of the database. So a COMMIT of an aborted
// transaction gets the error of the dialect for that case, for example
// pgx.ErrTxCommitRollback. The abort can come from an injected fault or from
// a real error. A dialect without such an error keeps the error of the
// database. For a real error, so does the default dialect, whose error names
// an injected fault.
func (r *recorder) commitError(top *txwrap.Op, st statement.Statement, err error) error {
	if top.Kind != txwrap.OpCommit && top.Kind != txwrap.OpRollback {
		return err
	}
	r.mu.Lock()
	aborted := r.aborted[top.Tx]
	delete(r.aborted, top.Tx)
	r.mu.Unlock()
	// After the loss of the connection, the commit gets the error of the
	// loss, as with a real driver.
	if (!aborted && !top.TxAborted) || err == nil || top.Kind != txwrap.OpCommit || top.Lost {
		return err
	}
	dErr := r.rec.Dialect().FaultError(dokime.FaultContext{Fault: dokime.FaultTxAborted, Statement: st})
	var injected *dokime.StoreFaultError
	if dErr == nil || (errors.As(dErr, &injected) && !aborted) {
		return err
	}
	return dErr
}

package txwrap

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"sync"
)

// OpKind is the kind of an operation of the code on a *[sql.DB] from [WrapTx].
type OpKind int

const (
	// OpExec is a statement without rows, for example from [sql.DB.ExecContext].
	OpExec OpKind = iota + 1
	// OpQuery is a statement with rows, for example from [sql.DB.QueryContext].
	OpQuery
	// OpBegin starts a transaction of the code.
	OpBegin
	// OpCommit commits a transaction of the code.
	OpCommit
	// OpRollback rolls back a transaction of the code.
	OpRollback
)

// Op is 1 operation of the code on a *[sql.DB] from [WrapTx].
//
// txwrap reuses an Op after the [Interceptor] returns, so the interceptor
// must not keep it. It can keep the values of the fields.
type Op struct {
	Kind OpKind
	// Query is the SQL of an [OpExec] or an [OpQuery]. For the other kinds,
	// Query is "".
	Query string
	Args  []any
	// Tx is the ID of the transaction of the code, or 0 outside a transaction.
	// The IDs start at 1 and are unique in 1 wrapped transaction.
	Tx uint64
	// Rows is the number of rows that the statement changed ([OpExec]) or
	// returned ([OpQuery]). Until [Op.Run] returns, Rows is -1. If the driver
	// does not report the number, Rows stays -1.
	Rows int64
	// TxAborted reports for an [OpCommit] that a failed statement had
	// aborted the transaction, so [Op.Run] rolled the transaction back, as
	// the database does for a COMMIT of an aborted transaction.
	TxAborted bool
	// Lost reports that the connection of the operation was lost before the
	// operation, see [Op.LoseConnection]. [Op.Run] then returns the error of
	// the loss and does not reach the wrapped transaction.
	Lost bool

	st *state

	// The fields below hold the state of the run of the operation.

	//nolint:containedctx // The context of the statement, for the run function.
	ctx context.Context
	// run runs the operation. [Op.Run] calls it at most once.
	run func(*Op) error
	ran bool
	// unguarded is true for a statement of [Savepoint].
	unguarded bool
	// prepared is the prepared statement of an [OpExec] or an [OpQuery], or
	// nil for a statement that runs with Query on the wrapped transaction.
	prepared *sql.Stmt
	// result is the result of an [OpExec], rowSet the result of an [OpQuery].
	result driver.Result
	rowSet *rowSets
	// tx is the transaction of an [OpBegin], an [OpCommit], or an
	// [OpRollback].
	tx *saveTx
	// overlap is the [OverlapError] of an [OpBegin], or nil.
	overlap *OverlapError
	// conn is the connection of an [OpExec] or an [OpQuery].
	conn *conn
}

//nolint:gochecknoglobals // A pool must be a package variable.
var opPool = sync.Pool{New: func() any { return new(Op) }}

// newOp returns an Op from the pool. After the operation, call [Op.release].
func newOp(st *state, kind OpKind, tx uint64) *Op {
	op := opPool.Get().(*Op) //nolint:errcheck,forcetypeassert // The pool holds only *Op values.
	op.st, op.Kind, op.Tx, op.Rows = st, kind, tx, -1
	return op
}

// Run runs the operation on the wrapped transaction and returns its error.
// The [Interceptor] must call Run at most once. A second call returns an
// error and does not run the operation.
func (op *Op) Run() error {
	if op.ran {
		return errors.New("txwrap: the interceptor called run twice")
	}
	op.ran = true
	return op.run(op)
}

// Abort runs a statement that fails on the wrapped transaction, so the
// database aborts the open transaction of the code, as after a real error. An
// interceptor calls it after it failed an operation in a transaction. Abort
// returns only an error of the connection, not the expected error of the
// statement. Outside a transaction of the code and after the loss of the
// connection, Abort does nothing.
func (op *Op) Abort(ctx context.Context, query string) error {
	if op.st == nil || op.Tx == 0 || query == "" {
		return nil
	}
	op.st.mu.Lock()
	defer op.st.mu.Unlock()
	if c := op.connection(); c != nil && c.lost != nil {
		// The loss rolled back the transaction, so the statement would abort
		// the wrapped transaction instead.
		return nil
	}
	_, err := op.st.tx.ExecContext(ctx, query)
	if errors.Is(err, driver.ErrBadConn) || errors.Is(err, sql.ErrConnDone) {
		return err
	}
	return nil
}

// LoseConnection gives the connection of the operation the state after its
// loss. The database rolls back the open transaction of a lost connection, so
// LoseConnection rolls back the transaction of the code on the connection at
// once. Each later statement on the connection fails with err, the error of
// the driver for a lost connection, and so do Commit and Rollback. If err is
// nil, the error is [driver.ErrBadConn]. database/sql then closes the
// connection and takes another one for its next statement.
func (op *Op) LoseConnection(err error) {
	c := op.connection()
	if c == nil {
		return
	}
	if err == nil {
		err = driver.ErrBadConn
	}
	op.st.mu.Lock()
	defer op.st.mu.Unlock()
	c.loseLocked(err, err)
}

// connection returns the connection of the operation, or nil.
func (op *Op) connection() *conn {
	if op.conn != nil {
		return op.conn
	}
	if op.tx != nil {
		return op.tx.c
	}
	return nil
}

// release clears the Op and puts it back into the pool.
func (op *Op) release() {
	*op = Op{}
	opPool.Put(op)
}

// Interceptor runs around each operation of the code. [Op.Run] runs the
// operation on the wrapped transaction and returns its error. The interceptor
// returns the error that the code gets.
//
// The interceptor can run the operation, change its error, or return an error
// without a call to Run. It must call Run at most once, before it returns. If
// an [OpBegin] fails, the transaction does not start. If an [OpCommit] fails
// without a call to Run, txwrap rolls back the transaction, so its changes are
// not visible. If an [OpCommit] fails after the call to Run, the changes of the
// transaction stay. An [OpRollback] always rolls back, also if the interceptor
// returns an error without a call to Run.
//
// txwrap calls the interceptor without its lock, so an interceptor can wait.
// The other connections of the pool can run during the wait.
type Interceptor func(ctx context.Context, op *Op) error

// Intercept sets the interceptor of a *[sql.DB] from [WrapTx]. Set it before
// the code uses the *[sql.DB]. If db does not come from [WrapTx], Intercept
// returns an error.
func Intercept(db *sql.DB, fn Interceptor) error {
	d, ok := db.Driver().(*wrapDriver)
	if !ok {
		return errors.New("txwrap: Intercept: the *sql.DB does not come from WrapTx")
	}
	if fn == nil {
		d.st.intercept.Store(nil)
		return nil
	}
	d.st.intercept.Store(&fn)
	return nil
}

// do runs an operation through the interceptor and reports whether the run
// function ran.
func (st *state) do(ctx context.Context, op *Op) (ran bool, err error) {
	fn := st.intercept.Load()
	if fn == nil || op.unguarded {
		op.ran = true
		return true, op.run(op)
	}
	err = (*fn)(ctx, op)
	return op.ran, err
}

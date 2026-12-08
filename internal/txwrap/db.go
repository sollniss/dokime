package txwrap

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sollniss/dokime/statement"
)

// state is the state that all connections of a *[sql.DB] from [WrapTx]
// share: the wrapped transaction and the savepoint stack.
type state struct {
	mu        ctxMutex
	tx        *sql.Tx
	ping      func(context.Context) error // [PingConnection], or nil
	saves     uint
	savepoint SavepointSQL
	// active is the open transaction of the code, or nil. The savepoints
	// form 1 stack, so only 1 transaction can be open at a time.
	active      *saveTx
	onOverlap   func(context.Context, *OverlapError)
	onIsolation func(context.Context, *IsolationError)
	// dialect is the dialect from [Dialect], or nil.
	dialect        *statement.SQLDialect
	stmtSavepoints bool
	txSeq          atomic.Uint64
	intercept      atomic.Pointer[Interceptor]
	// observe is the function of [ObserveStatements], or nil.
	observe func(query string, err error)
	// cancel and react are the functions of [CancelStatements], or nil.
	cancel func(ctx context.Context) error
	react  func(CancelEvent) CancelOutcome
	// check is the function of [CheckArguments], or nil.
	check func(*driver.NamedValue) error
}

// conn is 1 connection of the pool of the *[sql.DB]. All connections run
// their statements on the same wrapped transaction. database/sql gives a
// transaction of the code 1 connection until the transaction ends, so the
// connection knows the transaction of each of its statements.
type conn struct {
	st *state
	// end is the end of the handle of the connection, or nil.
	end *handleEnd
	// cur is the open transaction of the code on this connection, or nil.
	cur *saveTx
	// lost holds the errors of the connection after its loss, see
	// [Op.LoseConnection], or nil.
	lost *lostConn
}

// lostConn holds the errors of a lost connection. The driver cannot use the
// connection again.
type lostConn struct {
	// stmt is the error of a later statement, end the error of a later Commit
	// or Rollback.
	stmt, end error
}

// handleEnd marks a handle of the wrapped transaction whose test ended.
type handleEnd struct {
	owner atomic.Pointer[string]
}

// err returns the error of a statement on an ended handle, or nil.
func (e *handleEnd) err() error {
	if e == nil {
		return nil
	}
	if owner := e.owner.Load(); owner != nil {
		return &EndedError{Owner: *owner}
	}
	return nil
}

// EndedError is the error of a statement on a handle after [End]. The test of
// the handle ended. So the statement probably comes from a goroutine of the
// application that still runs after the end of the test.
type EndedError struct {
	// Owner is the name of the test of the handle.
	Owner string
}

func (e *EndedError) Error() string {
	return "dokime: the test " + e.Owner + " ended, but the application still uses its database. " +
		"A goroutine of the application probably outlived the test. Stop the goroutine when the application stops"
}

// End records that the test owner ended the handle db. Each later statement on
// db fails with an [*EndedError]. The handles of [Handle] and the other
// handles of the transaction do not change.
func End(db *sql.DB, owner string) {
	if d, ok := db.Driver().(*wrapDriver); ok {
		d.end.owner.Store(&owner)
	}
}

// wrapDriver is the driver of a *[sql.DB] from [WrapTx]. [Intercept] finds
// the state through [sql.DB.Driver].
type wrapDriver struct {
	st  *state
	end handleEnd
}

func (d *wrapDriver) Connect(context.Context) (driver.Conn, error) { return d.conn(), nil }
func (d *wrapDriver) Driver() driver.Driver                        { return d }
func (d *wrapDriver) Open(string) (driver.Conn, error)             { return d.conn(), nil }

func (d *wrapDriver) conn() *conn { return &conn{st: d.st, end: &d.end} }

// WrapTx wraps an open *[sql.Tx] as a *[sql.DB]. All queries go through the
// transaction. WrapTx maps each call to [sql.DB.BeginTx] to a savepoint.
//
// A call to Close on the returned *[sql.DB] does not end the transaction. The
// second return value is the [SavepointSQL] implementation for [Savepoint].
func WrapTx(tx *sql.Tx, opts ...WrapOption) (*sql.DB, SavepointSQL, error) {
	st := &state{tx: tx, savepoint: &defaultSavepoint{}}
	for _, opt := range opts {
		if err := opt(st); err != nil {
			return nil, nil, err
		}
	}
	return sql.OpenDB(&wrapDriver{st: st}), st.savepoint, nil
}

var savepointSeq atomic.Uint64 //nolint:gochecknoglobals // This value must be a package variable.

// Savepoint creates a named savepoint on a *[sql.DB] from [WrapTx] and returns
// a rollback function. sp is the [SavepointSQL] that [WrapTx] returned, or nil
// for the default. The rollback uses [context.Background], because Go cancels
// [testing.T.Context] before [testing.T.Cleanup] runs.
//
// If the rollback fails, the rollback returns the database error. The caller
// must report it. Only the first call rolls back. The statements of Savepoint
// do not go through the [Interceptor].
func Savepoint(ctx context.Context, db *sql.DB, sp SavepointSQL) (rollback func() error, err error) {
	if sp == nil {
		sp = &defaultSavepoint{}
	}
	// The savepoint uses its own handle, so a Close of db by the code does
	// not stop the rollback.
	if h := Handle(db); h != nil {
		db = h
	}
	id := "dokime_" + strconv.FormatUint(savepointSeq.Add(1), 10)
	if _, err = db.ExecContext(unguarded(ctx), sp.Create(id)); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("txwrap.Savepoint: %w", err)
	}
	st := stateOf(db)
	mark := st.mark()
	var once sync.Once
	return func() error {
		var rbErr error
		once.Do(func() {
			defer db.Close()
			st.forgetAfter(mark)
			bg := unguarded(context.Background())
			if _, rbErr = db.ExecContext(bg, sp.Rollback(id)); rbErr != nil {
				return
			}
			// The rollback keeps the savepoint, so the release ends it.
			_, rbErr = db.ExecContext(bg, sp.Release(id))
		})
		return rbErr
	}, nil
}

// Handle returns a new *[sql.DB] for the wrapped transaction of a *[sql.DB]
// from [WrapTx]. All handles share the transaction and the savepoints. A Close
// of 1 handle does not change the other handles. If db does not come from
// WrapTx, Handle returns nil.
func Handle(db *sql.DB) *sql.DB {
	st := stateOf(db)
	if st == nil {
		return nil
	}
	return sql.OpenDB(&wrapDriver{st: st})
}

// Conn returns a new connection of a *[sql.DB] from [WrapTx], for a driver
// that forwards its statements to the wrapped transaction. If db does not
// come from WrapTx, Conn returns nil.
func Conn(db *sql.DB) driver.Conn {
	d, ok := db.Driver().(*wrapDriver)
	if !ok {
		return nil
	}
	return d.conn()
}

// stateOf returns the state of a *[sql.DB] from [WrapTx], or nil.
func stateOf(db *sql.DB) *state {
	if d, ok := db.Driver().(*wrapDriver); ok {
		return d.st
	}
	return nil
}

// mark returns the number of the last savepoint of a transaction of the code.
// [Savepoint] calls it after it creates its own savepoint.
func (st *state) mark() uint {
	if st == nil {
		return 0
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.saves
}

// forgetAfter forgets the open transaction of the code if it began after the
// mark. The rollback of a [Savepoint] also removes the savepoint of such a
// transaction. A later Commit or Rollback of the transaction must then not
// name the removed savepoint, because on Postgres that error aborts the
// wrapped transaction.
func (st *state) forgetAfter(mark uint) {
	if st == nil {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if open := st.active; open != nil && open.seq > mark {
		open.forget()
	}
}

var (
	_ driver.Conn               = (*conn)(nil)
	_ driver.ConnBeginTx        = (*conn)(nil)
	_ driver.ExecerContext      = (*conn)(nil)
	_ driver.QueryerContext     = (*conn)(nil)
	_ driver.ConnPrepareContext = (*conn)(nil)
	_ driver.Pinger             = (*conn)(nil)
	_ driver.NamedValueChecker  = (*conn)(nil)
	_ driver.Validator          = (*conn)(nil)
	_ driver.Connector          = (*wrapDriver)(nil)
	_ driver.Driver             = (*wrapDriver)(nil)
)

func (c *conn) Prepare(query string) (driver.Stmt, error) {
	return c.PrepareContext(context.Background(), query)
}

// PrepareContext prepares a statement on the wrapped transaction. A failed
// prepare is an error of the database, so it runs in the savepoint of
// [StatementSavepoints], as a statement does.
func (c *conn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	if err := c.end.err(); err != nil {
		return nil, err
	}
	if err := c.lostErr(); err != nil {
		return nil, err
	}
	if err := c.st.mu.LockContext(ctx); err != nil {
		return nil, err
	}
	defer c.st.mu.Unlock()
	var st *sql.Stmt
	err := c.st.guard(ctx, c.cur != nil, isUnguarded(ctx), func() error {
		runCtx, w := c.watch(ctx, false)
		if w.err != nil {
			return w.err
		}
		var err error
		st, err = c.st.tx.PrepareContext(runCtx, query) //nolint:sqlclosecheck // The stmt of the result closes it.
		return w.end(err)
	})
	if err != nil {
		if st != nil {
			_ = st.Close()
		}
		return nil, err
	}
	return &stmt{st: st, c: c, text: query}, nil
}

// Close ends the connection. database/sql closes a connection after
// [driver.ErrBadConn] and a connection that is not valid, see [conn.IsValid].
// The database rolls back the open transaction of a closed connection, so
// Close rolls back the transaction of the code on the connection, for
// example after a BEGIN in the SQL text. After a loss, see
// [Op.LoseConnection], the transaction is already rolled back.
func (c *conn) Close() error {
	if c.cur != nil {
		_ = c.cur.end(true)
		c.cur = nil
	}
	return nil
}

// IsValid reports whether database/sql can use the connection again. After a
// loss, see [Op.LoseConnection], database/sql closes the connection, as with
// the connection of a real driver.
func (c *conn) IsValid() bool { return c.lost == nil }

func (c *conn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}

// BeginTx starts a transaction of the code as a savepoint. BeginTx ignores
// [driver.TxOptions], because a savepoint cannot have its own isolation level.
//
// If another transaction of the code is open, BeginTx returns an
// [*OverlapError]. If the context of the open transaction ended, database/sql
// rolls the transaction back in the background. BeginTx then waits for the
// rollback.
func (c *conn) BeginTx(ctx context.Context, _ driver.TxOptions) (driver.Tx, error) {
	t, err := c.begin(ctx, true)
	if err != nil {
		// A nil *saveTx in the interface is not a nil driver.Tx.
		return nil, err
	}
	return t, nil
}

func (c *conn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if err := c.end.err(); err != nil {
		return nil, err
	}
	if c.lost != nil {
		return nil, c.runLost(ctx, OpExec, query, mapNamedArgs(args))
	}
	if handled, err := c.control(ctx, query); handled {
		return driver.RowsAffected(0), err
	}
	op := c.op(ctx, OpExec, query, mapNamedArgs(args), nil)
	defer op.release()
	return c.st.exec(ctx, op)
}

// startSavepoint creates the savepoint of the new transaction t of the code
// and makes t the active transaction. Without savepoints, it does nothing.
//
// If another transaction is open, startSavepoint returns an [*OverlapError].
// If the context of the open transaction ended, startSavepoint first waits
// for the rollback of database/sql.
func (st *state) startSavepoint(ctx context.Context, t *saveTx) error {
	if st.savepoint == nil {
		return nil
	}
	if err := st.mu.LockContext(ctx); err != nil {
		return err
	}
	defer st.mu.Unlock()
	open, err := st.waitCanceled(ctx)
	if err != nil {
		return err
	}
	if open != nil {
		return &OverlapError{Tx: t.txID, OpenTx: open.txID, stack: t.stack, openStack: open.stack}
	}
	st.saves++
	id := "tx_" + strconv.FormatUint(uint64(st.saves), 10)
	if _, err = st.tx.ExecContext(context.Background(), st.savepoint.Create(id)); err != nil {
		return err
	}
	t.id = id
	t.seq = st.saves
	st.active = t
	t.started = true
	return nil
}

func (c *conn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if err := c.end.err(); err != nil {
		return nil, err
	}
	if c.lost != nil {
		return nil, c.runLost(ctx, OpQuery, query, mapNamedArgs(args))
	}
	if handled, err := c.control(ctx, query); handled {
		if err != nil {
			return nil, err
		}
		return emptyRows(), nil
	}
	op := c.op(ctx, OpQuery, query, mapNamedArgs(args), nil)
	defer op.release()
	return c.st.query(ctx, op)
}

func (c *conn) Ping(ctx context.Context) error {
	if err := c.end.err(); err != nil {
		return err
	}
	if err := c.lostErr(); err != nil {
		return err
	}
	if c.st.ping == nil {
		return ctx.Err()
	}
	if err := c.st.mu.LockContext(ctx); err != nil {
		return err
	}
	defer c.st.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	return c.st.ping(ctx)
}

// CheckNamedValue gives the result of the check of [CheckArguments], so
// database/sql converts the arguments of the code as for the driver of the
// wrapped transaction. Without that option, CheckNamedValue accepts every
// value, and the wrapped transaction converts it.
func (c *conn) CheckNamedValue(nv *driver.NamedValue) error {
	if c.st.check == nil {
		return nil
	}
	return c.st.check(nv)
}

// CheckArgs converts the arguments of a statement for the connection dc of
// [Conn] as database/sql does, for a driver that forwards its statements to
// the connection without database/sql: first with the check of the
// connection, after [driver.ErrSkip] with [driver.DefaultParameterConverter].
// An argument whose check returns [driver.ErrRemoveArgument] is not in the
// result. The error has the text of database/sql.
func CheckArgs(dc driver.Conn, args []driver.NamedValue) ([]driver.NamedValue, error) {
	checker, _ := dc.(driver.NamedValueChecker)
	res := args[:0]
	for _, nv := range args {
		err := driver.ErrSkip
		if checker != nil {
			err = checker.CheckNamedValue(&nv)
		}
		// database/sql compares the errors of the check with ==.
		if err == driver.ErrSkip { //nolint:errorlint // As in database/sql.
			nv.Value, err = driver.DefaultParameterConverter.ConvertValue(nv.Value)
		}
		switch err {
		case nil:
			res = append(res, nv)
		case driver.ErrRemoveArgument: //nolint:errorlint // As in database/sql.
		default:
			arg := "$" + strconv.Itoa(nv.Ordinal)
			if nv.Name != "" {
				arg = "with name " + strconv.Quote(nv.Name)
			}
			return nil, fmt.Errorf("sql: converting argument %s type: %w", arg, err)
		}
	}
	return res, nil
}

// cancelTimeout is the longest time of the cancel function of
// [CancelStatements].
const cancelTimeout = 5 * time.Second

// ctxMutex is a mutex whose lock can end with a context. The zero value is
// an unlocked mutex.
type ctxMutex struct {
	once sync.Once
	ch   chan struct{}
}

func (m *ctxMutex) Lock()   { m.sem() <- struct{}{} }
func (m *ctxMutex) Unlock() { <-m.sem() }

// LockContext locks the mutex for a statement of the code with the context
// ctx. The wrapped transaction has 1 connection, so the statement waits for
// the statement that holds it. If ctx ends during the wait, LockContext
// returns the error of ctx. A free mutex locks even for an ended context.
//
// Outside a transaction of the code, database/sql waits in the same way for a
// free connection of a full pool. In a transaction of the code, the statement
// has its own connection on a real database and does not wait. Here, it fails
// with the error of ctx, and the transaction keeps its state.
func (m *ctxMutex) LockContext(ctx context.Context) error {
	sem := m.sem()
	select {
	case sem <- struct{}{}:
		return nil
	default:
	}
	select {
	case sem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// sem returns the channel of the mutex, which holds 1 value while the mutex
// is locked.
func (m *ctxMutex) sem() chan struct{} {
	m.once.Do(func() { m.ch = make(chan struct{}, 1) })
	return m.ch
}

// cancelWatch watches the context of 1 statement of the code for
// [CancelStatements].
type cancelWatch struct {
	c *conn
	//nolint:containedctx // The context of the code, for its error.
	ctx      context.Context
	stop     func() bool
	done     chan struct{}
	prepared bool
	// err is the error of a context that ended before the statement.
	err error
}

// watch returns the context for a statement of the code on the connection
// and the watch of the context of the code. prepared reports a statement of a
// prepared statement. Without [CancelStatements], the statement runs with the
// context of the code. If that context already ended and the driver of the
// code does not run the statement, the watch holds the error for the code,
// and the statement must not run. The caller holds st.mu.
func (c *conn) watch(ctx context.Context, prepared bool) (context.Context, cancelWatch) {
	st := c.st
	if st.cancel == nil || ctx.Done() == nil {
		return ctx, cancelWatch{}
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		out := c.reactLocked(CancelEvent{CtxErr: ctxErr, Prepared: prepared})
		if !out.Run {
			return ctx, cancelWatch{err: out.Err}
		}
	}
	w := cancelWatch{c: c, ctx: ctx, prepared: prepared}
	done := make(chan struct{})
	w.done = done
	w.stop = context.AfterFunc(ctx, func() {
		defer close(done)
		cancelServer(ctx, st.cancel)
	})
	return detach(ctx), w
}

// cancelServer calls the cancel function of [CancelStatements] for a
// statement whose context ctx ended.
func cancelServer(ctx context.Context, cancel func(context.Context) error) {
	cancelCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), cancelTimeout)
	defer stop()
	_ = cancel(cancelCtx)
}

// end returns the error of the statement for the code. If the context of the
// code ended during the statement, end waits for the cancel, so the cancel
// cannot reach a later statement. The caller holds st.mu.
func (w cancelWatch) end(err error) error {
	if w.stop == nil || w.stop() {
		return err
	}
	<-w.done
	out := w.c.reactLocked(CancelEvent{CtxErr: w.ctx.Err(), Started: true, DBErr: err, Prepared: w.prepared})
	return out.Err
}

// reactLocked returns the reaction of the driver of the code to the event.
// If the driver closes its connection, reactLocked gives the connection the
// state after a loss. Without a react function, the code gets the error of
// the context. The caller holds st.mu.
func (c *conn) reactLocked(ev CancelEvent) CancelOutcome {
	if c.st.react == nil {
		return CancelOutcome{Err: ev.CtxErr}
	}
	out := c.st.react(ev)
	if out.Lost {
		c.loseLocked(out.LostStmtErr, out.LostEndErr)
	}
	return out
}

// lostErr returns the error of a statement on the connection after its loss,
// see [Op.LoseConnection], or nil.
func (c *conn) lostErr() error {
	if c.lost != nil {
		return c.lost.stmt
	}
	return nil
}

// loseLocked gives the connection the state after its loss. The database
// rolls back the open transaction of a lost connection, so loseLocked rolls
// back its savepoint at once. The other connections of the pool then do not
// see its changes. Only the first loss counts. The caller holds st.mu.
func (c *conn) loseLocked(stmtErr, endErr error) {
	if c.lost != nil {
		return
	}
	c.lost = &lostConn{stmt: stmtErr, end: endErr}
	if c.cur != nil {
		_ = c.cur.endLocked(true)
	}
}

// runLost runs an operation of the code on a lost connection through the
// [Interceptor], so the store records the attempt. The operation fails with
// the error of the loss and does not reach the wrapped transaction.
func (c *conn) runLost(ctx context.Context, kind OpKind, query string, args []any) error {
	op := c.op(ctx, kind, query, args, nil)
	defer op.release()
	op.run, op.Lost = (*Op).runLost, true
	_, err := c.st.do(ctx, op)
	return err
}

// runLost is the run function of an operation on a lost connection.
func (op *Op) runLost() error {
	if op.Kind == OpCommit || op.Kind == OpRollback {
		return op.tx.c.lost.end
	}
	return op.conn.lost.stmt
}

func (c *conn) txID() uint64 {
	if c.cur == nil {
		return 0
	}
	return c.cur.txID
}

func (st *state) exec(ctx context.Context, op *Op) (driver.Result, error) {
	op.run = (*Op).runExec
	if _, err := st.do(ctx, op); err != nil {
		return nil, err
	}
	return op.result, nil
}

func (st *state) query(ctx context.Context, op *Op) (driver.Rows, error) {
	op.run = (*Op).runQuery
	if _, err := st.do(ctx, op); err != nil {
		return nil, err
	}
	return op.rowSet, nil
}

// runExec is the run function of an [OpExec].
func (op *Op) runExec() error {
	if err := op.st.mu.LockContext(op.ctx); err != nil {
		return err
	}
	defer op.st.mu.Unlock()
	err := op.st.guard(op.ctx, op.Tx != 0, op.unguarded, op.execGuarded)
	op.observed(err)
	return err
}

func (op *Op) execGuarded() error {
	ctx, w := op.conn.watch(op.ctx, op.prepared != nil)
	if w.err != nil {
		return w.err
	}
	var r sql.Result
	var err error
	if op.prepared != nil {
		r, err = op.prepared.ExecContext(ctx, op.Args...)
	} else {
		r, err = op.st.tx.ExecContext(ctx, op.Query, op.Args...)
	}
	if err = w.end(err); err != nil {
		return err
	}
	op.result = r
	if n, nErr := r.RowsAffected(); nErr == nil {
		op.Rows = n
	}
	return nil
}

// runQuery is the run function of an [OpQuery].
func (op *Op) runQuery() error {
	if err := op.st.mu.LockContext(op.ctx); err != nil {
		return err
	}
	defer op.st.mu.Unlock()
	err := op.st.guard(op.ctx, op.Tx != 0, op.unguarded, op.queryGuarded)
	op.observed(err)
	return err
}

// observed reports a statement of the code that ran to the function of
// [ObserveStatements]. A statement of [Savepoint] is not a statement of the
// code. The caller holds st.mu.
func (op *Op) observed(err error) {
	if op.st.observe != nil && !op.unguarded {
		op.st.observe(op.Query, err)
	}
}

func (op *Op) queryGuarded() error {
	ctx, w := op.conn.watch(op.ctx, op.prepared != nil)
	if w.err != nil {
		return w.err
	}
	var rs *sql.Rows
	var err error
	if op.prepared != nil {
		rs, err = op.prepared.QueryContext(ctx, op.Args...)
	} else {
		rs, err = op.st.tx.QueryContext(ctx, op.Query, op.Args...)
	}
	var set *rowSets
	if err == nil {
		set, err = buildRows(rs)
		_ = rs.Close()
	}
	if err = w.end(err); err != nil {
		return err
	}
	op.rowSet = set
	op.Rows = set.count()
	return nil
}

// runBegin is the run function of an [OpBegin]. It keeps an [OverlapError]
// in op.overlap, because the interceptor can replace the error.
func (op *Op) runBegin() error {
	err := op.st.startSavepoint(op.ctx, op.tx)
	if err != nil {
		errors.As(err, &op.overlap)
	}
	return err
}

// runCommit is the run function of an [OpCommit].
func (op *Op) runCommit() error {
	err := op.tx.end(false)
	op.TxAborted = op.tx.aborted
	return err
}

// runRollback is the run function of an [OpRollback].
func (op *Op) runRollback() error { return op.tx.end(true) }

// guard runs fn. With [StatementSavepoints], guard runs a statement outside a
// transaction of the code in a savepoint. An error of fn then does not abort
// the wrapped transaction.
//
// The flag inTx tells whether the connection of the statement has an open
// transaction. A transaction of another connection does not isolate the
// statement. unguarded is true for a statement of [Savepoint]. A statement
// outside a transaction first waits for the rollback of a transaction whose
// context ended, see [state.waitCanceled]. The caller holds st.mu.
func (st *state) guard(ctx context.Context, inTx, unguarded bool, fn func() error) error {
	if !inTx && !unguarded {
		if _, err := st.waitCanceled(ctx); err != nil {
			return err
		}
	}
	if !st.stmtSavepoints || st.savepoint == nil || inTx || unguarded {
		return fn()
	}
	st.saves++
	id := "stmt_" + strconv.FormatUint(uint64(st.saves), 10)
	if st.cancel != nil {
		// The end of the context during the creation would end the
		// transaction of the test. fn reports the end of the context.
		ctx = detach(ctx)
	}
	if _, err := st.tx.ExecContext(ctx, st.savepoint.Create(id)); err != nil {
		return err
	}
	// The context of the statement can end during fn, so the end of the
	// savepoint uses context.Background.
	if err := fn(); err != nil {
		_, _ = st.tx.ExecContext(context.Background(), st.savepoint.Rollback(id))
		_, _ = st.tx.ExecContext(context.Background(), st.savepoint.Release(id))
		return err
	}
	_, err := st.tx.ExecContext(context.Background(), st.savepoint.Release(id))
	return err
}

// waitCanceled waits until database/sql rolled back the open transaction of
// the code if the context of that transaction ended. database/sql rolls back
// such a transaction in the background. On a real database, the transaction
// has its own connection, so the next statement of the code cannot run in it.
// waitCanceled returns the open transaction whose context did not end, or nil.
// The caller holds st.mu. waitCanceled unlocks it during the wait.
func (st *state) waitCanceled(ctx context.Context) (*saveTx, error) {
	for open := st.active; open != nil; open = st.active {
		select {
		case <-open.canceled:
		default:
			return open, nil
		}
		st.mu.Unlock()
		select {
		case <-open.ended:
			st.mu.Lock()
		case <-ctx.Done():
			st.mu.Lock()
			return nil, ctx.Err()
		}
	}
	return nil, nil //nolint:nilnil // No open transaction is a valid result.
}

// begin starts a transaction of the code. managed is true for a transaction
// of database/sql, which rolls the transaction back after the end of ctx. A
// BEGIN in the SQL text starts a transaction that database/sql does not know.
// The end of the context of that statement then does not end the transaction.
func (c *conn) begin(ctx context.Context, managed bool) (*saveTx, error) {
	if err := c.end.err(); err != nil {
		return nil, err
	}
	if c.lost != nil {
		return nil, c.runLost(ctx, OpBegin, "", nil)
	}
	var canceled <-chan struct{}
	if managed {
		canceled = ctx.Done()
	}
	unguarded := isUnguarded(ctx)
	t := &saveTx{
		id: "_", c: c, txID: c.st.txSeq.Add(1), ctx: detach(ctx), unguarded: unguarded,
		canceled: canceled, ended: make(chan struct{}),
	}
	if c.st.savepoint != nil {
		// Skip the frame of BeginTx or of conn.control, so the stack starts at
		// database/sql or at the statement.
		t.stack = captureStack(&t.stackBuf, 1)
	}
	op := newOp(c.st, OpBegin, t.txID)
	defer op.release()
	op.ctx, op.tx, op.run, op.unguarded = ctx, t, (*Op).runBegin, unguarded
	ran, err := c.st.do(ctx, op)
	if op.overlap != nil && c.st.onOverlap != nil {
		c.st.onOverlap(ctx, op.overlap)
	}
	if err != nil {
		if ran && t.started {
			// The savepoint exists, but the code does not get the transaction.
			// Remove the savepoint, so the stack stays correct.
			_ = t.end(true)
		}
		return nil, err
	}
	c.cur = t
	return t, nil
}

// op returns the Op of a statement of the connection. prepared is the
// prepared statement, or nil for a statement that runs with the query text.
// Give the Op back with [Op.release].
func (c *conn) op(ctx context.Context, kind OpKind, query string, args []any, prepared *sql.Stmt) *Op {
	op := newOp(c.st, kind, c.txID())
	op.Query, op.Args, op.ctx, op.prepared, op.conn = query, args, ctx, prepared, c
	op.unguarded = isUnguarded(ctx)
	return op
}

// saveTx is the result of Begin and BeginTx. It maps Commit and Rollback to
// savepoint operations.
type saveTx struct {
	id   string
	c    *conn
	txID uint64
	// seq is the value of state.saves when BeginTx created the savepoint.
	// [Savepoint] compares it with its own mark.
	seq uint
	// ctx holds the values of the context of BeginTx, without its deadline.
	// Commit and Rollback have no context, so the interceptor gets this one.
	ctx context.Context //nolint:containedctx // Commit and Rollback have no context argument.
	// unguarded is true if the context of BeginTx comes from [unguarded].
	unguarded bool
	// started is true if the savepoint exists.
	started bool
	// stack is the call stack of BeginTx, or nil without savepoints. It
	// points to stackBuf of this saveTx, or of another one after [saveTx.adopt].
	stack    *callStack
	stackBuf callStack
	// canceled is the Done channel of the context of BeginTx. database/sql
	// rolls the transaction back after the context ends. For a BEGIN in the
	// SQL text, the channel is nil, because database/sql does not know that
	// transaction.
	canceled <-chan struct{}
	// ended is the channel that saveTx.end closes.
	ended chan struct{}
	// aborted reports that a commit found the transaction aborted and
	// rolled it back.
	aborted bool
}

// Commit releases the savepoint. If the release fails, Commit rolls back to the
// savepoint and returns the error of the release. On Postgres, the release
// fails after a failed statement in the transaction. Without the rollback, the
// wrapped transaction stays in the failed state, because database/sql does not
// call Rollback after Commit.
//
// If the [Interceptor] fails the commit without a call to run, Commit rolls
// back to the savepoint.
func (t *saveTx) Commit() error {
	t.c.cur = nil
	if t.c.lost != nil {
		return t.runLost(OpCommit)
	}
	op := newOp(t.c.st, OpCommit, t.txID)
	defer op.release()
	op.tx, op.run, op.unguarded = t, (*Op).runCommit, t.unguarded
	ran, err := t.c.st.do(t.ctx, op)
	if !ran {
		_ = t.end(true)
	}
	return err
}

func (t *saveTx) Rollback() error {
	t.c.cur = nil
	if t.c.lost != nil {
		return t.runLost(OpRollback)
	}
	op := newOp(t.c.st, OpRollback, t.txID)
	defer op.release()
	op.tx, op.run, op.unguarded = t, (*Op).runRollback, t.unguarded
	ran, err := t.c.st.do(t.ctx, op)
	if !ran {
		_ = t.end(true)
	}
	return err
}

// runLost runs the end of the transaction after the loss of its connection
// through the [Interceptor]. The loss already rolled back the transaction.
func (t *saveTx) runLost(kind OpKind) error {
	op := newOp(t.c.st, kind, t.txID)
	defer op.release()
	op.tx, op.run, op.unguarded, op.Lost = t, (*Op).runLost, t.unguarded, true
	_, err := t.c.st.do(t.ctx, op)
	return err
}

// end releases the savepoint of the transaction, or rolls back to it. Only
// the first call has an effect.
func (t *saveTx) end(rollback bool) error {
	st := t.c.st
	if st.savepoint == nil {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return t.endLocked(rollback)
}

// endLocked is [saveTx.end] for a caller that holds st.mu.
func (t *saveTx) endLocked(rollback bool) error {
	st := t.c.st
	if st.savepoint == nil || !t.started {
		return nil
	}
	t.forget()
	if rollback {
		// The context must be context.Background() for a correct test cleanup.
		if _, err := st.tx.ExecContext(context.Background(), st.savepoint.Rollback(t.id)); err != nil {
			return err
		}
		// The rollback keeps the savepoint, so the release ends it.
		_, err := st.tx.ExecContext(context.Background(), st.savepoint.Release(t.id))
		return err
	}
	_, err := st.tx.ExecContext(context.Background(), st.savepoint.Release(t.id))
	if err != nil {
		// The release fails and the rollback works only in a transaction
		// that a failed statement aborted.
		if _, rbErr := st.tx.ExecContext(context.Background(), st.savepoint.Rollback(t.id)); rbErr == nil {
			t.aborted = true
			_, _ = st.tx.ExecContext(context.Background(), st.savepoint.Release(t.id))
		}
	}
	return err
}

// forget marks the transaction as ended without a statement, so a later call
// to end has no effect. The caller holds st.mu. Before the call, t.started
// is true.
func (t *saveTx) forget() {
	t.started = false
	t.c.st.active = nil
	close(t.ended)
}

// stmt wraps a prepared statement.
type stmt struct {
	st   *sql.Stmt
	c    *conn
	text string
}

func (s *stmt) Close() error  { return s.st.Close() }
func (s *stmt) NumInput() int { return -1 }
func (s *stmt) Exec(args []driver.Value) (driver.Result, error) {
	return s.exec(context.Background(), mapValues(args))
}

func (s *stmt) Query(args []driver.Value) (driver.Rows, error) {
	return s.query(context.Background(), mapValues(args))
}

func (s *stmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	return s.exec(ctx, mapNamedArgs(args))
}

func (s *stmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	return s.query(ctx, mapNamedArgs(args))
}

func (s *stmt) exec(ctx context.Context, args []any) (driver.Result, error) {
	if err := s.c.end.err(); err != nil {
		return nil, err
	}
	if s.c.lost != nil {
		return nil, s.c.runLost(ctx, OpExec, s.text, args)
	}
	if handled, err := s.c.control(ctx, s.text); handled {
		return driver.RowsAffected(0), err
	}
	op := s.c.op(ctx, OpExec, s.text, args, s.st)
	defer op.release()
	return s.c.st.exec(ctx, op)
}

func (s *stmt) query(ctx context.Context, args []any) (driver.Rows, error) {
	if err := s.c.end.err(); err != nil {
		return nil, err
	}
	if s.c.lost != nil {
		return nil, s.c.runLost(ctx, OpQuery, s.text, args)
	}
	if handled, err := s.c.control(ctx, s.text); handled {
		if err != nil {
			return nil, err
		}
		return emptyRows(), nil
	}
	op := s.c.op(ctx, OpQuery, s.text, args, s.st)
	defer op.release()
	return s.c.st.query(ctx, op)
}

func mapNamedArgs(args []driver.NamedValue) []any {
	res := make([]any, len(args))
	for i := range args {
		if args[i].Name != "" {
			res[i] = sql.Named(args[i].Name, args[i].Value)
		} else {
			res[i] = args[i].Value
		}
	}
	return res
}

func mapValues(args []driver.Value) []any {
	res := make([]any, len(args))
	for i := range args {
		res[i] = args[i]
	}
	return res
}

// rows buffers the result set that QueryContext returns. The values of all
// rows are in 1 slice, in the order of the rows.
type rows struct {
	cells    []driver.Value
	n        int // the number of rows
	pos      int
	cols     []string
	colTypes []*sql.ColumnType
}

func (r *rows) Next(dest []driver.Value) error {
	r.pos++
	if r.pos > r.n {
		return io.EOF
	}
	w := len(r.cols)
	copy(dest, r.cells[(r.pos-1)*w:r.pos*w])
	return nil
}

func (r *rows) read(rs *sql.Rows) error {
	var err error
	r.cols, err = rs.Columns()
	if err != nil {
		return err
	}
	r.colTypes, err = rs.ColumnTypes()
	if err != nil {
		return err
	}
	// Scan writes each row into values through ptrs. Both slices serve all
	// rows. A scan into *any copies a []byte value, so the next scan does not
	// change the values of the rows before it.
	values := make([]any, len(r.cols))
	ptrs := make([]any, len(r.cols))
	for i := range values {
		ptrs[i] = &values[i]
	}
	for rs.Next() {
		if err = rs.Scan(ptrs...); err != nil {
			return err
		}
		for _, v := range values {
			r.cells = append(r.cells, v)
		}
		r.n++
	}
	return rs.Err()
}

type rowSets struct {
	sets []*rows
	pos  int
	// first and firstPtr hold the first result set, so a result with 1 set
	// needs 1 allocation.
	first    rows
	firstPtr [1]*rows
}

func (rs *rowSets) Columns() []string { return rs.sets[rs.pos].cols }
func (rs *rowSets) ColumnTypeDatabaseTypeName(index int) string {
	return rs.sets[rs.pos].colTypes[index].DatabaseTypeName()
}

func (rs *rowSets) ColumnTypeScanType(index int) reflect.Type {
	return rs.sets[rs.pos].colTypes[index].ScanType()
}
func (rs *rowSets) Close() error                   { return nil }
func (rs *rowSets) Next(dest []driver.Value) error { return rs.sets[rs.pos].Next(dest) }
func (rs *rowSets) HasNextResultSet() bool         { return rs.pos+1 < len(rs.sets) }
func (rs *rowSets) NextResultSet() error {
	if !rs.HasNextResultSet() {
		return io.EOF
	}
	rs.pos++
	return nil
}

func buildRows(r *sql.Rows) (*rowSets, error) {
	set := &rowSets{}
	if err := set.first.read(r); err != nil {
		return set, err
	}
	set.firstPtr[0] = &set.first
	set.sets = set.firstPtr[:]
	for r.NextResultSet() {
		rss := &rows{}
		if err := rss.read(r); err != nil {
			return set, err
		}
		set.sets = append(set.sets, rss)
	}
	return set, r.Err()
}

type unguardedKey struct{}

// unguarded returns a context for the statements of [Savepoint]. These
// statements must not run in a savepoint of [StatementSavepoints], because
// the release of that savepoint also ends the savepoint of [Savepoint].
func unguarded(ctx context.Context) context.Context {
	return context.WithValue(ctx, unguardedKey{}, true)
}

// isUnguarded reports whether ctx comes from [unguarded].
func isUnguarded(ctx context.Context) bool { return ctx.Value(unguardedKey{}) != nil }

type detachedKey struct{}

// detach returns a context with the values of ctx, without its deadline and
// its cancellation. A value lookup directly on the result of
// [context.WithoutCancel] allocates. Behind the value context on top, package
// context finds the values without an allocation.
func detach(ctx context.Context) context.Context {
	return context.WithValue(context.WithoutCancel(ctx), detachedKey{}, nil)
}

func (rs *rowSets) count() int64 {
	var n int64
	for _, set := range rs.sets {
		n += int64(set.n)
	}
	return n
}

// adopt makes t the transaction that next started, after a chain ended t.
// t keeps its context and its canceled channel, because the caller of t, for
// example database/sql, ends t.
func (t *saveTx) adopt(next *saveTx) {
	st := t.c.st
	st.mu.Lock()
	defer st.mu.Unlock()
	t.id, t.txID, t.seq = next.id, next.txID, next.seq
	t.stack, t.ended, t.started = next.stack, next.ended, next.started
	if st.active == next {
		st.active = t
	}
	// next is no longer in use. A later call to end on next has no effect.
	next.started = false
}

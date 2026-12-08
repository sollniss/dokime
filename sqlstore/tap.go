package sqlstore

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/internal/txwrap"
	"github.com/sollniss/dokime/statement"
)

// This file contains the driver of the databases of [WithCopies]. The driver
// wraps the connections of the real driver. It reports each operation of the
// application to the recorder of the store and runs the operation on the real
// connection. The transactions are the transactions of the database.

// tap holds the recorder and the connections of the database of 1 top-level
// test. The database opens before the store has its recorder, so the
// connections read the recorder for each operation.
type tap struct {
	rec atomic.Pointer[dokime.StatementRecorder]
	// gen is the generation of the database. A restore replaces the database,
	// so it starts a new generation. A connection of an older generation can
	// still use the replaced database, so it closes at the end of its last
	// use.
	gen atomic.Uint64

	mu    sync.Mutex
	conns map[*tapConn]struct{}
}

func (t *tap) add(c *tapConn) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.conns == nil {
		t.conns = make(map[*tapConn]struct{})
	}
	t.conns[c] = struct{}{}
}

func (t *tap) remove(c *tapConn) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.conns, c)
}

// closeIdle closes the real connections that the application does not use. A
// copier can then copy or replace the database. The settings of the pool of
// the application do not change. database/sql gets [driver.ErrBadConn] for a
// closed connection and then opens a new connection. closeIdle returns the
// number of the connections that the application uses.
func (t *tap) closeIdle() (busy int) {
	t.mu.Lock()
	conns := slices.Collect(maps.Keys(t.conns))
	t.mu.Unlock()
	for _, c := range conns {
		if c.closeIfIdle() {
			t.remove(c)
		} else {
			busy++
		}
	}
	return busy
}

// renew starts a new generation of the database before a copier replaces the
// database. It closes the idle connections. Each other connection closes at
// the end of its last use.
func (t *tap) renew() {
	t.gen.Add(1)
	t.closeIdle()
}

// tapConnector opens the connections of a database of [WithCopies]. It is also
// the driver of the database, so the store finds the recorder of a *[sql.DB].
type tapConnector struct {
	inner driver.Connector
	tap   *tap
}

var (
	_ driver.Connector = (*tapConnector)(nil)
	_ driver.Driver    = (*tapConnector)(nil)
	_ io.Closer        = (*tapConnector)(nil)
)

func (d *tapConnector) Connect(ctx context.Context) (driver.Conn, error) {
	// Read the generation before the real driver connects. A connection that
	// a restore can replace then never gets the new generation.
	gen := d.tap.gen.Load()
	c, err := d.inner.Connect(ctx)
	if err != nil {
		return nil, err
	}
	tc := &tapConn{inner: c, tap: d.tap, gen: gen}
	d.tap.add(tc)
	return tc, nil
}

func (d *tapConnector) Driver() driver.Driver { return d }

func (d *tapConnector) Open(string) (driver.Conn, error) { return d.Connect(context.Background()) }

func (d *tapConnector) Close() error {
	if c, ok := d.inner.(io.Closer); ok {
		return c.Close()
	}
	return nil
}

// innerConnector returns the [driver.Connector] of the registered driver for
// the DSN.
func innerConnector(driverName, dsn string) (driver.Connector, error) {
	probe, err := sql.Open(driverName, dsn)
	if err != nil {
		return nil, err
	}
	drv := probe.Driver()
	if err = probe.Close(); err != nil {
		return nil, err
	}
	if dc, ok := drv.(driver.DriverContext); ok {
		return dc.OpenConnector(dsn)
	}
	return dsnConnector{dsn: dsn, driver: drv}, nil
}

// dsnConnector is the [driver.Connector] of a driver without
// [driver.DriverContext].
type dsnConnector struct {
	dsn    string
	driver driver.Driver
}

func (c dsnConnector) Connect(context.Context) (driver.Conn, error) { return c.driver.Open(c.dsn) }
func (c dsnConnector) Driver() driver.Driver                        { return c.driver }

// tapConn is 1 connection of a database of [WithCopies]. database/sql uses a
// connection in 1 goroutine at a time. [tap.closeIdle] can close the
// connection from another goroutine. So the mutex of the connection guards
// the fields that closeIdle reads.
type tapConn struct {
	inner driver.Conn
	tap   *tap
	// gen is the generation of the database of the connection.
	gen uint64
	// rec is the recorder of the tracker of the transaction.
	rec  *dokime.StatementRecorder
	conn *dokime.StoreConn

	mu sync.Mutex
	// closed is true after the connection closed the real connection.
	closed bool
	// uses is the number of the operations that run, the open transaction,
	// and the open rows of the connection. closeIdle does not close a
	// connection that has uses.
	uses int
}

func (c *tapConn) Close() error {
	c.tap.remove(c)
	return c.closeInner()
}

// IsValid and ResetSession hold the lock while they call the real connection,
// so closeIdle does not close the real connection during the call.
func (c *tapConn) IsValid() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return false
	}
	if v, ok := c.inner.(driver.Validator); ok {
		return v.IsValid()
	}
	return true
}

func (c *tapConn) ResetSession(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return driver.ErrBadConn
	}
	if r, ok := c.inner.(driver.SessionResetter); ok {
		return r.ResetSession(ctx)
	}
	return nil
}

func (c *tapConn) Ping(ctx context.Context) error {
	if err := c.enter(); err != nil {
		return err
	}
	defer c.leave()
	if p, ok := c.inner.(driver.Pinger); ok {
		return p.Ping(ctx)
	}
	return nil
}

// CheckNamedValue uses the check of the real connection. Without that check,
// database/sql uses its default check.
func (c *tapConn) CheckNamedValue(nv *driver.NamedValue) error {
	if nvc, ok := c.inner.(driver.NamedValueChecker); ok {
		return nvc.CheckNamedValue(nv)
	}
	return driver.ErrSkip
}

func (c *tapConn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}

// BeginTx starts a use of the connection that the end of the transaction
// ends.
func (c *tapConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if err := c.enter(); err != nil {
		return nil, err
	}
	op, err := c.start(ctx, "", &beginStatement, nil, nil)
	if err != nil {
		c.leave()
		return nil, err
	}
	tx, err := c.beginInner(ctx, opts)
	if err = c.finish(ctx, op, -1, err, nil); err != nil {
		if tx != nil {
			// A rule failed the BEGIN after it ran.
			_ = tx.Rollback()
		}
		c.leave()
		return nil, err
	}
	return &tapTx{inner: tx, c: c, ctx: context.WithoutCancel(ctx)}, nil
}

var (
	_ driver.Conn               = (*tapConn)(nil)
	_ driver.ConnBeginTx        = (*tapConn)(nil)
	_ driver.ConnPrepareContext = (*tapConn)(nil)
	_ driver.ExecerContext      = (*tapConn)(nil)
	_ driver.QueryerContext     = (*tapConn)(nil)
	_ driver.Pinger             = (*tapConn)(nil)
	_ driver.NamedValueChecker  = (*tapConn)(nil)
	_ driver.SessionResetter    = (*tapConn)(nil)
	_ driver.Validator          = (*tapConn)(nil)
)

func (c *tapConn) Prepare(query string) (driver.Stmt, error) {
	return c.PrepareContext(context.Background(), query)
}

// The statements of the operations without SQL text.
//
//nolint:gochecknoglobals // Read-only values.
var (
	beginStatement    = opStatements[txwrap.OpBegin]
	commitStatement   = opStatements[txwrap.OpCommit]
	rollbackStatement = opStatements[txwrap.OpRollback]
)

func (c *tapConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	if err := c.enter(); err != nil {
		return nil, err
	}
	defer c.leave()
	stmt, err := c.prepareInner(ctx, query)
	if err != nil {
		return nil, err
	}
	return &tapStmt{inner: stmt, c: c, query: query}, nil
}

// ExecContext returns [driver.ErrSkip] for a real connection that runs a
// statement only as a prepared statement. database/sql then prepares the
// statement on this connection. The [tapStmt] records the statement.
func (c *tapConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if !c.execs() {
		return nil, driver.ErrSkip
	}
	return c.exec(ctx, query, args, func() (driver.Result, error) { return c.execInner(ctx, query, args) })
}

// QueryContext returns [driver.ErrSkip] for a real connection that runs a
// query only as a prepared statement, as [tapConn.ExecContext] does.
func (c *tapConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if !c.queries() {
		return nil, driver.ErrSkip
	}
	return c.query(ctx, query, args, func() (driver.Rows, driver.Stmt, error) {
		return c.queryInner(ctx, query, args)
	})
}

// enter starts a use of the connection. It returns [driver.ErrBadConn] for a
// closed connection, so database/sql uses another connection. An idle
// connection of an older generation closes.
func (c *tapConn) enter() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.uses == 0 && c.stale() {
		_ = c.closeLocked()
	}
	if c.closed {
		return driver.ErrBadConn
	}
	c.uses++
	return nil
}

// leave ends a use of the connection that a call to enter started. After the last use,
// a connection of an older generation closes.
func (c *tapConn) leave() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.uses--
	if c.uses == 0 && c.stale() {
		_ = c.closeLocked()
	}
}

// stale reports whether the connection is of an older generation of the
// database.
func (c *tapConn) stale() bool { return c.gen != c.tap.gen.Load() }

func (c *tapConn) isClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

// closeInner closes the real connection. Only the first call has an effect.
func (c *tapConn) closeInner() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closeLocked()
}

// closeLocked is closeInner for a caller that holds the lock of the
// connection.
func (c *tapConn) closeLocked() error {
	if c.closed {
		return nil
	}
	c.closed = true
	return c.inner.Close()
}

// closeIfIdle closes the real connection of a connection without a use. It
// reports whether the connection closed the real connection.
func (c *tapConn) closeIfIdle() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.uses == 0 {
		_ = c.closeLocked()
	}
	return c.closed
}

// storeConn returns the tracker of the transaction of the connection, or nil
// while the store has no recorder.
func (c *tapConn) storeConn() *dokime.StoreConn {
	rec := c.tap.rec.Load()
	if rec != c.rec {
		c.rec, c.conn = rec, nil
		if rec != nil {
			c.conn = rec.Conn()
		}
	}
	return c.conn
}

// tapTx is a transaction of the application on a [tapConn].
type tapTx struct {
	inner driver.Tx
	c     *tapConn
	// ctx is the context of the BEGIN without its cancellation. A COMMIT has
	// no context of its own. The session of the transaction is in ctx.
	ctx context.Context //nolint:containedctx // See the comment of the field.
}

func (t *tapTx) Commit() error   { return t.end(&commitStatement, t.inner.Commit) }
func (t *tapTx) Rollback() error { return t.end(&rollbackStatement, t.inner.Rollback) }

// end ends the transaction and the use of the connection by the transaction.
// database/sql calls end once for each transaction.
func (t *tapTx) end(st *statement.Statement, run func() error) error {
	defer t.c.leave()
	if t.c.isClosed() {
		return driver.ErrBadConn
	}
	rolledBack := false
	rollback := func() error {
		rolledBack = true
		return t.inner.Rollback()
	}
	op, err := t.c.start(t.ctx, "", st, nil, rollback)
	if err != nil {
		// database/sql ends the transaction also if Commit or Rollback returns
		// an error. So the transaction of the database must end too, else the
		// connection goes back to the pool with an open transaction.
		if !rolledBack && !t.c.isClosed() {
			_ = rollback()
		}
		return err
	}
	return t.c.finish(t.ctx, op, -1, run(), rollback)
}

// start starts 1 operation of the application. fixed is the statement of an
// operation without SQL text, or nil. If the store has no recorder, start
// returns a nil operation. If a rule fails the operation before it runs,
// start ends the operation and returns the error of the rule.
func (c *tapConn) start(
	ctx context.Context, query string, fixed *statement.Statement, args []driver.NamedValue, rollback func() error,
) (*dokime.StatementOp, error) {
	sc := c.storeConn()
	if sc == nil {
		return nil, nil //nolint:nilnil // No recorder: the operation runs without a record.
	}
	var st statement.Statement
	if fixed != nil {
		st = *fixed
	} else {
		st = c.rec.Dialect().Classify(statement.Input{Text: query})
		st.Text = query
	}
	op := sc.Start(ctx, dokime.StatementStart{Statement: st, Args: argValues(args)})
	if err := op.Before(); err != nil {
		c.fail(ctx, op, rollback)
		op.End(dokime.StatementEnd{Err: err})
		return nil, err
	}
	return op, nil
}

// finish ends an operation that ran. It returns the error that the
// application gets. That is the error of the run, or the error of a rule that
// fails the operation after its effect.
func (c *tapConn) finish(
	ctx context.Context, op *dokime.StatementOp, rows int64, err error, rollback func() error,
) error {
	if op == nil {
		return err
	}
	if err == nil {
		if err = op.After(); err != nil {
			c.fail(ctx, op, rollback)
		}
	}
	if err != nil && !op.Injected() {
		rows = -1
	}
	op.End(statementEnd(rows, err))
	return err
}

// statementEnd returns the end of an operation. A negative rows means that
// the driver did not report the number of rows.
func statementEnd(rows int64, err error) dokime.StatementEnd {
	return dokime.StatementEnd{Rows: rows, RowsKnown: rows >= 0, Err: err}
}

// fail gives the database the state after the injected error of the
// operation. rollback rolls back the transaction of a COMMIT or a ROLLBACK of
// [sql.Tx]. It is nil for a statement with SQL text.
func (c *tapConn) fail(ctx context.Context, op *dokime.StatementOp, rollback func() error) {
	ctx = context.WithoutCancel(ctx)
	_ = op.Repair(dokime.TxRepair{
		Abort: func(stmt string) error {
			// The statement fails on purpose.
			if _, err := c.execInner(ctx, stmt, nil); errors.Is(err, driver.ErrBadConn) {
				return err
			}
			return nil
		},
		Rollback: func() error {
			if rollback != nil {
				return rollback()
			}
			_, err := c.execInner(ctx, verbRollback, nil)
			return err
		},
	})
	if op.Fault() == dokime.FaultConnLost {
		// After a real loss, the driver cannot use the connection. database/sql
		// asks IsValid and then opens a new connection.
		_ = c.closeInner()
	}
}

// beginInner begins a transaction on the real connection, as database/sql
// does.
func (c *tapConn) beginInner(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if b, ok := c.inner.(driver.ConnBeginTx); ok {
		return b.BeginTx(ctx, opts)
	}
	if opts.Isolation != driver.IsolationLevel(sql.LevelDefault) {
		return nil, errors.New("sql: driver does not support non-default isolation level")
	}
	if opts.ReadOnly {
		return nil, errors.New("sql: driver does not support read-only transactions")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	tx, err := c.inner.Begin() //nolint:staticcheck // The driver has only this method.
	if err == nil && ctx.Err() != nil {
		_ = tx.Rollback()
		return nil, ctx.Err()
	}
	return tx, err
}

// prepareInner prepares a statement on the real connection, as database/sql
// does.
func (c *tapConn) prepareInner(ctx context.Context, query string) (driver.Stmt, error) {
	if p, ok := c.inner.(driver.ConnPrepareContext); ok {
		return p.PrepareContext(ctx, query)
	}
	stmt, err := c.inner.Prepare(query)
	if err == nil && ctx.Err() != nil {
		_ = stmt.Close()
		return nil, ctx.Err()
	}
	return stmt, err
}

// execs reports whether the real connection runs a statement without a
// prepared statement.
func (c *tapConn) execs() bool {
	if _, ok := c.inner.(driver.ExecerContext); ok {
		return true
	}
	_, ok := c.inner.(driver.Execer) //nolint:staticcheck // Old drivers have only this interface.
	return ok
}

// exec records 1 statement without rows and runs it with run.
func (c *tapConn) exec(
	ctx context.Context, query string, args []driver.NamedValue, run func() (driver.Result, error),
) (driver.Result, error) {
	if err := c.enter(); err != nil {
		return nil, err
	}
	defer c.leave()
	op, err := c.start(ctx, query, nil, args, nil)
	if err != nil {
		return nil, err
	}
	res, err := run()
	rows := int64(-1)
	if err == nil && res != nil {
		if n, rowsErr := res.RowsAffected(); rowsErr == nil {
			rows = n
		}
	}
	if err = c.finish(ctx, op, rows, err, nil); err != nil {
		return nil, err
	}
	return res, nil
}

// execInner runs a statement on the real connection. A driver can return
// [driver.ErrSkip] for a statement that it runs only as a prepared statement.
// execInner then prepares the statement, as database/sql does.
func (c *tapConn) execInner(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	var res driver.Result
	err := driver.ErrSkip
	switch e := c.inner.(type) {
	case driver.ExecerContext:
		res, err = e.ExecContext(ctx, query, args)
	case driver.Execer: //nolint:staticcheck // Old drivers have only this interface.
		var vals []driver.Value
		if vals, err = plainValues(args); err == nil {
			res, err = e.Exec(query, vals)
		}
	}
	if !errors.Is(err, driver.ErrSkip) {
		return res, err
	}
	stmt, err := c.prepareInner(ctx, query)
	if err != nil {
		return nil, err
	}
	defer stmt.Close()
	if err = checkNumInput(stmt, args); err != nil {
		return nil, err
	}
	return stmtExec(ctx, stmt, args)
}

func (c *tapConn) queries() bool {
	if _, ok := c.inner.(driver.QueryerContext); ok {
		return true
	}
	_, ok := c.inner.(driver.Queryer) //nolint:staticcheck // Old drivers have only this interface.
	return ok
}

// query records 1 statement with rows and runs it with run. The record ends
// when the application read or closed the rows. run can return a prepared
// statement that closes with the rows. The open rows are a use of the
// connection, which ends when the rows close.
func (c *tapConn) query(
	ctx context.Context, query string, args []driver.NamedValue, run func() (driver.Rows, driver.Stmt, error),
) (driver.Rows, error) {
	if err := c.enter(); err != nil {
		return nil, err
	}
	op, err := c.start(ctx, query, nil, args, nil)
	if err != nil {
		c.leave()
		return nil, err
	}
	rows, stmt, err := run()
	if err == nil && op != nil && op.FailsAfter() {
		// The rule fails the query after its effect, so the application does
		// not get the rows.
		err = closeRows(rows, stmt)
	}
	if err != nil || (op != nil && op.FailsAfter()) {
		c.leave()
		return nil, c.finish(ctx, op, -1, err, nil)
	}
	return &tapRows{inner: rows, stmt: stmt, op: op, c: c}, nil
}

func closeRows(rows driver.Rows, stmt driver.Stmt) error {
	err := rows.Close()
	if stmt != nil {
		err = errors.Join(err, stmt.Close())
	}
	return err
}

// queryInner runs a query on the real connection, as [tapConn.execInner] runs
// a statement. If it prepared the query, it returns the prepared statement.
func (c *tapConn) queryInner(
	ctx context.Context, query string, args []driver.NamedValue,
) (driver.Rows, driver.Stmt, error) {
	var rows driver.Rows
	err := driver.ErrSkip
	switch q := c.inner.(type) {
	case driver.QueryerContext:
		rows, err = q.QueryContext(ctx, query, args)
	case driver.Queryer: //nolint:staticcheck // Old drivers have only this interface.
		var vals []driver.Value
		if vals, err = plainValues(args); err == nil {
			rows, err = q.Query(query, vals)
		}
	}
	if !errors.Is(err, driver.ErrSkip) {
		return rows, nil, err
	}
	stmt, err := c.prepareInner(ctx, query)
	if err != nil {
		return nil, nil, err
	}
	if err = checkNumInput(stmt, args); err == nil {
		rows, err = stmtQuery(ctx, stmt, args)
	}
	if err != nil {
		_ = stmt.Close()
		return nil, nil, err
	}
	return rows, stmt, nil
}

// checkNumInput checks the number of the arguments of a prepared statement,
// as database/sql does.
func checkNumInput(stmt driver.Stmt, args []driver.NamedValue) error {
	if want := stmt.NumInput(); want >= 0 && want != len(args) {
		return fmt.Errorf("sql: expected %d arguments, got %d", want, len(args))
	}
	return nil
}

func stmtExec(ctx context.Context, stmt driver.Stmt, args []driver.NamedValue) (driver.Result, error) {
	if s, ok := stmt.(driver.StmtExecContext); ok {
		return s.ExecContext(ctx, args)
	}
	vals, err := plainValues(args)
	if err != nil {
		return nil, err
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	return stmt.Exec(vals) //nolint:staticcheck // The driver has only this method.
}

func stmtQuery(ctx context.Context, stmt driver.Stmt, args []driver.NamedValue) (driver.Rows, error) {
	if s, ok := stmt.(driver.StmtQueryContext); ok {
		return s.QueryContext(ctx, args)
	}
	vals, err := plainValues(args)
	if err != nil {
		return nil, err
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	return stmt.Query(vals) //nolint:staticcheck // The driver has only this method.
}

// plainValues returns the values of the arguments for a driver without named
// arguments.
func plainValues(args []driver.NamedValue) ([]driver.Value, error) {
	vals := make([]driver.Value, len(args))
	for i, a := range args {
		if a.Name != "" {
			return nil, errors.New("sql: driver does not support the use of Named Parameters")
		}
		vals[i] = a.Value
	}
	return vals, nil
}

// argValues returns the values of the arguments for the record of a call.
func argValues(args []driver.NamedValue) []any {
	if len(args) == 0 {
		return nil
	}
	vals := make([]any, len(args))
	for i, a := range args {
		vals[i] = a.Value
	}
	return vals
}

// tapStmt is a prepared statement of a [tapConn].
type tapStmt struct {
	inner driver.Stmt
	c     *tapConn
	query string
}

var (
	_ driver.StmtExecContext   = (*tapStmt)(nil)
	_ driver.StmtQueryContext  = (*tapStmt)(nil)
	_ driver.NamedValueChecker = (*tapStmt)(nil)
)

// Close closes the statement. database/sql can close the statement of an idle
// connection, so Close is a use of the connection. The statement of a closed
// connection closed with the connection.
func (s *tapStmt) Close() error {
	if s.c.enter() != nil {
		// The closed connection has no statements.
		return nil
	}
	defer s.c.leave()
	return s.inner.Close()
}
func (s *tapStmt) NumInput() int { return s.inner.NumInput() }

func (s *tapStmt) Exec(args []driver.Value) (driver.Result, error) {
	return s.ExecContext(context.Background(), namedValues(args))
}

func (s *tapStmt) Query(args []driver.Value) (driver.Rows, error) {
	return s.QueryContext(context.Background(), namedValues(args))
}

func (s *tapStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	return s.c.exec(ctx, s.query, args, func() (driver.Result, error) { return stmtExec(ctx, s.inner, args) })
}

func (s *tapStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	return s.c.query(ctx, s.query, args, func() (driver.Rows, driver.Stmt, error) {
		rows, err := stmtQuery(ctx, s.inner, args)
		return rows, nil, err
	})
}

// CheckNamedValue uses the checks of the real driver in the order of
// database/sql: the statement, the connection, and then the
// [driver.ColumnConverter] of the statement. Without these checks, database/sql uses its default
// check.
func (s *tapStmt) CheckNamedValue(nv *driver.NamedValue) error {
	if nvc, ok := s.inner.(driver.NamedValueChecker); ok {
		return nvc.CheckNamedValue(nv)
	}
	if nvc, ok := s.c.inner.(driver.NamedValueChecker); ok {
		return nvc.CheckNamedValue(nv)
	}
	cc, ok := s.inner.(driver.ColumnConverter) //nolint:staticcheck // Old drivers have only this interface.
	if !ok || nv.Ordinal > s.inner.NumInput() {
		return driver.ErrSkip
	}
	if vr, isValuer := nv.Value.(driver.Valuer); isValuer {
		v, err := vr.Value()
		if err != nil {
			return err
		}
		nv.Value = v
	}
	v, err := cc.ColumnConverter(nv.Ordinal - 1).ConvertValue(nv.Value)
	if err != nil {
		return err
	}
	if !driver.IsValue(v) {
		return fmt.Errorf("driver ColumnConverter error converted %T to unsupported type %T", nv.Value, v)
	}
	nv.Value = v
	return nil
}

// tapRows are the rows of a query of a [tapConn]. It counts the rows that the
// application reads and ends the record of the query.
//
// tapRows has all optional methods of [driver.Rows]. For a method that the
// real rows do not have, it returns the result that database/sql uses for
// rows without the method.
type tapRows struct {
	inner driver.Rows
	// stmt is the prepared statement of the query, or nil. It closes with the
	// rows.
	stmt driver.Stmt
	// op is the record of the query, or nil.
	op *dokime.StatementOp
	n  int64
	c  *tapConn
}

var (
	_ driver.RowsNextResultSet              = (*tapRows)(nil)
	_ driver.RowsColumnTypeScanType         = (*tapRows)(nil)
	_ driver.RowsColumnTypeDatabaseTypeName = (*tapRows)(nil)
	_ driver.RowsColumnTypeLength           = (*tapRows)(nil)
	_ driver.RowsColumnTypeNullable         = (*tapRows)(nil)
	_ driver.RowsColumnTypePrecisionScale   = (*tapRows)(nil)
)

func (r *tapRows) Columns() []string { return r.inner.Columns() }

// Close ends the use of the connection by the rows. database/sql calls Close
// once for each rows.
func (r *tapRows) Close() error {
	err := closeRows(r.inner, r.stmt)
	r.end(nil)
	r.c.leave()
	return err
}

func (r *tapRows) Next(dest []driver.Value) error {
	err := r.inner.Next(dest)
	switch {
	case err == nil:
		r.n++
	case errors.Is(err, io.EOF):
		if !r.HasNextResultSet() {
			r.end(nil)
		}
	default:
		r.end(err)
	}
	return err
}

func (r *tapRows) HasNextResultSet() bool {
	if n, ok := r.inner.(driver.RowsNextResultSet); ok {
		return n.HasNextResultSet()
	}
	return false
}

func (r *tapRows) NextResultSet() error {
	if n, ok := r.inner.(driver.RowsNextResultSet); ok {
		return n.NextResultSet()
	}
	return io.EOF
}

func (r *tapRows) ColumnTypeScanType(index int) reflect.Type {
	if t, ok := r.inner.(driver.RowsColumnTypeScanType); ok {
		return t.ColumnTypeScanType(index)
	}
	return reflect.TypeFor[any]()
}

func (r *tapRows) ColumnTypeDatabaseTypeName(index int) string {
	if t, ok := r.inner.(driver.RowsColumnTypeDatabaseTypeName); ok {
		return t.ColumnTypeDatabaseTypeName(index)
	}
	return ""
}

func (r *tapRows) ColumnTypeLength(index int) (length int64, ok bool) {
	if t, isType := r.inner.(driver.RowsColumnTypeLength); isType {
		return t.ColumnTypeLength(index)
	}
	return 0, false
}

func (r *tapRows) ColumnTypeNullable(index int) (nullable, ok bool) {
	if t, isType := r.inner.(driver.RowsColumnTypeNullable); isType {
		return t.ColumnTypeNullable(index)
	}
	return false, false
}

func (r *tapRows) ColumnTypePrecisionScale(index int) (precision, scale int64, ok bool) {
	if t, isType := r.inner.(driver.RowsColumnTypePrecisionScale); isType {
		return t.ColumnTypePrecisionScale(index)
	}
	return 0, 0, false
}

// end ends the record of the query. Only the first call has an effect.
func (r *tapRows) end(err error) {
	if r.op == nil {
		return
	}
	rows := r.n
	if err != nil {
		rows = -1
	}
	r.op.End(statementEnd(rows, err))
	r.op = nil
}

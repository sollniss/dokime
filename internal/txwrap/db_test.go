package txwrap //nolint:testpackage // This internal test must use unexported parts of the driver.

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sollniss/dokime/statement"
)

// fakeDriver is a small in-memory driver for internal tests that need a real
// *[sql.Tx] but no external database. Each query returns 1 row with the
// int64 1. Each Exec affects 1 row.
type fakeDriver struct{}
type fakeConn struct{}
type fakeTx struct{}
type fakeStmt struct{}
type fakeResult struct{}
type fakeRows struct{ done bool }

func (fakeDriver) Open(string) (driver.Conn, error) { return &fakeConn{}, nil }

func (c *fakeConn) Prepare(string) (driver.Stmt, error) { return &fakeStmt{}, nil }
func (c *fakeConn) Close() error                        { return nil }
func (c *fakeConn) Begin() (driver.Tx, error)           { return &fakeTx{}, nil }
func (t *fakeTx) Commit() error                         { return nil }
func (t *fakeTx) Rollback() error                       { return nil }
func (s *fakeStmt) Close() error                        { return nil }
func (s *fakeStmt) NumInput() int                       { return -1 }
func (s *fakeStmt) Exec([]driver.Value) (driver.Result, error) {
	return fakeResult{}, nil
}
func (s *fakeStmt) Query([]driver.Value) (driver.Rows, error) {
	return &fakeRows{}, nil
}

func (fakeResult) LastInsertId() (int64, error) { return 0, nil }
func (fakeResult) RowsAffected() (int64, error) { return 1, nil }
func (r *fakeRows) Columns() []string           { return []string{"n"} }
func (r *fakeRows) Close() error                { return nil }
func (r *fakeRows) Next(dest []driver.Value) error {
	if r.done {
		return io.EOF
	}
	r.done = true
	dest[0] = int64(1)
	return nil
}

//nolint:gochecknoinits // An init function is the normal way to register a driver in Go.
func init() {
	sql.Register("fake", fakeDriver{})
}

// beginFakeTx opens a database on the fake driver and begins a transaction.
func beginFakeTx(t *testing.T) *sql.Tx {
	t.Helper()
	db, err := sql.Open("fake", "")
	if err != nil {
		t.Fatalf("open fake db: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := db.Close(); closeErr != nil {
			t.Errorf("close fake db: %v", closeErr)
		}
	})
	tx, err := db.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() {
		if rbErr := tx.Rollback(); rbErr != nil {
			t.Errorf("rollback: %v", rbErr)
		}
	})
	return tx
}

// checkerConn is a connection of a driver that accepts all argument types, as
// pgx does. It keeps the arguments of the last Exec.
type checkerConn struct {
	fakeConn

	mu   sync.Mutex
	args []driver.NamedValue
}

func (c *checkerConn) CheckNamedValue(*driver.NamedValue) error { return nil }

func (c *checkerConn) ExecContext(_ context.Context, _ string, args []driver.NamedValue) (driver.Result, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.args = args
	return fakeResult{}, nil
}

type checkerDriver struct{ c *checkerConn }

func (d checkerDriver) Open(string) (driver.Conn, error) { return d.c, nil }

func TestCheckNamedValue_InnerDriverGetsOriginalValues(t *testing.T) {
	// database/sql converts the arguments for a driver without its own check.
	// The wrapper must leave the conversion to the driver of the transaction.
	inner := &checkerConn{}
	db := sql.OpenDB(driverConnector{checkerDriver{inner}})
	t.Cleanup(func() { _ = db.Close() })
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	wrapped, _, err := WrapTx(tx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = wrapped.Close() })

	tags := []string{"a", "b"}
	if _, err = wrapped.ExecContext(t.Context(), "INSERT x", tags, 2*time.Second); err != nil {
		t.Fatalf("Exec: %v", err)
	}
	inner.mu.Lock()
	defer inner.mu.Unlock()
	if len(inner.args) != 2 {
		t.Fatalf("the driver got %d arguments, want 2", len(inner.args))
	}
	if got, ok := inner.args[0].Value.([]string); !ok || !slices.Equal(got, tags) {
		t.Errorf("argument 1: got %#v, want %#v", inner.args[0].Value, tags)
	}
	if got := inner.args[1].Value; got != 2*time.Second {
		t.Errorf("argument 2: got %#v, want a time.Duration", got)
	}
}

// driverConnector is the [driver.Connector] of a driver value.
type driverConnector struct{ d driver.Driver }

func (c driverConnector) Connect(context.Context) (driver.Conn, error) { return c.d.Open("") }
func (c driverConnector) Driver() driver.Driver                        { return c.d }

func TestStmt_MethodsWithoutContextRunOnTransaction(t *testing.T) {
	// database/sql calls the methods with a context. The driver interface
	// still needs the methods without one.
	tx := beginFakeTx(t)
	c := &conn{st: &state{tx: tx, savepoint: &defaultSavepoint{}}}
	st, err := c.Prepare(`SELECT 1`)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if n := st.NumInput(); n != -1 {
		t.Errorf("NumInput: want -1, got %d", n)
	}

	res, err := st.Exec(nil) //nolint:staticcheck // The test calls the method without context on purpose.
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if n, raErr := res.RowsAffected(); raErr != nil || n != 1 {
		t.Errorf("RowsAffected: %d, %v, want 1", n, raErr)
	}

	rows, err := st.Query(nil) //nolint:staticcheck // The test calls the method without context on purpose.
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	dest := make([]driver.Value, 1)
	if err = rows.Next(dest); err != nil || dest[0] != int64(1) {
		t.Errorf("first row: %v, %v, want 1", dest[0], err)
	}
	if err = rows.Next(dest); !errors.Is(err, io.EOF) {
		t.Errorf("second row: %v, want io.EOF", err)
	}
	if err = rows.Close(); err != nil {
		t.Fatalf("rows.Close: %v", err)
	}
	if err = st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestStmt_ClosedStatementFailsQuery(t *testing.T) {
	tx := beginFakeTx(t)
	sqlStmt, err := tx.Prepare(`SELECT 1`)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	s := &stmt{st: sqlStmt, c: &conn{st: &state{tx: tx}}}
	if err = sqlStmt.Close(); err != nil { //nolint:sqlclosecheck // The test closes the statement on purpose.
		t.Fatalf("close stmt: %v", err)
	}
	if _, err = s.Query([]driver.Value{}); err == nil {
		t.Error("stmt.Query on closed stmt: want error, got nil")
	}
	if _, err = s.QueryContext(t.Context(), []driver.NamedValue{}); err == nil {
		t.Error("stmt.QueryContext on closed stmt: want error, got nil")
	}
}

func TestSavepoint_RollbackReturnsErrorOnce(t *testing.T) {
	db, err := sql.Open("fake", "")
	if err != nil {
		t.Fatalf("open fake db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	tx, err := db.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	wrapped, sp, err := WrapTx(tx)
	if err != nil {
		t.Fatalf("WrapTx: %v", err)
	}
	rollback, err := Savepoint(t.Context(), wrapped, sp)
	if err != nil {
		t.Fatalf("Savepoint: %v", err)
	}

	// After the end of the wrapped transaction, every later statement fails,
	// as with a database error during the rollback.
	if err = tx.Rollback(); err != nil {
		t.Fatalf("rollback of the wrapped tx: %v", err)
	}
	if rbErr := rollback(); rbErr == nil {
		t.Fatal("rollback on a closed DB must return the error")
	}
	if rbErr := rollback(); rbErr != nil {
		t.Fatalf("second rollback call must be a no-op, got: %v", rbErr)
	}
}

// savepointDriver is a fake driver with the savepoint stack of Postgres. A
// statement that names a missing savepoint fails and aborts the transaction.
// In an aborted transaction, only ROLLBACK TO a known savepoint works.
type savepointDriver struct{}

// savepointConn is a connection of savepointDriver. It keeps the open
// savepoints and the log of all statements.
type savepointConn struct {
	mu      sync.Mutex
	stack   []string
	aborted bool
	log     []string
}

var savepointConns sync.Map //nolint:gochecknoglobals // The driver registry is global.

func (savepointDriver) Open(name string) (driver.Conn, error) {
	c, _ := savepointConns.LoadOrStore(name, &savepointConn{})
	return c.(*savepointConn), nil
}

func (c *savepointConn) Prepare(query string) (driver.Stmt, error) {
	return &savepointStmt{c: c, query: query}, nil
}
func (c *savepointConn) Close() error              { return nil }
func (c *savepointConn) Begin() (driver.Tx, error) { return abortTx{}, nil }

func (c *savepointConn) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	if err := c.run(query); err != nil {
		return nil, err
	}
	return fakeResult{}, nil
}

func (c *savepointConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	if err := c.run(query); err != nil {
		return nil, err
	}
	return &fakeRows{}, nil
}

func (c *savepointConn) find(name string) int {
	for i, s := range slices.Backward(c.stack) {
		if s == name {
			return i
		}
	}
	return -1
}

func (c *savepointConn) run(query string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.log = append(c.log, query)
	switch {
	case strings.HasPrefix(query, "ROLLBACK TO SAVEPOINT "):
		i := c.find(strings.TrimPrefix(query, "ROLLBACK TO SAVEPOINT "))
		if i < 0 {
			c.aborted = true
			return errors.New("savepoint does not exist: " + query)
		}
		c.stack = c.stack[:i+1]
		c.aborted = false
		return nil
	case c.aborted:
		return errAborted
	case strings.HasPrefix(query, "SAVEPOINT "):
		c.stack = append(c.stack, strings.TrimPrefix(query, "SAVEPOINT "))
	case strings.HasPrefix(query, "RELEASE SAVEPOINT "):
		i := c.find(strings.TrimPrefix(query, "RELEASE SAVEPOINT "))
		if i < 0 {
			c.aborted = true
			return errors.New("savepoint does not exist: " + query)
		}
		c.stack = c.stack[:i]
	}
	return nil
}

type savepointStmt struct {
	c     *savepointConn
	query string
}

func (s *savepointStmt) Close() error  { return nil }
func (s *savepointStmt) NumInput() int { return -1 }
func (s *savepointStmt) Exec([]driver.Value) (driver.Result, error) {
	return s.c.ExecContext(context.Background(), s.query, nil)
}

func (s *savepointStmt) Query([]driver.Value) (driver.Rows, error) {
	return s.c.QueryContext(context.Background(), s.query, nil)
}

//nolint:gochecknoinits // An init function is the normal way to register a driver in Go.
func init() {
	sql.Register("txwrap-savepoints", savepointDriver{})
}

// openSavepointDB wraps a transaction on a new savepointDriver database.
func openSavepointDB(t *testing.T, opts ...WrapOption) (*sql.DB, *savepointConn) {
	t.Helper()
	// The driver keys its connections by the test name. With -count, the next
	// run of the test must start with a new connection.
	t.Cleanup(func() { savepointConns.Delete(t.Name()) })
	raw, err := sql.Open("txwrap-savepoints", t.Name())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	rootTx, err := raw.Begin()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rootTx.Rollback() })
	db, _, err := WrapTx(rootTx, opts...)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := savepointConns.Load(t.Name())
	return db, c.(*savepointConn)
}

// TestSavepoint_RollbackForgetsNestedOpenTx checks a sub-test that leaves a
// transaction open. The rollback of the sub-test savepoint also ends that
// transaction. A later rollback of the transaction sends no statement for the
// lost savepoint, so the parent test continues.
func TestSavepoint_RollbackForgetsNestedOpenTx(t *testing.T) {
	db, sc := openSavepointDB(t)
	ctx := t.Context()

	// The sub-test starts with its own savepoint.
	rollback, err := Savepoint(ctx, db, nil)
	if err != nil {
		t.Fatal(err)
	}
	// The sub-test begins a transaction and does not end it.
	subCtx, cancel := context.WithCancel(ctx)
	tx, err := db.BeginTx(subCtx, nil)
	if err != nil {
		t.Fatal(err)
	}
	// The cleanup of the sub-test rolls back the sub-test savepoint.
	if err = rollback(); err != nil {
		t.Fatalf("sub-test rollback: %v", err)
	}
	// The context of the transaction ends. Then database/sql rolls the
	// transaction back.
	cancel()
	_ = tx.Rollback()

	if _, err = db.ExecContext(ctx, "INSERT INTO t VALUES (1)"); err != nil {
		t.Errorf("parent statement after the sub-test: %v, want no error\nlog: %q", err, sc.log)
	}
}

// TestControl_CommitAndChainInSQLTx checks COMMIT AND CHAIN in a *[sql.Tx].
// The statement starts the next transaction. Commit ends that transaction.
// After that, no savepoint stays open. A new BeginTx works.
func TestControl_CommitAndChainInSQLTx(t *testing.T) {
	db, sc := openSavepointDB(t, Dialect(statement.Postgres))
	ctx := t.Context()

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.ExecContext(ctx, "COMMIT AND CHAIN"); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	tx2, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("BeginTx after the commit of the chained transaction: %v, want no error\nsavepoints: %q",
			err, sc.stack)
	}
	_ = tx2.Rollback()
}

// TestControl_SQLBeginOverlapsWithoutWaiting checks a BEGIN in the SQL text
// whose statement context ends. The transaction stays open. The package
// database/sql does not know this transaction. A BeginTx on a different
// connection returns an *OverlapError at once.
func TestControl_SQLBeginOverlapsWithoutWaiting(t *testing.T) {
	db, _ := openSavepointDB(t, Dialect(statement.Postgres))
	bg := t.Context()

	conn, err := db.Conn(bg)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	stmtCtx, cancel := context.WithCancel(bg)
	if _, err = conn.ExecContext(stmtCtx, "BEGIN"); err != nil {
		t.Fatal(err)
	}
	cancel() // The statement context ends, but the transaction stays open.

	ctx, stop := context.WithTimeout(bg, 300*time.Millisecond)
	defer stop()
	_, err = db.BeginTx(ctx, nil)
	if _, ok := errors.AsType[*OverlapError](err); !ok {
		t.Errorf("BeginTx while the SQL transaction is open: got %v, want an *OverlapError", err)
	}
	_, _ = conn.ExecContext(bg, "ROLLBACK")
}

func TestSavepoint_RollbackWorksAfterCloseOfHandle(t *testing.T) {
	wrapped, sp, err := WrapTx(beginFakeTx(t))
	if err != nil {
		t.Fatalf("WrapTx: %v", err)
	}
	rollback, err := Savepoint(t.Context(), wrapped, sp)
	if err != nil {
		t.Fatalf("Savepoint: %v", err)
	}
	// The code closes its database, as an application does when the
	// application stops.
	if err = wrapped.Close(); err != nil {
		t.Fatalf("close wrapped db: %v", err)
	}
	if rbErr := rollback(); rbErr != nil {
		t.Fatalf("rollback after the close of the handle: %v", rbErr)
	}
}

func TestEnd_StatementNamesTheTest(t *testing.T) {
	wrapped, _, err := WrapTx(beginFakeTx(t))
	if err != nil {
		t.Fatalf("WrapTx: %v", err)
	}
	other := Handle(wrapped)
	End(wrapped, "TestOwner")

	ctx := t.Context()
	_, err = wrapped.ExecContext(ctx, "INSERT late")
	if ended, ok := errors.AsType[*EndedError](err); !ok || ended.Owner != "TestOwner" {
		t.Errorf("statement after End: %v, want an *EndedError of TestOwner", err)
	}
	if _, err = other.ExecContext(ctx, "INSERT other"); err != nil {
		t.Errorf("statement on another handle: %v, want no error", err)
	}
}

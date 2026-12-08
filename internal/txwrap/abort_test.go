package txwrap //nolint:testpackage // This internal test must use unexported parts of the driver.

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"time"
)

// abortDriver is an in-memory driver that aborts a transaction after an error,
// as Postgres does. In an aborted transaction, only a ROLLBACK works. The
// driver records the statements.
type abortDriver struct{}

type abortConn struct {
	mu  sync.Mutex
	log []string
	// argTypes holds the type of each argument that the driver got.
	argTypes []string
	failOn   string
	aborted  bool
	// sleep is the statement that waits for wake, "SLEEP" by default. wake
	// ends it with an error, as a cancel request does. The other channel
	// receives a value when the statement starts to wait.
	sleep    string
	wake     chan struct{}
	sleeping chan struct{}
	// encode makes the connection send as pgx does: it calls each
	// [driver.Valuer], checks the context, and then watches it while the
	// statement runs. broken is true after the watch saw the end of the
	// context, which closes the connection of pgx.
	encode bool
	broken bool
}

var errQueryCanceled = errors.New("canceling statement due to user request")

var errAborted = errors.New("current transaction is aborted")

// abortConns maps the name of a database to its connection, so a test can
// read the log.
var abortConns sync.Map //nolint:gochecknoglobals // The driver registry is global.

func (abortDriver) Open(name string) (driver.Conn, error) {
	c, _ := abortConns.LoadOrStore(name, &abortConn{
		sleep: "SLEEP", wake: make(chan struct{}), sleeping: make(chan struct{}, 1),
	})
	return c.(*abortConn), nil
}

func (c *abortConn) Prepare(query string) (driver.Stmt, error) {
	if err := c.run("PREPARE " + query); err != nil {
		return nil, err
	}
	return &abortStmt{c: c, query: query}, nil
}
func (c *abortConn) Close() error { return nil }

// CheckNamedValue records the type of the argument and accepts it, as pgx
// does. database/sql then leaves a [driver.Valuer] to the driver.
func (c *abortConn) CheckNamedValue(nv *driver.NamedValue) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.argTypes = append(c.argTypes, fmt.Sprintf("%T", nv.Value))
	return nil
}
func (c *abortConn) Begin() (driver.Tx, error) { return abortTx{}, nil }

func (c *abortConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	stop, err := c.send(ctx, args)
	if err != nil {
		return nil, err
	}
	defer stop()
	if err = c.run(query); err != nil {
		return nil, err
	}
	return fakeResult{}, nil
}

func (c *abortConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	stop, err := c.send(ctx, args)
	if err != nil {
		return nil, err
	}
	defer stop()
	if err = c.run(query); err != nil {
		return nil, err
	}
	return &fakeRows{}, nil
}

// send starts to send a statement with encode. stop ends the watch of the
// context.
func (c *abortConn) send(ctx context.Context, args []driver.NamedValue) (stop func() bool, err error) {
	if !c.encode {
		return func() bool { return true }, nil
	}
	for _, arg := range args {
		if v, ok := arg.Value.(driver.Valuer); ok {
			if _, err = v.Value(); err != nil {
				return nil, err
			}
		}
	}
	select {
	case <-ctx.Done():
		// pgx reports the statement as safe to retry.
		return nil, driver.ErrBadConn
	default:
	}
	return context.AfterFunc(ctx, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.broken = true
	}), nil
}

func (c *abortConn) run(query string) error {
	if query == c.sleep {
		select {
		case c.sleeping <- struct{}{}:
		default:
		}
		<-c.wake
		c.mu.Lock()
		defer c.mu.Unlock()
		c.log = append(c.log, query)
		c.aborted = true
		return errQueryCanceled
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.log = append(c.log, query)
	switch {
	case strings.HasPrefix(query, "ROLLBACK"):
		c.aborted = false
	case c.aborted:
		return errAborted
	case c.failOn != "" && strings.HasPrefix(query, c.failOn):
		c.aborted = true
		return errors.New("simulated failure for " + query)
	}
	return nil
}

func (c *abortConn) entries() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.log)
}

type abortTx struct{}

func (abortTx) Commit() error   { return nil }
func (abortTx) Rollback() error { return nil }

type abortStmt struct {
	c     *abortConn
	query string
}

func (s *abortStmt) Close() error  { return nil }
func (s *abortStmt) NumInput() int { return -1 }
func (s *abortStmt) Exec([]driver.Value) (driver.Result, error) {
	return s.c.ExecContext(context.Background(), s.query, nil)
}

func (s *abortStmt) Query([]driver.Value) (driver.Rows, error) {
	return s.c.QueryContext(context.Background(), s.query, nil)
}

//nolint:gochecknoinits // An init function is the normal way to register a driver in Go.
func init() {
	sql.Register("abort", abortDriver{})
}

// openAbortDB wraps a transaction on a new abortDriver database.
func openAbortDB(t *testing.T, failOn string, opts ...WrapOption) (*sql.DB, *abortConn) {
	t.Helper()
	// The driver keys its connections by the test name. With -count, the next
	// run of the test must start with a new connection and an empty log.
	t.Cleanup(func() { abortConns.Delete(t.Name()) })
	db, err := sql.Open("abort", t.Name())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	rootTx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rootTx.Rollback() })
	wrapped, _, err := WrapTx(rootTx, opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = wrapped.Close() })
	c, _ := abortConns.Load(t.Name())
	ac := c.(*abortConn)
	ac.failOn = failOn
	return wrapped, ac
}

// cancelWhenSleeping calls cancel when the statement sleep of ac starts to
// wait, so the context ends while the statement runs. ctx is the context that
// cancel ends.
func cancelWhenSleeping(ctx context.Context, ac *abortConn, cancel context.CancelFunc) {
	go func() {
		select {
		case <-ac.sleeping:
			cancel()
		case <-ctx.Done():
		}
	}()
}

func TestStatementSavepoints_ErrorKeepsTransaction(t *testing.T) {
	db, ac := openAbortDB(t, "INSERT bad", StatementSavepoints())
	ctx := t.Context()

	if _, err := db.ExecContext(ctx, "INSERT bad"); err == nil {
		t.Fatal("expected the statement to fail")
	}
	if _, err := db.ExecContext(ctx, "INSERT after"); err != nil {
		t.Fatalf("the statement after the error must work: %v", err)
	}
	var n int
	if err := db.QueryRowContext(ctx, "SELECT 1").Scan(&n); err != nil {
		t.Fatalf("a query after the error must work: %v", err)
	}

	want := []string{
		"SAVEPOINT stmt_1", "INSERT bad", "ROLLBACK TO SAVEPOINT stmt_1", "RELEASE SAVEPOINT stmt_1",
		"SAVEPOINT stmt_2", "INSERT after", "RELEASE SAVEPOINT stmt_2",
		"SAVEPOINT stmt_3", "SELECT 1", "RELEASE SAVEPOINT stmt_3",
	}
	if got := ac.entries(); !slices.Equal(got, want) {
		t.Fatalf("statements:\n got: %q\nwant: %q", got, want)
	}
}

func TestStatementSavepoints_WrapPreparedStatement(t *testing.T) {
	db, ac := openAbortDB(t, "INSERT bad", StatementSavepoints())
	ctx := t.Context()

	st, err := db.PrepareContext(ctx, "INSERT bad")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err = st.ExecContext(ctx); err == nil {
		t.Fatal("expected the statement to fail")
	}
	if _, err = db.ExecContext(ctx, "INSERT after"); err != nil {
		t.Fatalf("the statement after the error must work: %v", err)
	}
	if got := ac.entries(); !slices.Contains(got, "ROLLBACK TO SAVEPOINT stmt_2") {
		t.Fatalf("the prepared statement must run in a savepoint: %q", got)
	}
}

func TestStatementSavepoints_FailedPrepareKeepsTransaction(t *testing.T) {
	db, ac := openAbortDB(t, "PREPARE SELECT bad", StatementSavepoints())
	ctx := t.Context()

	st, err := db.PrepareContext(ctx, "SELECT bad")
	if err == nil {
		defer st.Close()
		t.Fatal("expected the prepare to fail")
	}
	if _, err = db.ExecContext(ctx, "INSERT after"); err != nil {
		t.Fatalf("the statement after the failed prepare must work: %v\n%q", err, ac.entries())
	}
}

func TestStatementSavepoints_SkipInsideTransaction(t *testing.T) {
	db, ac := openAbortDB(t, "", StatementSavepoints())
	ctx := t.Context()

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.ExecContext(ctx, "INSERT in tx"); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// The savepoint of the transaction already isolates its statements.
	want := []string{"SAVEPOINT tx_1", "INSERT in tx", "RELEASE SAVEPOINT tx_1"}
	if got := ac.entries(); !slices.Equal(got, want) {
		t.Fatalf("statements:\n got: %q\nwant: %q", got, want)
	}
}

func TestStatementSavepoints_ErrorOnOtherConnectionKeepsOpenTransaction(t *testing.T) {
	// The transaction of the code holds 1 connection. A statement on another
	// connection is not in that transaction, so it needs its own savepoint.
	db, ac := openAbortDB(t, "INSERT bad", StatementSavepoints())
	ctx := t.Context()

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.ExecContext(ctx, "INSERT bad"); err == nil {
		t.Fatal("expected the statement to fail")
	}
	if _, err = tx.ExecContext(ctx, "INSERT in tx"); err != nil {
		t.Fatalf("the error on the other connection aborted the open transaction: %v", err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}

	want := []string{
		"SAVEPOINT tx_1",
		"SAVEPOINT stmt_2", "INSERT bad", "ROLLBACK TO SAVEPOINT stmt_2", "RELEASE SAVEPOINT stmt_2",
		"INSERT in tx", "RELEASE SAVEPOINT tx_1",
	}
	if got := ac.entries(); !slices.Equal(got, want) {
		t.Fatalf("statements:\n got: %q\nwant: %q", got, want)
	}
}

func TestRollback_ReleasesSavepoint(t *testing.T) {
	// A ROLLBACK TO SAVEPOINT keeps the savepoint. Without the release, each
	// rollback adds 1 level of savepoints below the later statements.
	db, ac := openAbortDB(t, "")
	ctx := t.Context()

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	rollback, err := Savepoint(ctx, db, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = rollback(); err != nil {
		t.Fatal(err)
	}

	got := ac.entries()
	want := []string{"SAVEPOINT tx_1", "ROLLBACK TO SAVEPOINT tx_1", "RELEASE SAVEPOINT tx_1"}
	if len(got) != 6 || !slices.Equal(got[:3], want) {
		t.Fatalf("statements:\n got: %q\nwant: %q and the same for the savepoint of Savepoint", got, want)
	}
	id := strings.TrimPrefix(got[3], "SAVEPOINT ")
	if wantSP := []string{"ROLLBACK TO SAVEPOINT " + id, "RELEASE SAVEPOINT " + id}; !slices.Equal(got[4:], wantSP) {
		t.Fatalf("statements of Savepoint:\n got: %q\nwant: %q", got[3:], wantSP)
	}
}

func TestWrapTx_ErrorAbortsTransaction(t *testing.T) {
	// Without StatementSavepoints, txwrap runs the statement as it is.
	db, _ := openAbortDB(t, "INSERT bad")
	ctx := t.Context()

	if _, err := db.ExecContext(ctx, "INSERT bad"); err == nil {
		t.Fatal("expected the statement to fail")
	}
	if _, err := db.ExecContext(ctx, "INSERT after"); !errors.Is(err, errAborted) {
		t.Fatalf("expected the aborted transaction to fail the statement, got %v", err)
	}
}

func TestCommit_FailedTransactionRollsBack(t *testing.T) {
	// database/sql does not call Rollback after a failed Commit. Commit
	// therefore rolls back itself, so later statements work.
	db, ac := openAbortDB(t, "INSERT bad")
	ctx := t.Context()

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.ExecContext(ctx, "INSERT bad"); err == nil {
		t.Fatal("expected the statement to fail")
	}
	if err = tx.Commit(); !errors.Is(err, errAborted) {
		t.Fatalf("expected the Commit of a failed transaction to fail, got %v", err)
	}
	if _, err = db.ExecContext(ctx, "INSERT after"); err != nil {
		t.Fatalf("the statement after the failed Commit must work: %v", err)
	}

	want := []string{
		"SAVEPOINT tx_1", "INSERT bad", "RELEASE SAVEPOINT tx_1", "ROLLBACK TO SAVEPOINT tx_1",
		"RELEASE SAVEPOINT tx_1", "INSERT after",
	}
	if got := ac.entries(); !slices.Equal(got, want) {
		t.Fatalf("statements:\n got: %q\nwant: %q", got, want)
	}
}

func TestStatementSavepoints_SkipSavepoint(t *testing.T) {
	// The release of a savepoint around the SAVEPOINT of Savepoint also
	// releases that savepoint.
	db, ac := openAbortDB(t, "", StatementSavepoints())

	rollback, err := Savepoint(t.Context(), db, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = rollback(); err != nil {
		t.Fatal(err)
	}
	got := ac.entries()
	if len(got) != 3 || !strings.HasPrefix(got[0], "SAVEPOINT dokime_") ||
		!strings.HasPrefix(got[1], "ROLLBACK TO SAVEPOINT dokime_") ||
		!strings.HasPrefix(got[2], "RELEASE SAVEPOINT dokime_") {
		t.Fatalf("statements: %q, want only the SAVEPOINT, its ROLLBACK, and its RELEASE", got)
	}
}

func TestCancelStatements_CancelsOnServerAndKeepsTransaction(t *testing.T) {
	var wake func()
	var gotCtxErr, gotDBErr error
	db, ac := openAbortDB(t, "", StatementSavepoints(), CancelStatements(
		func(context.Context) error {
			wake()
			return nil
		},
		func(ev CancelEvent) CancelOutcome {
			gotCtxErr, gotDBErr = ev.CtxErr, ev.DBErr
			return CancelOutcome{Err: ev.CtxErr}
		},
	))
	wake = sync.OnceFunc(func() { close(ac.wake) })

	ctx, cancel := context.WithCancel(t.Context())
	cancelWhenSleeping(ctx, ac, cancel)
	if _, err := db.ExecContext(ctx, "SLEEP"); !errors.Is(err, context.Canceled) {
		t.Errorf("error %v, want context.Canceled", err)
	}
	if !errors.Is(gotCtxErr, context.Canceled) || !errors.Is(gotDBErr, errQueryCanceled) {
		t.Errorf("canceled got %v and %v, want the errors of the context and of the database", gotCtxErr, gotDBErr)
	}
	if _, err := db.ExecContext(t.Context(), "INSERT after"); err != nil {
		t.Errorf("the statement after the cancel must work: %v\n%q", err, ac.entries())
	}
}

func TestCancelStatements_ActiveQueryKeepsTransaction(t *testing.T) {
	var wake func()
	db, ac := openAbortDB(t, "", StatementSavepoints(), CancelStatements(
		func(context.Context) error {
			wake()
			return nil
		},
		func(ev CancelEvent) CancelOutcome { return CancelOutcome{Err: ev.CtxErr} },
	))
	ac.sleep = "SELECT 1"
	wake = sync.OnceFunc(func() { close(ac.wake) })

	ctx, cancel := context.WithCancel(t.Context())
	cancelWhenSleeping(ctx, ac, cancel)
	if err := db.QueryRowContext(ctx, ac.sleep).Scan(new(int)); !errors.Is(err, context.Canceled) {
		t.Errorf("error %v, want context.Canceled", err)
	}
	want := []string{"SAVEPOINT stmt_1", ac.sleep, "ROLLBACK TO SAVEPOINT stmt_1", "RELEASE SAVEPOINT stmt_1"}
	if got := ac.entries(); !slices.Equal(got, want) {
		t.Errorf("canceled query: got %q, want %q", got, want)
	}
	if _, err := db.ExecContext(t.Context(), "INSERT after"); err != nil {
		t.Errorf("the statement after the canceled query must work: %v\n%q", err, ac.entries())
	}
}

func TestPing_WaitForActiveStatementEndsWithContext(t *testing.T) {
	db, ac := openAbortDB(t, "", PingConnection(func(context.Context) error {
		t.Error("ping reached the driver while a statement held the root connection")
		return nil
	}))
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = db.ExecContext(t.Context(), ac.sleep)
	}()
	<-ac.sleeping
	defer func() { close(ac.wake); <-done }()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if err := db.PingContext(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("ping waiting for active SQL: %v", err)
	}
}

func TestPing_ChecksLogicalConnectionWithoutSQL(t *testing.T) {
	db, ac := openAbortDB(t, "SAVEPOINT", StatementSavepoints())
	if err := db.PingContext(t.Context()); err != nil {
		t.Fatalf("ping: %v", err)
	}
	c := Conn(db).(driver.Pinger)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := c.Ping(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled ping: %v", err)
	}
	End(db, t.Name())
	var ended *EndedError
	if err := db.PingContext(t.Context()); !errors.As(err, &ended) {
		t.Errorf("ended handle: %v", err)
	}
	if got := ac.entries(); len(got) != 0 {
		t.Errorf("ping sent SQL: %q", got)
	}
}

func TestLoseConnection_LosesTransaction(t *testing.T) {
	db, ac := openAbortDB(t, "")
	errLost := errors.New("lost")
	if err := Intercept(db, func(_ context.Context, op *Op) error {
		if op.Query == "INSERT lost" {
			op.LoseConnection(nil)
			return errLost
		}
		return op.Run()
	}); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.ExecContext(ctx, "INSERT lost"); !errors.Is(err, errLost) {
		t.Fatalf("error %v, want the error of the interceptor", err)
	}
	if _, err = tx.ExecContext(ctx, "INSERT next"); !errors.Is(err, driver.ErrBadConn) {
		t.Errorf("statement after the loss: %v, want driver.ErrBadConn", err)
	}
	if err = tx.Commit(); !errors.Is(err, driver.ErrBadConn) {
		t.Errorf("commit after the loss: %v, want driver.ErrBadConn", err)
	}
	if _, err = db.ExecContext(ctx, "INSERT outside"); err != nil {
		t.Errorf("statement on another connection: %v", err)
	}
	if got := ac.entries(); !slices.Contains(got, "ROLLBACK TO SAVEPOINT tx_1") || slices.Contains(got, "INSERT next") {
		t.Errorf("the lost transaction must roll back without more statements: %q", got)
	}
}

func TestCancelStatements_CancelDuringStatementLosesTransaction(t *testing.T) {
	errStmt, errEnd := errors.New("bad conn"), errors.New("canceled conn")
	var wake func()
	db, ac := openAbortDB(t, "", CancelStatements(
		func(context.Context) error {
			wake()
			return nil
		},
		func(ev CancelEvent) CancelOutcome {
			return CancelOutcome{Err: ev.CtxErr, Lost: true, LostStmtErr: errStmt, LostEndErr: errEnd}
		},
	))
	wake = sync.OnceFunc(func() { close(ac.wake) })

	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.ExecContext(t.Context(), "INSERT in tx"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancelWhenSleeping(ctx, ac, cancel)
	if _, err = tx.ExecContext(ctx, "SLEEP"); !errors.Is(err, context.Canceled) {
		t.Errorf("error %v, want context.Canceled", err)
	}
	// The driver of the application closed its connection, so the database
	// rolled back the transaction at once.
	if got := ac.entries(); !slices.Contains(got, "ROLLBACK TO SAVEPOINT tx_1") {
		t.Errorf("the canceled statement must roll back its transaction: %q", got)
	}
	if _, err = tx.ExecContext(t.Context(), "INSERT after"); !errors.Is(err, errStmt) {
		t.Errorf("statement after the cancel: %v, want %v", err, errStmt)
	}
	if err = tx.Commit(); !errors.Is(err, errEnd) {
		t.Errorf("commit after the cancel: %v, want %v", err, errEnd)
	}
	if got := ac.entries(); slices.Contains(got, "INSERT after") {
		t.Errorf("the lost transaction must not run more statements: %q", got)
	}
}

// cancelingValuer cancels the context of its statement when database/sql
// converts it.
type cancelingValuer struct{ cancel context.CancelFunc }

func (v cancelingValuer) Value() (driver.Value, error) {
	v.cancel()
	return int64(1), nil
}

func TestCancelStatements_CancelInValuerSkipsStatement(t *testing.T) {
	errBefore := errors.New("before")
	db, ac := openAbortDB(t, "", defaultCheck(), CancelStatements(
		func(context.Context) error { return nil },
		func(CancelEvent) CancelOutcome { return CancelOutcome{Err: errBefore} },
	))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if _, err := db.ExecContext(ctx, "INSERT valuer", cancelingValuer{cancel: cancel}); !errors.Is(err, errBefore) {
		t.Errorf("error %v, want the error of Before", err)
	}
	if got := ac.entries(); slices.Contains(got, "INSERT valuer") {
		t.Errorf("the statement ran after its context ended: %q", got)
	}
}

func TestCancelStatements_BeforeLosesConnection(t *testing.T) {
	db, ac := openAbortDB(t, "", defaultCheck(), CancelStatements(
		func(context.Context) error { return nil },
		func(ev CancelEvent) CancelOutcome {
			return CancelOutcome{Err: driver.ErrBadConn, Lost: true, LostStmtErr: ev.CtxErr, LostEndErr: ev.CtxErr}
		},
	))
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, err = tx.ExecContext(ctx, "INSERT valuer", cancelingValuer{cancel: cancel})
	if !errors.Is(err, driver.ErrBadConn) {
		t.Errorf("error %v, want driver.ErrBadConn", err)
	}
	if _, err = tx.ExecContext(t.Context(), "INSERT after"); !errors.Is(err, context.Canceled) {
		t.Errorf("statement after the loss: %v, want the error of the context", err)
	}
	got := ac.entries()
	if !slices.Contains(got, "ROLLBACK TO SAVEPOINT tx_1") || slices.Contains(got, "INSERT after") {
		t.Errorf("the lost transaction must roll back without more statements: %q", got)
	}
}

// errLostConn is the error of a lost connection. As mysql.ErrInvalidConn, it
// is not [driver.ErrBadConn], so database/sql does not close the connection
// for the error.
var errLostConn = errors.New("invalid connection")

// loseOn returns an interceptor that loses the connection of the statement
// query with errLostConn. ops gets each operation that reaches the
// interceptor.
func loseOn(query string, ops *[]string) Interceptor {
	return func(_ context.Context, op *Op) error {
		*ops = append(*ops, fmt.Sprintf("%d %s lost=%t", op.Kind, op.Query, op.Lost))
		if op.Query == query {
			op.LoseConnection(errLostConn)
			return errLostConn
		}
		return op.Run()
	}
}

func TestLoseConnection_RollsBackBeforeOtherConnections(t *testing.T) {
	db, ac := openAbortDB(t, "")
	var ops []string
	if err := Intercept(db, loseOn("INSERT lost", &ops)); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.ExecContext(ctx, "INSERT in tx"); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.ExecContext(ctx, "INSERT lost"); err == nil {
		t.Fatal("expected the loss to fail the statement")
	}
	// The application still holds the lost transaction. The database already
	// rolled it back, so the pool works outside it.
	if _, err = db.ExecContext(ctx, "INSERT pool"); err != nil {
		t.Fatal(err)
	}
	tx2, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("a new transaction after the loss: %v", err)
	}
	if err = tx2.Commit(); err != nil {
		t.Fatal(err)
	}
	if err = tx.Rollback(); !errors.Is(err, errLostConn) {
		t.Errorf("rollback after the loss: %v, want %v", err, errLostConn)
	}
	got := ac.entries()
	rb, pool := slices.Index(got, "ROLLBACK TO SAVEPOINT tx_1"), slices.Index(got, "INSERT pool")
	if rb < 0 || pool < rb {
		t.Errorf("the loss must roll back the transaction before the next statement of the pool: %q", got)
	}
}

func TestLoseConnection_PoolClosesConnection(t *testing.T) {
	db, _ := openAbortDB(t, "")
	var ops []string
	if err := Intercept(db, loseOn("INSERT lost", &ops)); err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	ctx := t.Context()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = conn.ExecContext(ctx, "BEGIN"); err != nil {
		t.Fatal(err)
	}
	if _, err = conn.ExecContext(ctx, "INSERT lost"); err == nil {
		t.Fatal("expected the loss to fail the statement")
	}
	if err = conn.PingContext(ctx); !errors.Is(err, errLostConn) {
		t.Errorf("ping after the loss: %v, want %v", err, errLostConn)
	}
	if _, err = conn.ExecContext(ctx, "ROLLBACK"); !errors.Is(err, errLostConn) {
		t.Errorf("ROLLBACK after the loss: %v, want %v", err, errLostConn)
	}
	if err = conn.Close(); err != nil {
		t.Fatal(err)
	}
	// The pool has 1 connection. It must not give the lost one to the next
	// statement.
	if _, err = db.ExecContext(ctx, "INSERT next"); err != nil {
		t.Errorf("statement after the close of the lost connection: %v", err)
	}
}

func TestLoseConnection_InterceptsLaterOperations(t *testing.T) {
	db, _ := openAbortDB(t, "")
	var ops []string
	if err := Intercept(db, loseOn("INSERT lost", &ops)); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = tx.ExecContext(ctx, "INSERT lost")
	_, _ = tx.ExecContext(ctx, "INSERT retry")
	_ = tx.Rollback()

	want := []string{
		fmt.Sprintf("%d  lost=false", OpBegin),
		fmt.Sprintf("%d INSERT lost lost=false", OpExec),
		fmt.Sprintf("%d INSERT retry lost=true", OpExec),
		fmt.Sprintf("%d  lost=true", OpRollback),
	}
	if !slices.Equal(ops, want) {
		t.Errorf("operations of the interceptor:\n got: %q\nwant: %q", ops, want)
	}
}

// flakyValuer fails its first conversion. calls counts the conversions.
type flakyValuer struct{ calls int }

var errFirstConversion = errors.New("first conversion fails")

func (v *flakyValuer) Value() (driver.Value, error) {
	v.calls++
	if v.calls == 1 {
		return nil, errFirstConversion
	}
	return int64(1), nil
}

// defaultCheck returns the option of [CheckArguments] for a driver without
// its own check.
func defaultCheck() WrapOption {
	return CheckArguments(func(*driver.NamedValue) error { return driver.ErrSkip })
}

func TestCheckArguments_FailedValuerFailsStatement(t *testing.T) {
	db, ac := openAbortDB(t, "", defaultCheck())
	v := &flakyValuer{}
	_, err := db.ExecContext(t.Context(), "INSERT flaky", v)
	if !errors.Is(err, errFirstConversion) {
		t.Errorf("error %v, want the error of the Valuer", err)
	}
	if v.calls != 1 {
		t.Errorf("the Valuer ran %d times, want 1", v.calls)
	}
	if got := ac.entries(); slices.Contains(got, "INSERT flaky") {
		t.Errorf("the statement ran after the failed conversion: %q", got)
	}
}

type intValuer struct{}

func (intValuer) Value() (driver.Value, error) { return int64(1), nil }

// goIntValuer returns an int, which is not a [driver.Value].
type goIntValuer struct{}

func (goIntValuer) Value() (driver.Value, error) { return 42, nil }

func TestCheckArguments_DefaultConversionRejectsNonValue(t *testing.T) {
	db, ac := openAbortDB(t, "", defaultCheck())
	_, err := db.ExecContext(t.Context(), "INSERT int", goIntValuer{})
	if want := "sql: converting argument $1 type: non-Value type int returned from Value"; err == nil ||
		err.Error() != want {
		t.Errorf("error %v, want %q", err, want)
	}
	if got := ac.entries(); slices.Contains(got, "INSERT int") {
		t.Errorf("the statement ran after the failed conversion: %q", got)
	}
}

func TestCheckArguments_DriverGetsConvertedValue(t *testing.T) {
	db, ac := openAbortDB(t, "", CheckArguments(func(nv *driver.NamedValue) error {
		nv.Value = "checked"
		return nil
	}))
	if _, err := db.ExecContext(t.Context(), "INSERT valuer", intValuer{}); err != nil {
		t.Fatal(err)
	}
	ac.mu.Lock()
	defer ac.mu.Unlock()
	if want := []string{"string"}; !slices.Equal(ac.argTypes, want) {
		t.Errorf("the driver got the arguments %q, want %q", ac.argTypes, want)
	}
}

func TestCheckNamedValue_KeepsValuerWithoutCheck(t *testing.T) {
	db, ac := openAbortDB(t, "", CancelStatements(func(context.Context) error { return nil }, nil))
	if _, err := db.ExecContext(t.Context(), "INSERT valuer", intValuer{}); err != nil {
		t.Fatal(err)
	}
	ac.mu.Lock()
	defer ac.mu.Unlock()
	if want := []string{"txwrap.intValuer"}; !slices.Equal(ac.argTypes, want) {
		t.Errorf("the driver got the arguments %q, want %q", ac.argTypes, want)
	}
}

func TestCheckArgs_ConvertsAsDatabaseSQL(t *testing.T) {
	db, _ := openAbortDB(t, "", CheckArguments(func(nv *driver.NamedValue) error {
		if nv.Value == "remove" {
			return driver.ErrRemoveArgument
		}
		return driver.ErrSkip
	}))
	args, err := CheckArgs(Conn(db), []driver.NamedValue{
		{Ordinal: 1, Value: intValuer{}}, {Ordinal: 2, Value: "remove"}, {Ordinal: 3, Value: int32(3)},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []driver.NamedValue{{Ordinal: 1, Value: int64(1)}, {Ordinal: 3, Value: int64(3)}}
	if !slices.Equal(args, want) {
		t.Errorf("arguments %v, want %v", args, want)
	}
	for _, tt := range []struct {
		arg  driver.NamedValue
		want string
	}{
		{driver.NamedValue{Ordinal: 1, Value: &flakyValuer{}}, `sql: converting argument $1 type: first conversion fails`},
		{
			driver.NamedValue{Name: "n", Ordinal: 1, Value: &flakyValuer{}},
			`sql: converting argument with name "n" type: first conversion fails`,
		},
		{
			driver.NamedValue{Ordinal: 1, Value: goIntValuer{}},
			`sql: converting argument $1 type: non-Value type int returned from Value`,
		},
	} {
		if _, err = CheckArgs(Conn(db), []driver.NamedValue{tt.arg}); err == nil || err.Error() != tt.want {
			t.Errorf("error %v, want %q", err, tt.want)
		}
	}
}

func TestCancelStatements_PreparedStatementKeepsTransaction(t *testing.T) {
	var wake func()
	var prepared []bool
	db, ac := openAbortDB(t, "", CancelStatements(
		func(context.Context) error {
			wake()
			return nil
		},
		// The driver keeps its connection for a prepared statement, as
		// lib/pq does.
		func(ev CancelEvent) CancelOutcome {
			prepared = append(prepared, ev.Prepared)
			if ev.Prepared {
				return CancelOutcome{Err: ev.DBErr}
			}
			return CancelOutcome{
				Err: ev.CtxErr, Lost: true, LostStmtErr: driver.ErrBadConn, LostEndErr: driver.ErrBadConn,
			}
		},
	))
	wake = sync.OnceFunc(func() { close(ac.wake) })
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.ExecContext(t.Context(), "SAVEPOINT sp"); err != nil {
		t.Fatal(err)
	}
	stmt, err := tx.PrepareContext(t.Context(), "SLEEP")
	if err != nil {
		t.Fatal(err)
	}
	defer stmt.Close()
	ctx, cancel := context.WithCancel(t.Context())
	cancelWhenSleeping(ctx, ac, cancel)
	if _, err = stmt.ExecContext(ctx); !errors.Is(err, errQueryCanceled) {
		t.Errorf("error %v, want the error of the database", err)
	}
	if _, err = tx.ExecContext(t.Context(), "ROLLBACK TO SAVEPOINT sp"); err != nil {
		t.Errorf("rollback to the savepoint of the application: %v", err)
	}
	if err = tx.Commit(); err != nil {
		t.Errorf("commit: %v", err)
	}
	if !slices.Equal(prepared, []bool{true}) {
		t.Errorf("events reported prepared %v, want [true]", prepared)
	}
}

func TestCancelStatements_RunOutcomeRunsStatement(t *testing.T) {
	var started []bool
	db, ac := openAbortDB(t, "", defaultCheck(), CancelStatements(
		func(context.Context) error { return nil },
		func(ev CancelEvent) CancelOutcome {
			started = append(started, ev.Started)
			return CancelOutcome{Err: ev.DBErr, Run: !ev.Started}
		},
	))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if _, err := db.ExecContext(ctx, "INSERT run", cancelingValuer{cancel: cancel}); err != nil {
		t.Errorf("error %v, want the result of the statement", err)
	}
	if got := ac.entries(); !slices.Contains(got, "INSERT run") {
		t.Errorf("the statement did not run: %q", got)
	}
	if !slices.Equal(started, []bool{false, true}) {
		t.Errorf("events reported started %v, want [false true]", started)
	}
}

func TestClose_RollsBackOpenTransaction(t *testing.T) {
	db, ac := openAbortDB(t, "")
	// Without idle connections, the pool closes each connection that the
	// application gives back.
	db.SetMaxIdleConns(0)
	ctx := t.Context()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = conn.ExecContext(ctx, "BEGIN"); err != nil {
		t.Fatal(err)
	}
	if _, err = conn.ExecContext(ctx, "INSERT raw"); err != nil {
		t.Fatal(err)
	}
	if err = conn.Close(); err != nil {
		t.Fatal(err)
	}
	if got := ac.entries(); !slices.Contains(got, "ROLLBACK TO SAVEPOINT tx_1") {
		t.Errorf("the close of the connection must roll back its transaction: %q", got)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("a transaction after the close: %v", err)
	}
	_ = tx.Rollback()
}

// queryingValuer queries its database in its conversion, with a context that
// ends after 100ms.
type queryingValuer struct {
	db  *sql.DB
	err error
}

func (v *queryingValuer) Value() (driver.Value, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	v.err = v.db.QueryRowContext(ctx, "SELECT 1").Scan(new(int))
	return int64(1), nil
}

func TestExecContext_WaitForTheConnectionEndsWithContext(t *testing.T) {
	db, ac := openAbortDB(t, "")
	// The driver calls the Valuer while the statement holds the only
	// connection of the wrapped transaction, as pgx does.
	ac.encode = true
	v := &queryingValuer{db: db}
	done := make(chan error, 1)
	go func() {
		_, err := db.ExecContext(t.Context(), "INSERT valuer", v)
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("statement of the argument: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the statement of the Valuer waits after the end of its context")
	}
	if !errors.Is(v.err, context.DeadlineExceeded) {
		t.Errorf("statement of the Valuer: %v, want the error of its context", v.err)
	}
}

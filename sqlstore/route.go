package sqlstore

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/internal/txwrap"
)

// RegisterDriver registers a [database/sql] driver with the name driverName.
// The driver sends each statement to the SQL store of the test. So an
// application that opens its own database works without a *[sql.DB] from
// [DB]:
//
//	sqlstore.RegisterDriver("dokime")
//
//	// In the application:
//	db, err := sql.Open("dokime", dsn)
//
// Go cannot replace a driver that has a name already, for example "sqlite3".
// So the application must read the driver name from its configuration. The
// driver ignores the DSN. The parameter storeName is the name of the store
// from [dokime.WithName]. Without it, the driver uses the store without a
// name.
//
// The driver finds the test of a statement with the session in the context of
// the statement. If the context has no session, the driver uses the only test
// that runs now and has the store. So the application can run statements
// without a context, but then the tests must not call t.Parallel. If no test
// runs, a statement fails with an error. If 2 or more tests run, a statement
// without a session in its context also fails with an error.
//
// Thus an
// application that the tests build once, for example in TestMain, must not run
// statements before the first test. If no test runs, a Ping does nothing.
//
// The driver prepares a prepared statement of the application again for each
// statement, in the transaction of the test of the statement. So the
// application can prepare its statements before the first test.
//
// Call RegisterDriver before the application opens the database, usually in
// TestMain. A second call with the same arguments does nothing. If another
// driver has the name, or if RegisterDriver registered the name for another
// store, RegisterDriver panics, as [sql.Register] does.
func RegisterDriver(driverName string, storeName ...string) {
	store := ""
	if len(storeName) > 0 {
		store = storeName[0]
	}
	routeDrivers.mu.Lock()
	defer routeDrivers.mu.Unlock()
	if prev, ok := routeDrivers.stores[driverName]; ok {
		if prev != store {
			panic(fmt.Sprintf("sqlstore: RegisterDriver: the driver %q is already registered for the store %q",
				driverName, prev))
		}
		return
	}
	sql.Register(driverName, &routeDriver{name: driverName, store: store})
	routeDrivers.stores[driverName] = store
}

// routeDrivers holds the store name of each driver of [RegisterDriver].
var routeDrivers = struct { //nolint:gochecknoglobals // sql.Register is process-global, too.
	mu     sync.Mutex
	stores map[string]string
}{stores: map[string]string{}}

// runningDBs holds the databases of the tests that run now, for each store
// name. A driver of [RegisterDriver] uses it for a statement without a
// session in its context.
var runningDBs = struct { //nolint:gochecknoglobals // The drivers are process-global.
	mu  sync.Mutex
	dbs map[string][]*sql.DB
	// ended is the name of the test that ended last, for each store.
	ended map[string]string
}{dbs: map[string][]*sql.DB{}, ended: map[string]string{}}

// trackRunning adds db to the databases of the tests that run now, for the
// store, until the test with the name test ends.
func trackRunning(cleanup func(func()), store string, db *sql.DB, test string) {
	runningDBs.mu.Lock()
	runningDBs.dbs[store] = append(runningDBs.dbs[store], db)
	runningDBs.mu.Unlock()
	cleanup(func() {
		runningDBs.mu.Lock()
		defer runningDBs.mu.Unlock()
		runningDBs.ended[store] = test
		dbs := slices.DeleteFunc(runningDBs.dbs[store], func(d *sql.DB) bool { return d == db })
		if len(dbs) == 0 {
			delete(runningDBs.dbs, store)
			return
		}
		runningDBs.dbs[store] = dbs
	})
}

// errNoTest is the error of a statement that runs when no test runs.
var errNoTest = errors.New("no test runs now")

// routeDriver is the driver of [RegisterDriver].
type routeDriver struct {
	name  string
	store string
}

var (
	_ driver.Driver        = (*routeDriver)(nil)
	_ driver.DriverContext = (*routeDriver)(nil)
	_ driver.Connector     = routeConnector{}
)

func (d *routeDriver) Open(string) (driver.Conn, error) { return &routeConn{d: d}, nil }

func (d *routeDriver) OpenConnector(string) (driver.Connector, error) {
	return routeConnector{d: d}, nil
}

type routeConnector struct{ d *routeDriver }

func (c routeConnector) Connect(context.Context) (driver.Conn, error) { return &routeConn{d: c.d}, nil }
func (c routeConnector) Driver() driver.Driver                        { return c.d }

// db returns the database of the test of a statement with the context ctx.
func (d *routeDriver) db(ctx context.Context) (*sql.DB, error) {
	if s, ok := dokime.SessionFromContext(ctx); ok {
		return d.sessionDB(s)
	}
	runningDBs.mu.Lock()
	defer runningDBs.mu.Unlock()
	dbs := runningDBs.dbs[d.store]
	switch len(dbs) {
	case 1:
		return dbs[0], nil
	case 0:
		if ended := runningDBs.ended[d.store]; ended != "" {
			return nil, d.errorf("%w. The statement ran after the test %s, "+
				"probably in a goroutine of the application that outlived the test", errNoTest, ended)
		}
		return nil, d.errorf("%w. The statement ran before the first test", errNoTest)
	default:
		return nil, d.errorf("%d tests run now, and the context of the statement has no session. "+
			"Give the context of the request to the statement, or do not call t.Parallel", len(dbs))
	}
}

// sessionDB returns the database of the session s. [DB] panics for a session
// without the store, so sessionDB turns the panic into an error.
func (d *routeDriver) sessionDB(s dokime.Session) (db *sql.DB, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = d.errorf("the session of the context has no SQL store: %v", r)
		}
	}()
	return DB(s, d.store), nil
}

func (d *routeDriver) errorf(format string, args ...any) error {
	store := "the SQL store"
	if d.store != "" {
		store = fmt.Sprintf("the SQL store %q", d.store)
	}
	return fmt.Errorf("sqlstore: driver %q for %s: "+format, append([]any{d.name, store}, args...)...)
}

// routeConn is 1 connection of the pool of a *[sql.DB] of [RegisterDriver]. It
// forwards each statement to a connection of the database of the test.
type routeConn struct {
	d *routeDriver
	// target is the connection of the database targetDB. The connection keeps
	// it while the test runs, so that a BEGIN in the SQL text and the
	// statements after it use the same connection.
	target   driver.Conn
	targetDB *sql.DB
	// tx is the open transaction of the application on this connection, or
	// nil. database/sql runs all statements of a transaction on its
	// connection, so they all go to the database of the transaction.
	tx driver.Tx
}

var (
	_ driver.Conn               = (*routeConn)(nil)
	_ driver.ConnBeginTx        = (*routeConn)(nil)
	_ driver.ConnPrepareContext = (*routeConn)(nil)
	_ driver.ExecerContext      = (*routeConn)(nil)
	_ driver.QueryerContext     = (*routeConn)(nil)
	_ driver.Pinger             = (*routeConn)(nil)
	_ driver.NamedValueChecker  = (*routeConn)(nil)
	_ driver.SessionResetter    = (*routeConn)(nil)
	_ driver.Validator          = (*routeConn)(nil)
)

func (c *routeConn) Prepare(query string) (driver.Stmt, error) {
	return &routeStmt{c: c, query: query}, nil
}

// txConn is the set of interfaces of a txwrap connection.
type txConn interface {
	driver.ConnBeginTx
	driver.ConnPrepareContext
	driver.ExecerContext
	driver.QueryerContext
	driver.Pinger
}

func (c *routeConn) PrepareContext(_ context.Context, query string) (driver.Stmt, error) {
	return &routeStmt{c: c, query: query}, nil
}

// Close closes the connection of the test, which rolls back its open
// transaction, as on a real database.
func (c *routeConn) Close() error {
	if c.target != nil {
		return c.target.Close()
	}
	return nil
}

// IsValid reports whether the connection of the test is valid. After the
// loss of that connection, database/sql closes this connection and opens
// another one, as with a real driver.
func (c *routeConn) IsValid() bool {
	if v, ok := c.target.(driver.Validator); ok {
		return v.IsValid()
	}
	return true
}

func (c *routeConn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}

func (c *routeConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	conn, err := c.conn(ctx)
	if err != nil {
		return nil, err
	}
	tx, err := conn.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	c.tx = tx
	return routeTx{c: c}, nil
}

func (c *routeConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	conn, err := c.conn(ctx)
	if err != nil {
		return nil, err
	}
	if args, err = txwrap.CheckArgs(c.target, args); err != nil {
		return nil, err
	}
	return conn.ExecContext(ctx, query, args)
}

func (c *routeConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	conn, err := c.conn(ctx)
	if err != nil {
		return nil, err
	}
	if args, err = txwrap.CheckArgs(c.target, args); err != nil {
		return nil, err
	}
	return conn.QueryContext(ctx, query, args)
}

// Ping pings the database of the test. If no test runs, Ping does
// nothing, so that an application can ping when the application starts.
func (c *routeConn) Ping(ctx context.Context) error {
	conn, err := c.conn(ctx)
	if errors.Is(err, errNoTest) {
		return nil
	}
	if err != nil {
		return err
	}
	return conn.Ping(ctx)
}

// CheckNamedValue accepts every value. The connection of the test is not
// known yet, so the statements convert the values with its check, see
// [txwrap.CheckArgs].
func (c *routeConn) CheckNamedValue(*driver.NamedValue) error { return nil }

// ResetSession keeps the connection in the pool. Each statement finds its
// test again.
func (c *routeConn) ResetSession(context.Context) error { return nil }

// conn returns the connection of the database of the test of ctx. The
// connections of txwrap implement all interfaces of routeConn.
func (c *routeConn) conn(ctx context.Context) (txConn, error) {
	if c.tx == nil {
		db, err := c.d.db(ctx)
		if err != nil {
			return nil, err
		}
		if db != c.targetDB {
			target := txwrap.Conn(db)
			if target == nil {
				return nil, c.d.errorf("the store comes from WithCopies, which opens the database with its " +
					"real driver; give the application the database of sqlstore.DB")
			}
			c.target, c.targetDB = target, db
		}
	}
	return c.target.(txConn), nil //nolint:errcheck,forcetypeassert // txwrap.Conn returns its own type.
}

// routeTx is the transaction of [routeConn.BeginTx].
type routeTx struct{ c *routeConn }

func (t routeTx) Commit() error   { return t.end(t.c.tx.Commit) }
func (t routeTx) Rollback() error { return t.end(t.c.tx.Rollback) }

func (t routeTx) end(fn func() error) error {
	defer func() { t.c.tx = nil }()
	return fn()
}

// routeStmt is a prepared statement of [routeConn]. For each call, it
// prepares its query text on the connection of the test of the call, so the
// statement works in each test, and the driver of the test runs it as a
// prepared statement.
type routeStmt struct {
	c     *routeConn
	query string
}

var (
	_ driver.StmtExecContext  = (*routeStmt)(nil)
	_ driver.StmtQueryContext = (*routeStmt)(nil)
)

func (s *routeStmt) Close() error  { return nil }
func (s *routeStmt) NumInput() int { return -1 }

func (s *routeStmt) Exec(args []driver.Value) (driver.Result, error) {
	return s.ExecContext(context.Background(), namedValues(args))
}

func (s *routeStmt) Query(args []driver.Value) (driver.Rows, error) {
	return s.QueryContext(context.Background(), namedValues(args))
}

func (s *routeStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	conn, st, args, err := s.prepare(ctx, args)
	if err != nil {
		return nil, err
	}
	if st == nil {
		return conn.ExecContext(ctx, s.query, args)
	}
	defer st.Close()
	return st.(driver.StmtExecContext).ExecContext(ctx, args) //nolint:errcheck,forcetypeassert // A txwrap statement.
}

func (s *routeStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	conn, st, args, err := s.prepare(ctx, args)
	if err != nil {
		return nil, err
	}
	if st == nil {
		return conn.QueryContext(ctx, s.query, args)
	}
	//nolint:errcheck,forcetypeassert // A txwrap statement.
	rows, err := st.(driver.StmtQueryContext).QueryContext(ctx, args)
	// The rows of txwrap hold their values, so the statement can close
	// before them.
	_ = st.Close()
	return rows, err
}

// prepare prepares the statement on the connection of the test of ctx and
// converts the arguments for it. The application prepared the statement
// before, so the end of ctx does not stop the prepare. On a lost connection,
// the statement is nil, and the caller runs the query text on the connection.
// That call fails with the error of the loss and records the statement. A
// statement that the application prepared before the loss does the same.
func (s *routeStmt) prepare(
	ctx context.Context, args []driver.NamedValue,
) (txConn, driver.Stmt, []driver.NamedValue, error) {
	conn, err := s.c.conn(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	if args, err = txwrap.CheckArgs(s.c.target, args); err != nil {
		return nil, nil, nil, err
	}
	if !s.c.IsValid() {
		return conn, nil, args, nil
	}
	st, err := conn.PrepareContext(context.WithoutCancel(ctx), s.query)
	if err != nil {
		return nil, nil, nil, err
	}
	return conn, st, args, nil
}

func namedValues(args []driver.Value) []driver.NamedValue {
	named := make([]driver.NamedValue, len(args))
	for i, v := range args {
		named[i] = driver.NamedValue{Ordinal: i + 1, Value: v}
	}
	return named
}

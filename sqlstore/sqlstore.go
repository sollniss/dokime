package sqlstore

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/ext"
	"github.com/sollniss/dokime/internal/txwrap"
	"github.com/sollniss/dokime/statement"
)

// Savepoint defines the SQL statements for a savepoint. Implement Savepoint for
// a database that uses a different savepoint SQL. The store gives each
// savepoint a unique id of letters, digits, and underscores.
type Savepoint interface {
	// Create returns the statement that creates the savepoint id. The default
	// is "SAVEPOINT id".
	Create(id string) string
	// Release returns the statement that releases the savepoint id. The
	// default is "RELEASE SAVEPOINT id".
	Release(id string) string
	// Rollback returns the statement that rolls back to the savepoint id. The
	// default is "ROLLBACK TO SAVEPOINT id".
	Rollback(id string) string
}

// option is an option of this package. [dokime.StoreConfig] has no field for
// these options, so withSQL finds them by their type. If [dokime.WithStore]
// applies an option, the caller gave the option to another store.
type option struct {
	name  string
	apply func(*config)
}

// ApplyStore implements [dokime.StoreOption].
func (o option) ApplyStore(*dokime.StoreConfig) error {
	return errors.New("sqlstore: " + o.name +
		": the option is for a SQL store; give it to WithDB or WithFactory")
}

// config holds the options of this package for 1 store.
type config struct {
	// savepoint is the savepoint SQL. If it is nil, the store uses the
	// default savepoint SQL.
	savepoint                        Savepoint
	noSavepoints                     bool
	stmtSavepoints, noStmtSavepoints bool
	dialectAborts                    bool
}

// statementSavepoints reports whether each statement outside a transaction of
// the application runs in a savepoint on db. Without an option, only a
// database that aborts a transaction after an error gets the savepoints.
func (c config) statementSavepoints(db *sql.DB) bool {
	switch {
	case c.stmtSavepoints:
		return true
	case c.noStmtSavepoints, c.noSavepoints:
		return false
	default:
		return c.dialectAborts || isPostgresDriver(reflect.TypeOf(db.Driver()))
	}
}

// validate returns an error for options that do not work together.
func (c config) validate() error {
	if c.stmtSavepoints && c.noSavepoints {
		return errors.New(
			"sqlstore: WithStatementSavepoints needs savepoints, so it does not work " +
				"with WithoutSavepoints")
	}
	if c.stmtSavepoints && c.noStmtSavepoints {
		return errors.New(
			"sqlstore: WithStatementSavepoints and WithoutStatementSavepoints do not work together")
	}
	return nil
}

// postgresDriverPaths are the package paths of the database/sql drivers for
// Postgres. CockroachDB uses the same drivers and also aborts a transaction
// after an error.
//
//nolint:gochecknoglobals // A fixed list.
var postgresDriverPaths = []string{pgxDriverPath, pqDriverPath}

// sqlDialect returns the SQL dialect of the database from its driver. Without
// a known driver, it returns [statement.GenericSQL].
func sqlDialect(db *sql.DB) *statement.SQLDialect { return driverSQLDialect(db.Driver()) }

// driverSQLDialect returns the SQL dialect of the database of the driver.
func driverSQLDialect(drv driver.Driver) *statement.SQLDialect {
	t := reflect.TypeOf(drv)
	switch {
	case isPostgresDriver(t):
		return statement.Postgres
	case hasDriverPath(t, mysqlDriverPaths):
		return statement.MySQL
	case hasDriverPath(t, sqliteDriverPaths):
		return statement.SQLite
	default:
		return statement.GenericSQL
	}
}

// sqliteDriverPaths are the package paths of the database/sql drivers for
// SQLite.
//
//nolint:gochecknoglobals // A fixed list.
var sqliteDriverPaths = []string{"modernc.org/sqlite", "github.com/mattn/go-sqlite3", "github.com/ncruces/go-sqlite3"}

// mysqlDriverPaths are the package paths of the database/sql drivers for
// MySQL. Servers that are compatible with MySQL use the same driver.
//
//nolint:gochecknoglobals // A fixed list.
var mysqlDriverPaths = []string{"github.com/go-sql-driver/mysql"}

// isPostgresDriver reports whether the driver type belongs to a database/sql
// driver for Postgres. A driver in a wrapper has the type of the wrapper.
func isPostgresDriver(t reflect.Type) bool {
	return hasDriverPath(t, postgresDriverPaths)
}

// hasDriverPath reports whether the driver type is in a package with one of
// the paths.
func hasDriverPath(t reflect.Type, paths []string) bool {
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t != nil && inPackage(t.PkgPath(), paths)
}

func inPackage(path string, paths []string) bool {
	for _, p := range paths {
		if path == p || strings.HasPrefix(path, p+"/") {
			return true
		}
	}
	return false
}

// WithSavepointDialect replaces the savepoint SQL that the store uses for
// sub-session isolation.
func WithSavepointDialect(sp Savepoint) dokime.StoreOption {
	return option{name: "WithSavepointDialect", apply: func(c *config) { c.savepoint = sp }}
}

// WithoutSavepoints turns off the savepoints of sub-sessions. Sub-sessions
// share the transaction of the top-level test, so a sub-session sees the
// writes of its siblings. Use it for a database that does not support
// SAVEPOINT.
func WithoutSavepoints() dokime.StoreOption {
	return option{name: "WithoutSavepoints", apply: func(c *config) { c.noSavepoints = true }}
}

// WithStatementSavepoints runs each statement outside a transaction of the
// application in a savepoint of the SQL store. Then an error in such a
// statement does not abort the transaction of the test on a database that
// aborts a transaction after an error. Each such statement needs 2 more round
// trips. If the store detects Postgres by the driver or by the dialect from
// [dokime.WithDialect], the store adds these savepoints without the option.
//
// WithStatementSavepoints does not work with [WithoutSavepoints].
func WithStatementSavepoints() dokime.StoreOption {
	return option{name: "WithStatementSavepoints", apply: func(c *config) { c.stmtSavepoints = true }}
}

// WithoutStatementSavepoints turns off the savepoints of
// [WithStatementSavepoints] that the store adds on Postgres. Each statement
// then saves 2 round trips. Use it only if no statement outside a
// transaction of the application fails. Such an error aborts the
// transaction of the test.
func WithoutStatementSavepoints() dokime.StoreOption {
	return option{name: "WithoutStatementSavepoints", apply: func(c *config) { c.noStmtSavepoints = true }}
}

// WithDB registers an *[sql.DB] as the SQL store. Each test receives its
// own *[sql.DB], which wraps 1 transaction on 1 connection. Each sub-session
// gets a savepoint. The store never closes the given *[sql.DB]. The package
// documentation describes the limits of the transaction of a test.
//
// All tests share the given *[sql.DB], so parallel tests have concurrent
// transactions on its connection pool. If the database cannot have concurrent
// transactions, use [WithFactory].
func WithDB(db *sql.DB, opts ...dokime.StoreOption) dokime.EnvironmentOption {
	return withSQL("WithDB", nil, db, opts)
}

// WithFactory registers a SQL store that opens a new *[sql.DB] for each
// test. The factory function runs at the start of each
// [dokime.EnvironmentOf.Run]. When the test ends, the store closes the
// *[sql.DB]. The transactions have the same limits as in [WithDB].
func WithFactory(
	factory func(t *testing.T) *sql.DB,
	opts ...dokime.StoreOption,
) dokime.EnvironmentOption {
	return withSQL("WithFactory", factory, nil, opts)
}

// DB returns the *[sql.DB] of the SQL store with the name, as the Ref of
// s.Store does. DB works with every [dokime.Session], also in a factory and in
// a hook. If the environment has no SQL store with this name, DB panics.
//
// Each sub-session has its own *[sql.DB] for the same transaction. So the
// application can close it. A Close does not end the transaction. A Close also
// does not close the *[sql.DB] of another session.
func DB(s dokime.Session, name ...string) *sql.DB {
	core := dokime.CoreOf(s)
	return core.Store[*sql.DB](name...).Ref
}

// withSQL registers the store. option is the name of the exported function
// for the error messages.
func withSQL(
	option string,
	factory func(t *testing.T) *sql.DB,
	sharedDB *sql.DB,
	opts []dokime.StoreOption,
) dokime.EnvironmentOption {
	return dokime.EnvironmentOptionFunc(func(c *dokime.EnvironmentConfig) error {
		switch {
		case option == "WithFactory" && factory == nil:
			return errors.New("sqlstore: WithFactory: the factory must not be nil")
		case option == "WithDB" && sharedDB == nil:
			return errors.New("sqlstore: WithDB: the database must not be nil; " +
				"use WithFactory for a database for each test")
		}
		storeOpts, cfg, err := splitOpts(opts)
		if err != nil {
			return err
		}
		if err = cfg.validate(); err != nil {
			return err
		}
		dd := &driverDialect{}
		if sharedDB != nil {
			dd.resolve(sharedDB)
		}
		storeOpts = append(storeOpts, dokime.WithOpen(openFn(factory, sharedDB, cfg, dd)), recordOption(dd))
		return dokime.WithStore[*sql.DB](nil, storeOpts...).Apply(c)
	})
}

// splitOpts separates the options of this package from the options of dokime.
// The SQL store wraps the database itself, so splitOpts rejects
// [dokime.WithOpen] and [dokime.WithFork].
func splitOpts(opts []dokime.StoreOption) ([]dokime.StoreOption, config, error) {
	var cfg config
	so, err := ext.SplitStoreOptions[*sql.DB, option](
		opts, ext.StoreSettings{Open: true, Fork: true, Dialect: true},
	)
	if err != nil {
		return nil, cfg, err
	}
	for _, o := range so.Own {
		o.apply(&cfg)
	}
	if so.Settings.Dialect {
		cfg.dialectAborts = so.Dialect.AbortStatement() != ""
	}
	if so.Settings.Open {
		return nil, cfg, errors.New("sqlstore: WithOpen is not supported on a SQL store; " +
			"use WithFactory to open a database for each test")
	}
	if so.Settings.Fork {
		return nil, cfg, errors.New("sqlstore: WithFork is not supported on a SQL store; " +
			"sub-sessions are isolated with savepoints, configure them with WithoutSavepoints " +
			"or WithSavepointDialect")
	}
	return so.Rest, cfg, nil
}

// openFactoryDB opens the database of a [WithFactory] store for 1 test. The
// cleanup closes it.
func openFactoryDB(
	t *testing.T, c *dokime.StoreOpenContext[*sql.DB], factory func(*testing.T) *sql.DB,
) (*sql.DB, error) {
	db := factory(t)
	if db == nil {
		return nil, errors.New("sqlstore: WithFactory: the factory returned a nil *sql.DB")
	}
	c.Cleanup(func() {
		if closeErr := db.Close(); closeErr != nil {
			t.Logf("sqlstore: close database: %s", closeErr.Error())
		}
	})
	return db, nil
}

func openFn(
	factory func(*testing.T) *sql.DB,
	sharedDB *sql.DB,
	cfg config,
	dd *driverDialect,
) func(_ *testing.T, c *dokime.StoreOpenContext[*sql.DB], _ *sql.DB) (*sql.DB, error) {
	return func(t *testing.T, c *dokime.StoreOpenContext[*sql.DB], _ *sql.DB) (*sql.DB, error) {
		t.Helper()
		// The cleanups run in the reverse order. First, the wrapped database
		// closes. Next, the root transaction rolls back. Last, the database
		// closes.
		db := sharedDB
		if factory != nil {
			var err error
			if db, err = openFactoryDB(t, c, factory); err != nil {
				return nil, err
			}
			dd.resolve(db)
		}

		grace := endGrace
		if c.InBubble() {
			grace = 0
		}
		testDB, sp, err := wrapRoot(t, c.Cleanup, db, cfg, func(ctx context.Context) dokime.TestingT {
			return sessionReporter(ctx, t)
		}, grace)
		if err != nil {
			return nil, err
		}

		if !cfg.noSavepoints {
			c.SetFork(savepointFork(sp))
		}
		// The cleanup runs before the cleanups of wrapRoot, so the driver of
		// RegisterDriver never finds a closed database.
		trackRunning(c.Cleanup, c.Name(), testDB, t.Name())
		return testDB, nil
	}
}

// wrapRoot begins the root transaction on db and wraps it. cleanup registers
// the rollback of the root transaction and then the close of the wrapped
// database, so the wrapped database closes first. target returns the test that
// gets the failures of a statement with the given context.
func wrapRoot(
	t testing.TB,
	cleanup func(func()),
	db *sql.DB,
	cfg config,
	target func(context.Context) dokime.TestingT,
	grace time.Duration,
) (*sql.DB, txwrap.SavepointSQL, error) {
	rootConn, err := db.Conn(context.Background())
	if err != nil {
		return nil, nil, fmt.Errorf("sqlstore: begin root transaction: %w", err)
	}
	check := argumentCheck(rootConn)
	rootTx, err := rootConn.BeginTx(context.Background(), nil)
	if err != nil {
		_ = rootConn.Close()
		return nil, nil, fmt.Errorf("sqlstore: begin root transaction: %w", err)
	}
	// The check is not nil after the root transaction has its mark.
	var checkRoot func()
	cleanup(func() {
		if checkRoot != nil {
			checkRoot()
		}
		if rbErr := rootTx.Rollback(); rbErr != nil {
			t.Logf("sqlstore: rollback root tx: %s", rbErr.Error())
		}
		_ = rootConn.Close()
	})
	suspects := &rootSuspects{syn: sqlDialect(db).Syntax}
	opts := append(wrapOpts(target, cfg, db), txwrap.ObserveStatements(suspects.observe),
		txwrap.CheckArguments(check), txwrap.PingConnection(rootPing(rootConn, rootTx)))
	opts = append(opts, cancelOptions(db, rootTx)...)
	testDB, sp, err := txwrap.WrapTx(rootTx, opts...)
	if err != nil {
		return nil, nil, fmt.Errorf("sqlstore: wrap root transaction: %w", err)
	}
	if sp != nil {
		checkRoot = markRoot(t, rootTx, sp, suspects)
	}
	cleanup(func() { endHandle(t, testDB, grace) })
	return testDB, sp, nil
}

// rootPing uses the same optional [driver.Pinger] as [sql.Conn.PingContext].
// On [driver.ErrBadConn], a direct ping would wait for conn to close, but conn
// cannot close until tx ends. Leave [sql.Conn.Raw] before [sql.Tx.Rollback]
// takes the driver lock, then let [database/sql] retire the connection.
func rootPing(conn *sql.Conn, tx *sql.Tx) func(context.Context) error {
	return func(ctx context.Context) error {
		var pingErr error
		if err := conn.Raw(func(dc any) error {
			if p, ok := dc.(driver.Pinger); ok {
				pingErr = p.Ping(ctx)
			}
			return nil
		}); err != nil {
			return err
		}
		if errors.Is(pingErr, driver.ErrBadConn) {
			_ = tx.Rollback()
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
		return pingErr
	}
}

// argumentCheck returns the argument check of the driver connection of conn,
// see [txwrap.CheckArguments]. database/sql converts the arguments of the
// application with that check, so the application gets the conversion of its
// driver. The check of a driver reads only the settings of its connection, so
// it can run while conn runs a statement.
func argumentCheck(conn *sql.Conn) func(*driver.NamedValue) error {
	check := skipCheck
	_ = conn.Raw(func(dc any) error {
		if c, ok := dc.(driver.NamedValueChecker); ok {
			check = c.CheckNamedValue
		}
		return nil
	})
	return check
}

// skipCheck is the check of a driver without its own check. database/sql then
// uses its default conversion.
func skipCheck(*driver.NamedValue) error { return driver.ErrSkip }

// rootMark is the name of the savepoint that marks the start of the root
// transaction.
const rootMark = "sqlstore_root"

// rootCheckTimeout is the longest time of the check of [markRoot].
const rootCheckTimeout = 10 * time.Second

// markRoot creates a savepoint at the start of the root transaction. The
// returned function checks at the end of the test that the savepoint still
// exists. A database removes the savepoints when the transaction ends. The
// data of the test then stays in the database, because the rollback of the
// root transaction does not remove the data. So the check fails the test. The
// failure names the statements in suspects that can end a transaction.
//
// If the database rejects the savepoint, markRoot returns nil.
func markRoot(t testing.TB, rootTx *sql.Tx, sp txwrap.SavepointSQL, suspects *rootSuspects) (check func()) {
	if _, err := rootTx.ExecContext(context.Background(), sp.Create(rootMark)); err != nil {
		return nil
	}
	return func() {
		// A connection that does not answer must not stop the cleanups of the
		// test.
		ctx, cancel := context.WithTimeout(context.Background(), rootCheckTimeout)
		defer cancel()
		_, markErr := rootTx.ExecContext(ctx, sp.Rollback(rootMark))
		if markErr == nil {
			return
		}
		// The rollback to the savepoint also fails on a lost connection and
		// in a transaction that the database stopped. A statement fails in
		// these states. So only a statement without an error shows that the
		// connection works after the end of the transaction.
		if _, err := rootTx.ExecContext(ctx, "SELECT 1"); err != nil {
			t.Logf("sqlstore: the store cannot check that the transaction of the test is still open, "+
				"because the connection does not work.\n\nrollback to the start of the test: %v"+
				"\ncheck of the connection: %v", markErr, err)
			return
		}
		t.Errorf("sqlstore: the transaction of the test ended before the end of the test. So the "+
			"data of the test can stay in the database. A statement committed or rolled back the "+
			"transaction. The database committed each later statement at once. Give this test its "+
			"own database, for example with sqlstore.WithCopies.%s"+
			"\n\nrollback to the start of the test: %v", suspects.describe(), markErr)
	}
}

// endGrace is the time between the end of a test and the close of its
// databases. Some goroutines still run after the end of the test. In this
// time, a statement of such a goroutine gets an error with the name of the
// test, not "sql: database is closed".
const endGrace = time.Second

// endHandle ends the handle db of the test t. A later statement on db fails
// with an error that names t. After the time grace, endHandle closes db. With
// a grace of 0, it closes db at once.
func endHandle(t testing.TB, db *sql.DB, grace time.Duration) {
	txwrap.End(db, t.Name())
	if grace == 0 {
		_ = db.Close()
		return
	}
	time.AfterFunc(grace, func() { _ = db.Close() })
}

// wrapOpts returns the options of the wrapped transaction. target returns the
// test that gets the failures of a statement with the given context.
func wrapOpts(target func(context.Context) dokime.TestingT, cfg config, db *sql.DB) []txwrap.WrapOption {
	opts := []txwrap.WrapOption{txwrap.ReportOverlap(func(ctx context.Context, err *txwrap.OverlapError) {
		target(ctx).Error(err.Report())
	})}
	switch {
	case cfg.noSavepoints:
		opts = append(opts, txwrap.SavepointOption(nil))
	case cfg.savepoint != nil:
		opts = append(opts, txwrap.SavepointOption(cfg.savepoint))
	}
	if cfg.statementSavepoints(db) {
		opts = append(opts, txwrap.StatementSavepoints())
	}
	opts = append(opts, txwrap.ReportIsolation(func(ctx context.Context, err *txwrap.IsolationError) {
		target(ctx).Errorf("%v\n\nstatement: %s", err, err.Statement)
	}))
	return append(opts, txwrap.Dialect(sqlDialect(db)))
}

// savepointFork returns the fork function that wraps each sub-session in a
// savepoint. If the rollback of the savepoint fails, later sub-sessions can see
// the data of the sub-session, so the rollback fails the sub-test.
//
// Each sub-session gets its own handle of the wrapped transaction. So an
// application that closes the *[sql.DB] of a sub-session does not close the
// database of the parent or of the next sibling.
func savepointFork(sp txwrap.SavepointSQL) func(*testing.T, *dokime.StoreForkContext, *sql.DB) (*sql.DB, error) {
	return func(t *testing.T, c *dokime.StoreForkContext, instance *sql.DB) (*sql.DB, error) {
		// The savepoints of all sub-sessions are in 1 transaction, so the
		// rollback of 1 sub-session also removes the savepoints of its siblings.
		c.IsolatesInPlace()
		rollback, err := txwrap.Savepoint(c.Context(), instance, sp)
		if err != nil {
			return nil, fmt.Errorf("sqlstore: savepoint fork: %w", err)
		}
		// Go has no sub-tests in a bubble, so a fork never runs in one.
		child := txwrap.Handle(instance)
		c.Rollback(func() error {
			defer endHandle(t, child, endGrace)
			if rbErr := rollback(); rbErr != nil {
				return fmt.Errorf("sqlstore: savepoint rollback: %w", rbErr)
			}
			return nil
		})
		return child, nil
	}
}

// sessionReporter returns the [dokime.Reporter] of the session in the context.
// The application can keep that context after the end of the session, and a
// Reporter also works then. If the context has no session, sessionReporter
// returns the fallback.
func sessionReporter(ctx context.Context, fallback *testing.T) dokime.TestingT {
	if s, ok := dokime.SessionFromContext(ctx); ok {
		return dokime.CoreOf(s).Reporter()
	}
	return fallback
}

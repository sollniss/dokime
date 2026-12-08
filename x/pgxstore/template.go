package pgxstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/sqlstore"
)

// copyPrefix is the prefix of the names of the databases that [WithTemplate]
// creates for the sessions. Package sqlstore uses the same prefix, so
// [DropLeftoverCopies] removes the copies of both packages.
const copyPrefix = "dokime_copy_"

const templatePrefix = "dokime_tpl_"

const maintenanceDatabase = "postgres"

// closeTimeout is how long the store waits until the application released the
// connections of a pool that the store closes.
const closeTimeout = 5 * time.Second

var (
	copySeq atomic.Uint64 //nolint:gochecknoglobals // This number gives each database a unique name.
	// copyRun separates the test processes that use the same server and have
	// the same process ID.
	copyRun = uint64(time.Now().UnixNano()) //nolint:gochecknoglobals // The value is for the whole process.
)

// WithTemplate registers a pgx store that gives each test its own copy of the
// template database, with its own pool. The store closes the pool and removes
// the copy when the test ends. The dsn names the server and the maintenance
// database. If dsn names no database, or names the template, the maintenance
// database is "postgres". The server must be Postgres 13 or later. The
// user of dsn needs the CREATEDB privilege.
//
// Each sub-session also gets a copy of the database of its parent. The store
// sends a pgx call to the database of the session in the context of the call.
// While a sub-session has a copy, a call with another context fails. A copy
// needs a database without connections. If the application holds a
// connection to the database of the parent, the sub-session fails after 5
// seconds. [WithoutSubSessionCopies] disables these copies.
func WithTemplate(dsn, template string, opts ...dokime.StoreOption) dokime.EnvironmentOption {
	return dokime.EnvironmentOptionFunc(func(c *dokime.EnvironmentConfig) error {
		storeOpts, tc, err := splitTemplateOpts(opts)
		if err != nil {
			return err
		}
		ts, err := newTemplateStore(dsn, template, tc)
		if err != nil {
			return err
		}
		return withTemplateStore(ts, storeOpts).Apply(c)
	})
}

// Migrator creates the schema and the initial rows of a template database for
// [WithMigrator].
type Migrator interface {
	// Hash returns a value that changes when the migrations change. The store
	// creates a new template for each new value and reuses the template while
	// the value stays the same.
	Hash() (string, error)
	// Migrate creates the schema and the initial rows in the empty template
	// database. The store calls Migrate once for each new value of Hash.
	Migrate(ctx context.Context, pool *pgxpool.Pool) error
}

// WithMigrator registers a [WithTemplate] store that creates its template
// database from the migrator, once for each value of [Migrator.Hash]. Later
// test runs and other test processes reuse the template until the hash
// changes. The template stays on the server. [DropLeftoverCopies] does not
// remove it.
func WithMigrator(dsn string, migrator Migrator, opts ...dokime.StoreOption) dokime.EnvironmentOption {
	return dokime.EnvironmentOptionFunc(func(c *dokime.EnvironmentConfig) error {
		if migrator == nil {
			return errors.New("pgxstore: WithMigrator: the migrator must not be nil")
		}
		hash, err := migrator.Hash()
		if err != nil {
			return fmt.Errorf("pgxstore: WithMigrator: hash: %w", err)
		}
		storeOpts, tc, err := splitTemplateOpts(opts)
		if err != nil {
			return err
		}
		ts, err := newTemplateStore(dsn, templateName(hash), tc)
		if err != nil {
			return err
		}
		ts.migrator = migrator
		return withTemplateStore(ts, storeOpts).Apply(c)
	})
}

// templateName returns a name with a fixed length and only the characters of
// an identifier.
func templateName(hash string) string {
	sum := sha256.Sum256([]byte(hash))
	return templatePrefix + hex.EncodeToString(sum[:8])
}

// SQLMigrator returns a [Migrator] that runs the statements in order. The hash
// of the Migrator is a hash of the statements.
func SQLMigrator(statements ...string) Migrator {
	return sqlMigrator(statements)
}

type sqlMigrator []string

func (m sqlMigrator) Hash() (string, error) {
	h := sha256.New()
	for _, s := range m {
		h.Write([]byte(s))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (m sqlMigrator) Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	for _, s := range m {
		if _, err := pool.Exec(ctx, s); err != nil {
			return err
		}
	}
	return nil
}

func withTemplateStore(ts *templateStore, storeOpts []dokime.StoreOption) dokime.EnvironmentOption {
	storeOpts = append(storeOpts, dokime.WithOpen(ts.open), templateRecordOption())
	return dokime.WithStore[*pgxpool.Pool](nil, storeOpts...)
}

// WithoutSubSessionCopies disables the copy of the database for each s.Run
// sub-session of a [WithTemplate] store. The sub-sessions then share the database of
// the top-level test. The application can then give any context to pgx.
func WithoutSubSessionCopies() dokime.StoreOption {
	return option{
		name: "WithoutSubSessionCopies",
		tmpl: func(tc *templateConfig) { tc.noSubSessionCopies = true },
	}
}

// WithPoolConfig registers a function that changes the pool configuration of
// each session of a [WithTemplate] store. After the function, the store sets
// MinConns and MinIdleConns to 0 and wraps BeforeConnect and PrepareConn.
// [WithoutSubSessionCopies] turns these changes off.
func WithPoolConfig(fn func(*pgxpool.Config)) dokime.StoreOption {
	return option{
		name: "WithPoolConfig",
		tmpl: func(tc *templateConfig) { tc.poolConfig = fn },
	}
}

// WithWarmCopies keeps n copies of the template ready for the next tests of a
// [WithTemplate] store, so a test does not wait for its copy. A goroutine
// creates the next copy and removes the copy of the last test. The copies of
// sub-sessions are not ready copies. If n is less than 1, the option has no
// effect.
//
// All stores of a test process with the same server and template share the
// ready copies. The first store sets n. The ready copies stay on the
// server after the test process ends, so call [DropLeftoverCopies] in
// TestMain before the tests run.
func WithWarmCopies(n int) dokime.StoreOption {
	return option{
		name: "WithWarmCopies",
		tmpl: func(tc *templateConfig) { tc.warmCopies = n },
	}
}

type templateConfig struct {
	noSubSessionCopies bool
	poolConfig         func(*pgxpool.Config)
	name               string
	warmCopies         int
}

func splitTemplateOpts(
	opts []dokime.StoreOption,
) ([]dokime.StoreOption, templateConfig, error) {
	var tc templateConfig
	storeOpts, own, name, err := splitOpts(opts,
		"WithTemplate opens a database for each test",
		"sub-sessions are isolated with a copy of the database, configure them with WithoutSubSessionCopies",
	)
	if err != nil {
		return nil, tc, err
	}
	for _, o := range own {
		o.tmpl(&tc)
	}
	tc.name = name
	return storeOpts, tc, nil
}

// dbAdmin runs the statements on the maintenance database. Tests replace it
// with a fake.
type dbAdmin interface {
	// createDatabase creates a database. If the template argument is not
	// empty, the database is a copy of the template.
	createDatabase(ctx context.Context, name, template string) error
	dropDatabase(ctx context.Context, name string) error
	templateState(ctx context.Context, name string) (exists, isTemplate bool, err error)
	markTemplate(ctx context.Context, name string) error
	// lock takes the advisory lock with the key on the server.
	lock(ctx context.Context, key string) error
	unlock(ctx context.Context, key string) error
	close(ctx context.Context) error
}

type pgAdmin struct{ conn *pgx.Conn }

func (a pgAdmin) createDatabase(ctx context.Context, name, template string) error {
	sql := "CREATE DATABASE " + pgx.Identifier{name}.Sanitize()
	if template != "" {
		sql += " TEMPLATE " + pgx.Identifier{template}.Sanitize()
	}
	_, err := a.conn.Exec(ctx, sql)
	return err
}

func (a pgAdmin) dropDatabase(ctx context.Context, name string) error {
	_, err := a.conn.Exec(ctx, "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)")
	return err
}

func (a pgAdmin) templateState(ctx context.Context, name string) (bool, bool, error) {
	var isTemplate bool
	err := a.conn.QueryRow(ctx, "SELECT datistemplate FROM pg_database WHERE datname = $1", name).Scan(&isTemplate)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	return true, isTemplate, nil
}

func (a pgAdmin) markTemplate(ctx context.Context, name string) error {
	_, err := a.conn.Exec(ctx, "ALTER DATABASE "+pgx.Identifier{name}.Sanitize()+" IS_TEMPLATE true")
	return err
}

func (a pgAdmin) lock(ctx context.Context, key string) error {
	_, err := a.conn.Exec(ctx, "SELECT pg_advisory_lock(hashtext($1))", key)
	return err
}

func (a pgAdmin) unlock(ctx context.Context, key string) error {
	_, err := a.conn.Exec(ctx, "SELECT pg_advisory_unlock(hashtext($1))", key)
	return err
}

func (a pgAdmin) close(ctx context.Context) error { return a.conn.Close(ctx) }

// templateStore holds the configuration of a [WithTemplate] store.
type templateStore struct {
	template string
	migrator Migrator // Only a WithMigrator store has a migrator.
	cfg      templateConfig
	adminCfg *pgx.ConnConfig
	poolCfg  *pgxpool.Config

	// databasesMu guards databases and copies. databases maps each pool of a
	// session to the database of the session. copies maps a database to the
	// number of the sub-session copies of the database that exist now.
	databasesMu sync.Mutex
	databases   map[*pgxpool.Pool]string
	copies      map[string]int

	templateOnce sync.Once
	templateErr  error

	// warm is nil without [WithWarmCopies].
	warm *warmPool

	// connectAdmin opens the connection to the maintenance database. Tests
	// replace connectAdmin and newPool.
	connectAdmin func(ctx context.Context) (dbAdmin, error)
	newPool      func(ctx context.Context, database string, routed bool, log *statementLog) (*pgxpool.Pool, error)
}

func newTemplateStore(dsn, template string, tc templateConfig) (*templateStore, error) {
	if template == "" {
		return nil, errors.New("pgxstore: WithTemplate: the template name must not be empty")
	}
	poolCfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("pgxstore: WithTemplate: parse dsn: %w", err)
	}
	adminCfg := poolCfg.ConnConfig.Copy()
	if adminCfg.Database == "" || adminCfg.Database == template {
		adminCfg.Database = maintenanceDatabase
	}
	if adminCfg.RuntimeParams == nil {
		adminCfg.RuntimeParams = map[string]string{}
	}
	adminCfg.RuntimeParams["application_name"] = runName()

	ts := &templateStore{template: template, cfg: tc, adminCfg: adminCfg, poolCfg: poolCfg}
	ts.connectAdmin = func(ctx context.Context) (dbAdmin, error) {
		conn, connErr := pgx.ConnectConfig(ctx, ts.adminCfg)
		if connErr != nil {
			return nil, connErr
		}
		return pgAdmin{conn: conn}, nil
	}
	ts.newPool = func(ctx context.Context, database string, routed bool, log *statementLog) (*pgxpool.Pool, error) {
		return pgxpool.NewWithConfig(ctx, ts.poolConfig(database, routed, log))
	}
	if tc.warmCopies > 0 {
		key := warmKey(adminCfg.Host, adminCfg.Port, template)
		ts.warm = warmPoolFor(key, template, tc.warmCopies, func(ctx context.Context) (dbAdmin, error) {
			return ts.connectAdmin(ctx)
		})
	}
	return ts, nil
}

// poolConfig returns the pool configuration for the named database. If routed
// is true, the hooks of the pool connect each call to the database of the
// session in the context of the call. If log is not nil, the pool reports its
// statements to log.
func (ts *templateStore) poolConfig(database string, routed bool, log *statementLog) *pgxpool.Config {
	cfg := ts.poolCfg.Copy()
	cfg.ConnConfig.Database = database
	if ts.cfg.poolConfig != nil {
		ts.cfg.poolConfig(cfg)
	}
	if log != nil {
		cfg.ConnConfig.Tracer = &statementTracer{appTracer: &appTracer{inner: cfg.ConnConfig.Tracer}, log: log}
		cfg.ConnConfig.BuildFrontend = log.wrapFrontend(cfg.ConnConfig.BuildFrontend)
	}
	if ts.cfg.noSubSessionCopies {
		return cfg
	}
	// A copy needs a database without connections. The pool must therefore
	// not open connections on its own.
	cfg.MinConns = 0
	cfg.MinIdleConns = 0
	if routed {
		ts.route(cfg, database)
	}
	return cfg
}

// route wraps the connection hooks of the configuration, so each connection
// goes to the database of the session in the context. own is the database of
// the pool. The second hook rejects an idle connection to another database, so
// the pool opens a new connection.
func (ts *templateStore) route(cfg *pgxpool.Config, own string) {
	beforeConnect := cfg.BeforeConnect
	cfg.BeforeConnect = func(ctx context.Context, cc *pgx.ConnConfig) error {
		database, err := ts.databaseFor(ctx, own)
		if err != nil {
			return err
		}
		cc.Database = database
		if beforeConnect != nil {
			return beforeConnect(ctx, cc)
		}
		return nil
	}
	prepareConn := cfg.PrepareConn
	cfg.PrepareConn = func(ctx context.Context, conn *pgx.Conn) (bool, error) {
		database, err := ts.databaseFor(ctx, own)
		if err != nil {
			return false, err
		}
		if conn.Config().Database != database {
			return false, nil
		}
		if prepareConn != nil {
			return prepareConn(ctx, conn)
		}
		return true, nil
	}
}

// databaseFor returns the database of a call on the pool with the database
// own. A context without a session gives own, except while a sub-session has a
// copy of own. The call can then belong to the sub-session or to its parent.
func (ts *templateStore) databaseFor(ctx context.Context, own string) (string, error) {
	sess, ok := dokime.SessionFromContext(ctx)
	if !ok {
		if ts.hasCopy(own) {
			return "", errors.New(
				"pgxstore: the context has no dokime session, and a sub-session has a copy of the " +
					"database of this pool; give s.Context() or the context of the request to pgx, " +
					"so dokime can connect the call to the database of the session")
		}
		return own, nil
	}
	pool, err := storePool(dokime.CoreOf(sess), ts.cfg.name)
	if err != nil {
		return "", err
	}
	database, ok := ts.database(pool)
	if !ok {
		return "", errors.New("pgxstore: the session has no database of this store")
	}
	return database, nil
}

// storePool returns the pool of the pgx store with the name. If the session
// has no such store, storePool returns an error, not a panic, because the
// hooks of pgx call it.
func storePool(s *dokime.Core, name string) (pool *pgxpool.Pool, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("pgxstore: the session has no pgx store %q: %v", name, r)
		}
	}()
	return s.Store[*pgxpool.Pool](name).Ref, nil
}

func (ts *templateStore) setDatabase(pool *pgxpool.Pool, database string) {
	ts.databasesMu.Lock()
	defer ts.databasesMu.Unlock()
	if ts.databases == nil {
		ts.databases = map[*pgxpool.Pool]string{}
	}
	ts.databases[pool] = database
}

func (ts *templateStore) database(pool *pgxpool.Pool) (string, bool) {
	ts.databasesMu.Lock()
	defer ts.databasesMu.Unlock()
	database, ok := ts.databases[pool]
	return database, ok
}

func (ts *templateStore) deleteDatabase(pool *pgxpool.Pool) {
	ts.databasesMu.Lock()
	defer ts.databasesMu.Unlock()
	delete(ts.databases, pool)
}

func (ts *templateStore) addCopy(database string) {
	ts.databasesMu.Lock()
	defer ts.databasesMu.Unlock()
	if ts.copies == nil {
		ts.copies = map[string]int{}
	}
	ts.copies[database]++
}

func (ts *templateStore) removeCopy(database string) {
	ts.databasesMu.Lock()
	defer ts.databasesMu.Unlock()
	if ts.copies[database]--; ts.copies[database] <= 0 {
		delete(ts.copies, database)
	}
}

func (ts *templateStore) hasCopy(database string) bool {
	ts.databasesMu.Lock()
	defer ts.databasesMu.Unlock()
	return ts.copies[database] > 0
}

// open creates the database of the test and the pool on it.
func (ts *templateStore) open(
	t *testing.T,
	oc *dokime.StoreOpenContext[*pgxpool.Pool],
	_ *pgxpool.Pool,
) (*pgxpool.Pool, error) {
	t.Helper()
	ctx := context.Background()

	// Each resource registers its cleanup right after it exists. The
	// cleanups run in the reverse order:
	//  1. The pool closes. The copies of the sub-sessions go away.
	//  2. The database of the test goes away.
	//  3. The connection to the maintenance database closes.
	admin, err := ts.connectAdmin(ctx)
	if err != nil {
		return nil, fmt.Errorf("pgxstore: connect to the maintenance database: %w", err)
	}
	oc.Cleanup(func() {
		if closeErr := admin.close(ctx); closeErr != nil {
			t.Logf("pgxstore: close the connection to the maintenance database: %v", closeErr)
		}
	})

	if tmplErr := ts.ensureTemplate(ctx, admin); tmplErr != nil {
		return nil, fmt.Errorf("pgxstore: create template %s: %w", ts.template, tmplErr)
	}
	name, ok := ts.takeWarm()
	if !ok {
		name = copyName()
		if createErr := admin.createDatabase(ctx, name, ts.template); createErr != nil {
			return nil, fmt.Errorf("pgxstore: create database %s from template %s: %w", name, ts.template, createErr)
		}
	}
	oc.Cleanup(func() { ts.removeRoot(t, admin, name) })
	if ts.warm != nil {
		ts.warm.fill()
	}
	log := newStatementLog()
	pool, err := ts.newPool(ctx, name, true, log)
	if err != nil {
		return nil, fmt.Errorf("pgxstore: open pool on database %s: %w", name, err)
	}
	ts.setDatabase(pool, name)

	c := &testCopy{ts: ts, t: t, admin: admin, root: pool, name: name, log: log, children: map[string]struct{}{}}
	oc.Cleanup(c.cleanup)
	if !ts.cfg.noSubSessionCopies {
		oc.SetFork(c.fork)
	}
	return pool, nil
}

// takeWarm returns the name of a ready copy. Without a ready copy, it returns
// false.
func (ts *templateStore) takeWarm() (string, bool) {
	if ts.warm == nil {
		return "", false
	}
	return ts.warm.take()
}

// ensureTemplate creates the template of a [WithMigrator] store once.
func (ts *templateStore) ensureTemplate(ctx context.Context, admin dbAdmin) error {
	if ts.migrator == nil {
		return nil
	}
	ts.templateOnce.Do(func() { ts.templateErr = ts.createTemplate(ctx, admin) })
	return ts.templateErr
}

// createTemplate creates the template database, runs the migrator on it, and
// marks the database as a template. The advisory lock lets only 1 test process
// create the same template at a time. A database with the name that is not a
// template is the rest of an earlier attempt.
func (ts *templateStore) createTemplate(ctx context.Context, admin dbAdmin) error {
	if err := admin.lock(ctx, ts.template); err != nil {
		return fmt.Errorf("lock: %w", err)
	}
	defer func() { _ = admin.unlock(ctx, ts.template) }()

	exists, isTemplate, err := admin.templateState(ctx, ts.template)
	if err != nil {
		return err
	}
	if exists && isTemplate {
		return nil
	}
	if exists {
		if dropErr := admin.dropDatabase(ctx, ts.template); dropErr != nil {
			return dropErr
		}
	}
	if createErr := admin.createDatabase(ctx, ts.template, ""); createErr != nil {
		return createErr
	}
	if migErr := ts.migrate(ctx); migErr != nil {
		_ = admin.dropDatabase(ctx, ts.template)
		return fmt.Errorf("migrate: %w", migErr)
	}
	return admin.markTemplate(ctx, ts.template)
}

// migrate runs the migrator on the template database. The pool has no
// connection hooks, because the migrator runs outside a session.
func (ts *templateStore) migrate(ctx context.Context) error {
	pool, err := ts.newPool(ctx, ts.template, false, nil)
	if err != nil {
		return err
	}
	defer pool.Close()
	return ts.migrator.Migrate(ctx, pool)
}

// runName returns the start of the database names of this test process. The
// connections of the process to the maintenance database have it as
// application_name, so [DropLeftoverCopies] can skip the databases of a
// process that still runs.
func runName() string {
	return copyPrefix + strconv.Itoa(os.Getpid()) + "_" + strconv.FormatUint(copyRun, 16)
}

func copyName() string {
	return runName() + "_" + strconv.FormatUint(copySeq.Add(1), 10)
}

// testCopy is the database of 1 test, with its pool and the connection to the
// maintenance database.
type testCopy struct {
	ts    *templateStore
	t     *testing.T
	admin dbAdmin
	root  *pgxpool.Pool
	name  string
	// log records the statements of all pools of the test.
	log *statementLog

	// mu guards the connection to the maintenance database and the children
	// map, because parallel sub-sessions share that connection.
	mu sync.Mutex
	// copies gives each copy a unique name. children holds the databases of
	// the sub-sessions that still exist, so the cleanup can remove a database
	// that a sub-session left.
	copies   atomic.Uint64
	children map[string]struct{}
}

// fork copies the database of the parent session for a sub-session and returns a
// pool on the copy.
func (c *testCopy) fork(sub *testing.T, fc *dokime.StoreForkContext, parent *pgxpool.Pool) (*pgxpool.Pool, error) {
	ctx := fc.Context()
	parentDB, ok := c.ts.database(parent)
	if !ok {
		return nil, errors.New("pgxstore: the parent session has no database of this store")
	}
	// Count the copy first. A call without a session then cannot open a
	// connection to the database of the parent session during the copy.
	c.ts.addCopy(parentDB)
	// Idle connections to the database of the parent session block the copy.
	c.root.Reset()
	if parent != c.root {
		parent.Reset()
	}

	child := c.name + "_s" + strconv.FormatUint(c.copies.Add(1), 10)
	if err := c.createChild(ctx, child, parentDB); err != nil {
		c.ts.removeCopy(parentDB)
		return nil, err
	}
	pool, err := c.ts.newPool(ctx, child, true, c.log)
	if err != nil {
		c.removeChild(c.t, child)
		c.ts.removeCopy(parentDB)
		return nil, fmt.Errorf("pgxstore: open pool on database %s: %w", child, err)
	}
	c.ts.setDatabase(pool, child)
	fc.Rollback(func() error {
		closePool(sub, pool)
		c.ts.deleteDatabase(pool)
		c.removeChild(sub, child)
		c.ts.removeCopy(parentDB)
		return nil
	})
	return pool, nil
}

func (c *testCopy) createChild(ctx context.Context, child, parentDB string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.admin.createDatabase(ctx, child, parentDB); err != nil {
		return fmt.Errorf(
			"pgxstore: copy the database of the parent session for the sub-session: %w "+
				"(the application must release all connections to that database when a sub-session starts)",
			err,
		)
	}
	c.children[child] = struct{}{}
	return nil
}

// removeChild removes the database of a sub-session. If the removal fails, the
// database stays in children. The cleanup then tries again.
func (c *testCopy) removeChild(t *testing.T, child string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.admin.dropDatabase(context.Background(), child); err != nil {
		t.Logf("pgxstore: remove database %s: %v", child, err)
		return
	}
	delete(c.children, child)
}

// removeRoot removes the database of a test. With [WithWarmCopies], the pool
// of ready copies removes the database later.
func (ts *templateStore) removeRoot(t *testing.T, admin dbAdmin, name string) {
	if ts.warm != nil {
		ts.warm.discard(name)
		return
	}
	if err := admin.dropDatabase(context.Background(), name); err != nil {
		t.Logf("pgxstore: remove database %s: %v (DropLeftoverCopies removes it later)", name, err)
	}
}

// cleanup closes the pool of the test and removes the copies of its
// sub-sessions. The cleanups of the open function remove the database of the
// test and close the connection to the maintenance database.
func (c *testCopy) cleanup() {
	ctx := context.Background()
	closePool(c.t, c.root)
	c.ts.deleteDatabase(c.root)
	c.mu.Lock()
	defer c.mu.Unlock()
	for child := range c.children {
		if err := c.admin.dropDatabase(ctx, child); err != nil {
			c.t.Logf("pgxstore: remove database %s: %v", child, err)
		}
	}
}

// closePool closes the pool and fails the test after closeTimeout. Without the
// limit, a connection that the application keeps blocks the test forever.
func closePool(t *testing.T, pool *pgxpool.Pool) {
	done := make(chan struct{})
	go func() {
		pool.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(closeTimeout):
		t.Errorf("pgxstore: the pool did not close in %s; the application still holds %d connections",
			closeTimeout, pool.Stat().AcquiredConns())
	}
}

// DropLeftoverCopies removes the copies of databases that the cleanups of the
// tests did not remove, as [sqlstore.DropLeftoverCopies] does. The dsn names
// the server and the maintenance database. If dsn names no database, the
// maintenance database is "postgres". Call DropLeftoverCopies in TestMain
// before the tests run. It returns the number of removed databases.
//
// DropLeftoverCopies removes the copies of [WithTemplate], of
// [WithWarmCopies], and of [sqlstore.PostgresCopier], except the copies of the
// test processes that still run. The templates of [WithMigrator] stay.
func DropLeftoverCopies(ctx context.Context, dsn string) (int, error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return 0, fmt.Errorf("pgxstore: drop leftover copies: parse dsn: %w", err)
	}
	if cfg.Database == "" {
		cfg.Database = maintenanceDatabase
	}
	db := stdlib.OpenDB(*cfg)
	defer func() { _ = db.Close() }()
	return sqlstore.DropLeftoverCopies(ctx, db)
}

package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/ext"
)

// Copier creates the databases of [WithCopies]. [PostgresCopier] returns the
// copier for Postgres. [SQLiteCopier] returns the copier for SQLite. Any
// goroutine can use a Copier, because parallel tests create their databases
// concurrently.
type Copier interface {
	// Create creates a database as a copy of the template. It returns the
	// DSN of the database for the driver of the store.
	Create(ctx context.Context) (dsn string, err error)
	// Snapshot saves the state of the database with the DSN. The restore
	// function puts the saved state back into the database. The store closes
	// the idle connections of the database before each of the 2 calls.
	Snapshot(ctx context.Context, dsn string) (restore func(ctx context.Context) error, err error)
	// Remove removes the database with the DSN.
	Remove(ctx context.Context, dsn string) error
}

// WithCopies registers a SQL store that gives each test its own database, a
// copy of a template. The statements of the application run on connections
// of the driver with the name driverName. So the transactions of the
// application are transactions of the database. The limits of the transaction of a test,
// which the package documentation describes, do not apply. The store removes
// the database when the test ends.
//
// A copy takes more time than a transaction, so use WithCopies for the tests
// that need the transactions of the database. At the start of a sub-session,
// the store saves the state of the database. At the end of the sub-session,
// the store restores the state. The sub-sessions therefore cannot call
// t.Parallel.
//
// The store does not accept the options of this package for savepoints.
func WithCopies(driverName string, copier Copier, opts ...dokime.StoreOption) dokime.EnvironmentOption {
	return dokime.EnvironmentOptionFunc(func(c *dokime.EnvironmentConfig) error {
		if copier == nil {
			return errors.New("sqlstore: WithCopies: the copier must not be nil")
		}
		so, err := ext.SplitStoreOptions[*sql.DB, option](
			opts, ext.StoreSettings{Open: true, Fork: true, Dialect: true},
		)
		switch {
		case err != nil:
			return err
		case len(so.Own) > 0:
			return errors.New("sqlstore: WithCopies: " + so.Own[0].name +
				" is an option for the transaction of a test, and WithCopies has no such transaction")
		case so.Settings.Open:
			return errors.New("sqlstore: WithCopies: WithOpen is not supported, because the copier opens the database")
		case so.Settings.Fork:
			return errors.New("sqlstore: WithCopies: WithFork is not supported, because the copier " +
				"saves and restores the database for a sub-session")
		}
		dd := &driverDialect{}
		storeOpts := slices.Concat(so.Rest, []dokime.StoreOption{
			dokime.WithOpen(copyOpen(driverName, copier, dd)), copyRecordOption(dd),
		})
		return dokime.WithStore[*sql.DB](nil, storeOpts...).Apply(c)
	})
}

func copyOpen(
	driverName string, copier Copier, dd *driverDialect,
) func(*testing.T, *dokime.StoreOpenContext[*sql.DB], *sql.DB) (*sql.DB, error) {
	return func(t *testing.T, c *dokime.StoreOpenContext[*sql.DB], _ *sql.DB) (*sql.DB, error) {
		t.Helper()
		// The open function has no session, as the root transaction of WithDB.
		dsn, err := copier.Create(context.Background())
		if err != nil {
			return nil, fmt.Errorf("sqlstore: WithCopies: create the database of the test: %w", err)
		}
		c.Cleanup(func() {
			if rmErr := copier.Remove(context.Background(), dsn); rmErr != nil {
				t.Errorf("sqlstore: WithCopies: remove the database of the test: %v", rmErr)
			}
		})
		inner, err := innerConnector(driverName, dsn)
		if err != nil {
			return nil, fmt.Errorf("sqlstore: WithCopies: open the database of the test: %w", err)
		}
		dd.sql.CompareAndSwap(nil, driverSQLDialect(inner.Driver()))
		tp := &tap{}
		db := sql.OpenDB(&tapConnector{inner: inner, tap: tp})
		// The cleanups run in the reverse order, so the database closes before
		// the copier removes it.
		c.Cleanup(func() {
			if closeErr := db.Close(); closeErr != nil {
				t.Logf("sqlstore: close database: %s", closeErr.Error())
			}
		})
		c.SetFork(snapshotFork(copier, dsn, tp))
		return db, nil
	}
}

// snapshotFork returns the fork function that saves the database at the start
// of a sub-session and restores it at the end. tp has the connections of the
// database.
func snapshotFork(
	copier Copier, dsn string, tp *tap,
) func(*testing.T, *dokime.StoreForkContext, *sql.DB) (*sql.DB, error) {
	return func(_ *testing.T, c *dokime.StoreForkContext, db *sql.DB) (*sql.DB, error) {
		// The sub-session uses the database of its parent session.
		c.IsolatesInPlace()
		busy := tp.closeIdle()
		restore, err := copier.Snapshot(c.Context(), dsn)
		if err != nil {
			if busy > 0 {
				return nil, fmt.Errorf("sqlstore: WithCopies: save the database for the sub-session: %w"+
					"\n\nThe application has an open transaction or open rows on %d connections. A copier "+
					"can fail because of such a connection, for example the copier of Postgres", err, busy)
			}
			return nil, fmt.Errorf("sqlstore: WithCopies: save the database for the sub-session: %w", err)
		}
		c.Rollback(func() error {
			// A connection that the application still uses keeps the replaced
			// database, so it closes after its last use.
			tp.renew()
			if rsErr := restore(context.Background()); rsErr != nil {
				return fmt.Errorf("sqlstore: WithCopies: restore the database after the sub-session: %w", rsErr)
			}
			return nil
		})
		return db, nil
	}
}

func copyRecordOption(d *driverDialect) dokime.StoreOption {
	sd := dokime.StoreDialect{Classify: d.classify, AbortStatement: d.abortStatement, FaultError: d.faultError}
	return dokime.WithStatementRecorder(sd, func(_ *testing.T, c *dokime.StoreRecorderContext, db *sql.DB) error {
		tc, ok := db.Driver().(*tapConnector)
		if !ok {
			return errors.New("sqlstore: the database does not come from WithCopies")
		}
		tc.tap.rec.Store(c.Recorder())
		return nil
	})
}

var (
	copySeq atomic.Uint64 //nolint:gochecknoglobals // This number gives each database a unique name.
	// copyRun separates the test processes that use the same server and have
	// the same process ID.
	//
	//nolint:gochecknoglobals // The value is for the whole process.
	copyRun = strconv.FormatInt(time.Now().UnixNano(), 36)
)

// copyPrefix is the prefix of the names of the databases of [PostgresCopier].
// Package pgxstore uses the same prefix, so [DropLeftoverCopies] removes the
// copies of both packages.
const copyPrefix = "dokime_copy_"

// runName returns the start of the names of the copies of this test process.
// The connection of the copier to the server has it as application_name, so
// [DropLeftoverCopies] can skip the copies of a process that still runs.
func runName() string {
	return copyPrefix + strconv.Itoa(os.Getpid()) + "_" + copyRun
}

// DropLeftoverCopies removes the copies of Postgres databases that the
// cleanups of the tests did not remove, for example because a test process
// stopped. It removes the copies of [PostgresCopier] and of
// github.com/sollniss/dokime/x/pgxstore. db is a connection of a Postgres
// driver to a database of the server that is not a copy, for example
// postgres. Call DropLeftoverCopies in TestMain before the tests run. It
// returns the number of removed databases.
//
// DropLeftoverCopies removes the databases whose name starts with
// "dokime_copy_", except the copies of the test processes that still run. Do
// not give the prefix "dokime_copy_" to another database on the server.
func DropLeftoverCopies(ctx context.Context, db *sql.DB) (int, error) {
	names, err := leftoverCopies(ctx, db)
	if err != nil {
		return 0, fmt.Errorf("sqlstore: drop leftover copies: list: %w", err)
	}
	for i, name := range names {
		if _, err = db.ExecContext(ctx, "DROP DATABASE IF EXISTS "+pgIdent(name)+" WITH (FORCE)"); err != nil {
			return i, fmt.Errorf("sqlstore: drop leftover copy %s: %w", name, err)
		}
	}
	return len(names), nil
}

// leftoverCopies returns the names of the copies that no running test process
// owns.
func leftoverCopies(ctx context.Context, db *sql.DB) ([]string, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT d.datname FROM pg_database d
		WHERE d.datname LIKE $1
		AND NOT EXISTS (
			SELECT 1 FROM pg_stat_activity a
			WHERE a.application_name LIKE $1
			AND starts_with(d.datname, a.application_name || '_')
		)`, strings.ReplaceAll(copyPrefix, "_", `\_`)+"%")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var names []string
	for rows.Next() {
		var name string
		if err = rows.Scan(&name); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	return names, rows.Err()
}

// PostgresCopier returns a [Copier] for a Postgres server. Each database is a
// copy of the template database, from CREATE DATABASE ... TEMPLATE. The names
// of the databases start with "dokime_copy_". If a test process stops before
// the cleanups run, the copies stay on the server. [DropLeftoverCopies]
// removes them.
//
// The dsn is a URL, for example "postgres://user:password@host:5432/postgres".
// The copier uses the database of the URL for its own statements, so that
// database must not be the template. The driver with the name driverName must
// accept such a URL, for example "postgres" of lib/pq or "pgx" of pgx. The
// server must be Postgres 13 or later. The user needs the CREATEDB privilege.
// No connection to the template can be open while the tests run.
func PostgresCopier(driverName, dsn, template string) Copier {
	return &postgresCopier{driver: driverName, dsn: dsn, template: template}
}

type postgresCopier struct {
	driver, dsn, template string

	once  sync.Once
	err   error
	base  *url.URL
	admin *sql.DB

	mu sync.Mutex
	// saved holds the names of the saved databases of each database that
	// the copier did not restore yet. Remove removes them.
	saved map[string][]string
}

func (p *postgresCopier) Create(ctx context.Context) (string, error) {
	if err := p.init(); err != nil {
		return "", err
	}
	name := runName() + "_" + strconv.FormatUint(copySeq.Add(1), 10)
	if err := p.copy(ctx, name, p.template); err != nil {
		return "", err
	}
	u := *p.base
	u.Path = "/" + name
	return u.String(), nil
}

func (p *postgresCopier) Snapshot(ctx context.Context, dsn string) (func(context.Context) error, error) {
	name, err := p.database(dsn)
	if err != nil {
		return nil, err
	}
	saved := fmt.Sprintf("%s_s%d", name, copySeq.Add(1))
	if err = p.copy(ctx, saved, name); err != nil {
		return nil, err
	}
	// If the restore fails, Remove removes the saved database.
	p.track(name, saved, true)
	return func(ctx context.Context) error {
		if dropErr := p.drop(ctx, name); dropErr != nil {
			return dropErr
		}
		_, renameErr := p.admin.ExecContext(ctx, "ALTER DATABASE "+pgIdent(saved)+" RENAME TO "+pgIdent(name))
		if renameErr == nil {
			p.track(name, saved, false)
		}
		return renameErr
	}, nil
}

func (p *postgresCopier) Remove(ctx context.Context, dsn string) error {
	name, err := p.database(dsn)
	if err != nil {
		return err
	}
	p.mu.Lock()
	saved := p.saved[name]
	delete(p.saved, name)
	p.mu.Unlock()
	err = p.drop(ctx, name)
	for _, s := range saved {
		err = errors.Join(err, p.drop(ctx, s))
	}
	return err
}

// track adds or removes the saved database of the database name.
func (p *postgresCopier) track(name, saved string, add bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if add {
		if p.saved == nil {
			p.saved = make(map[string][]string)
		}
		p.saved[name] = append(p.saved[name], saved)
		return
	}
	p.saved[name] = slices.DeleteFunc(p.saved[name], func(s string) bool { return s == saved })
}

func (p *postgresCopier) init() error {
	p.once.Do(func() {
		u, err := url.Parse(p.dsn)
		if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
			p.err = errors.New("sqlstore: PostgresCopier: the DSN must be a URL that starts with postgres://")
			return
		}
		if strings.TrimPrefix(u.Path, "/") == p.template {
			p.err = fmt.Errorf("sqlstore: PostgresCopier: the DSN names the template database %q; "+
				"name another database, for example postgres", p.template)
			return
		}
		p.base = u
		// The application_name of the copier marks the copies of this process
		// for DropLeftoverCopies.
		admin := *u
		q := admin.Query()
		q.Set("application_name", runName())
		admin.RawQuery = q.Encode()
		p.admin, p.err = sql.Open(p.driver, admin.String())
	})
	return p.err
}

func (p *postgresCopier) database(dsn string) (string, error) {
	u, err := url.Parse(dsn)
	if err != nil {
		return "", err
	}
	name := strings.TrimPrefix(u.Path, "/")
	if !strings.HasPrefix(name, copyPrefix) {
		return "", fmt.Errorf("sqlstore: PostgresCopier: the database %q is not a database of the copier", name)
	}
	return name, nil
}

// copy creates the database name as a copy of the database from.
func (p *postgresCopier) copy(ctx context.Context, name, from string) error {
	_, err := p.admin.ExecContext(ctx, "CREATE DATABASE "+pgIdent(name)+" TEMPLATE "+pgIdent(from))
	if err != nil {
		return fmt.Errorf("copy the database %q: %w (Postgres copies only a database without connections; "+
			"the application must close its transactions and its rows first)", from, err)
	}
	return nil
}

// drop removes the database name. It also closes the connections to the
// database.
func (p *postgresCopier) drop(ctx context.Context, name string) error {
	_, err := p.admin.ExecContext(ctx, "DROP DATABASE IF EXISTS "+pgIdent(name)+" WITH (FORCE)")
	return err
}

// pgIdent returns the name as a quoted identifier of Postgres.
func pgIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

// SQLiteCopier returns a [Copier] for SQLite. Each database is a copy of the
// template file, in a new directory for temporary files. Remove removes the
// directory. The driver with the name driverName is the SQLite driver, for
// example "sqlite" of modernc.org/sqlite.
//
// dsn returns the DSN of the driver for the path of a database file. If dsn is
// nil, the DSN is the path.
func SQLiteCopier(driverName, templatePath string, dsn func(path string) string) Copier {
	if dsn == nil {
		dsn = func(path string) string { return path }
	}
	return &sqliteCopier{driver: driverName, template: templatePath, dsn: dsn}
}

type sqliteCopier struct {
	driver, template string
	dsn              func(path string) string

	// paths holds the path of the file of each DSN. The directory of the
	// file holds only the files of that database.
	paths sync.Map // string -> string
}

// sqliteSidecars are the ends of the names of the files that SQLite keeps
// next to a database file.
//
//nolint:gochecknoglobals // A read-only table.
var sqliteSidecars = [...]string{"-wal", "-shm", "-journal"}

func (s *sqliteCopier) Create(ctx context.Context) (string, error) {
	dir, err := os.MkdirTemp("", "dokime-sqlite-")
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, "test.db")
	if err = s.copyTemplate(ctx, path); err != nil {
		return "", errors.Join(fmt.Errorf("copy the template %q: %w", s.template, err), os.RemoveAll(dir))
	}
	dsn := s.dsn(path)
	s.paths.Store(dsn, path)
	return dsn, nil
}

func (s *sqliteCopier) Snapshot(ctx context.Context, dsn string) (func(context.Context) error, error) {
	path, err := s.path(dsn)
	if err != nil {
		return nil, err
	}
	saved := fmt.Sprintf("%s.s%d", path, copySeq.Add(1))
	if err = s.vacuumInto(ctx, dsn, saved); err != nil {
		return nil, fmt.Errorf("save the database: %w", err)
	}
	return func(context.Context) error {
		if rmErr := removeSQLite(path); rmErr != nil {
			return rmErr
		}
		return os.Rename(saved, path)
	}, nil
}

func (s *sqliteCopier) Remove(_ context.Context, dsn string) error {
	path, err := s.path(dsn)
	if err != nil {
		return err
	}
	s.paths.Delete(dsn)
	// The directory also holds the saved files of a failed restore.
	return os.RemoveAll(filepath.Dir(path))
}

// copyTemplate copies the template to the path. A template with a write-ahead
// log has a part of its data in the log. A template with a rollback journal
// has a write that did not end. So for such a template, SQLite itself must
// copy the template.
func (s *sqliteCopier) copyTemplate(ctx context.Context, path string) error {
	for _, end := range [...]string{"-wal", "-journal"} {
		if _, err := os.Stat(s.template + end); err == nil {
			return s.vacuumInto(ctx, s.dsn(s.template), path)
		}
	}
	in, err := os.Open(s.template)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err = io.Copy(out, in); err != nil {
		return errors.Join(err, out.Close())
	}
	return out.Close()
}

// vacuumInto writes the database of the DSN into a new file at the path.
func (s *sqliteCopier) vacuumInto(ctx context.Context, dsn, path string) error {
	db, err := sql.Open(s.driver, dsn)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, "VACUUM INTO ?", path)
	return errors.Join(err, db.Close())
}

func (s *sqliteCopier) path(dsn string) (string, error) {
	p, ok := s.paths.Load(dsn)
	if !ok {
		return "", fmt.Errorf("sqlstore: SQLiteCopier: %q is not a database of the copier", dsn)
	}
	return p.(string), nil //nolint:errcheck,forcetypeassert // The map holds only strings.
}

// removeSQLite removes a database file and the files that SQLite keeps next
// to it.
func removeSQLite(path string) error {
	err := os.Remove(path)
	for _, end := range sqliteSidecars {
		if rmErr := os.Remove(path + end); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			err = errors.Join(err, rmErr)
		}
	}
	return err
}

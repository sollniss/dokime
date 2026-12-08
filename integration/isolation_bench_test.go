//go:build bench

package integration_test

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-sql-driver/mysql"
	"github.com/testcontainers/testcontainers-go"
	tcmysql "github.com/testcontainers/testcontainers-go/modules/mysql"

	"github.com/sollniss/dokime/internal/benchtest"
)

// The tests in this file are benchmarks. They compare 2 ways to isolate a
// test: a rollback of a transaction, and a copy of the database. Run them
// with:
//
//	go test -tags bench -run '^TestBench_Isolation' -count 6 -timeout 2h
//
// The name of a result has the database and the method. It also has the
// number of tables of the source database and the number of rows in each
// table:
//
//	Isolation/postgres/template/tables=50/rows=100
//
// Each table has an index and a foreign key to the table before it. 1
// iteration isolates the database, inserts 1 row, and removes the isolation.

// benchCell is the size of the source database of a benchmark.
type benchCell struct {
	tables int
	rows   int
}

// benchCells has no cell with 200 tables and 10000 rows, because the seed of
// that cell takes too long.
//
//nolint:gochecknoglobals // A read-only table.
var benchCells = []benchCell{
	{10, 0}, {10, 100}, {10, 10000},
	{50, 0}, {50, 100}, {50, 10000},
	{200, 0}, {200, 100},
}

const (
	benchCopy = "bench_copy"
	// benchOrphanParent is a parent ID that no table has.
	benchOrphanParent = 1999999999
)

func (c benchCell) name(backend, method string) string {
	return fmt.Sprintf("Isolation/%s/%s/tables=%d/rows=%d", backend, method, c.tables, c.rows)
}

func (c benchCell) source() string {
	return fmt.Sprintf("bench_src_t%d_r%d", c.tables, c.rows)
}

// insert returns the statement that each iteration runs.
func (c benchCell) insert() string {
	return fmt.Sprintf("INSERT INTO t_1 (id, parent_id, payload) VALUES (%d, NULL, 'x')", c.rows+1)
}

// orphan returns a statement that breaks the foreign key of t_2.
func (c benchCell) orphan() string {
	return fmt.Sprintf("INSERT INTO t_2 (id, parent_id, payload) VALUES (%d, %d, 'x')", c.rows+1, benchOrphanParent)
}

// tableDDL returns the statements that create the table t_i.
func tableDDL(dialect string, i int) []string {
	if dialect == "mysql" {
		fk := ""
		if i > 1 {
			fk = fmt.Sprintf(", CONSTRAINT t_%d_fk FOREIGN KEY (parent_id) REFERENCES t_%d (id)", i, i-1)
		}
		return []string{fmt.Sprintf(
			"CREATE TABLE t_%d (id INT PRIMARY KEY, parent_id INT, payload VARCHAR(120) NOT NULL, "+
				"KEY t_%d_payload (payload)%s) ENGINE=InnoDB", i, i, fk)}
	}
	ref := ""
	if i > 1 {
		ref = fmt.Sprintf(" REFERENCES t_%d (id)", i-1)
	}
	return []string{
		fmt.Sprintf("CREATE TABLE t_%d (id INT PRIMARY KEY, parent_id INT%s, payload TEXT NOT NULL)", i, ref),
		fmt.Sprintf("CREATE INDEX t_%d_payload ON t_%d (payload)", i, i),
	}
}

// seedDML returns the statement that puts the rows 1 to rows into the table
// t_i. Each row refers to the row with the same ID in the table before.
func seedDML(dialect string, i, rows int) string {
	parent := "n"
	if i == 1 {
		parent = "NULL"
	}
	payload := strings.Repeat("x", 100)
	series := fmt.Sprintf("WITH RECURSIVE s (n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM s WHERE n < %d)", rows)
	sel := fmt.Sprintf("SELECT n, %s, '%s' FROM s", parent, payload)
	switch dialect {
	case "postgres":
		return fmt.Sprintf(
			"INSERT INTO t_%d SELECT n, %s, '%s' FROM generate_series(1, %d) n", i, parent, payload, rows)
	case "mysql":
		return fmt.Sprintf("INSERT INTO t_%d (id, parent_id, payload) %s %s", i, series, sel)
	default:
		return fmt.Sprintf("%s INSERT INTO t_%d (id, parent_id, payload) %s", series, i, sel)
	}
}

type benchExecer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

type benchBeginner interface {
	BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error)
}

type benchRower interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func benchExec(tb testing.TB, e benchExecer, query string) {
	tb.Helper()
	if _, err := e.ExecContext(tb.Context(), query); err != nil {
		tb.Fatalf("%.80s: %v", query, err)
	}
}

func benchOpen(tb testing.TB, driver, dsn string) *sql.DB {
	tb.Helper()
	db, err := sql.Open(driver, dsn)
	if err != nil {
		tb.Fatalf("open %s: %v", driver, err)
	}
	return db
}

// seedSource creates the tables and the rows of the cell.
func seedSource(tb testing.TB, e benchExecer, dialect string, c benchCell) {
	tb.Helper()
	for i := 1; i <= c.tables; i++ {
		for _, ddl := range tableDDL(dialect, i) {
			benchExec(tb, e, ddl)
		}
		if c.rows > 0 {
			benchExec(tb, e, seedDML(dialect, i, c.rows))
		}
	}
}

// checkCopy checks that a copy works: the copy accepts a row and still has
// its foreign keys.
func checkCopy(tb testing.TB, e benchExecer, c benchCell) {
	tb.Helper()
	benchExec(tb, e, c.insert())
	if _, err := e.ExecContext(tb.Context(), c.orphan()); err == nil {
		tb.Fatal("the copy accepted a row that breaks the foreign key")
	}
}

// checkSource checks that the benchmarks did not change the source.
func checkSource(tb testing.TB, q benchRower, c benchCell) {
	tb.Helper()
	var n int
	if err := q.QueryRowContext(tb.Context(), "SELECT COUNT(*) FROM t_1").Scan(&n); err != nil {
		tb.Fatalf("count the source rows: %v", err)
	}
	if n != c.rows {
		tb.Fatalf("the source has %d rows in t_1 after the benchmarks, want %d", n, c.rows)
	}
}

// benchRollback measures the isolation of a test with a transaction.
func benchRollback(t *testing.T, name string, db benchBeginner, c benchCell) {
	t.Helper()
	benchtest.Run(t, name, func(b *testing.B) {
		for b.Loop() {
			// A context that can end makes each BeginTx start a goroutine.
			tx, err := db.BeginTx(context.Background(), nil) //nolint:usetesting // The loop measures the tx only.
			if err != nil {
				b.Fatal(err)
			}
			benchExec(b, tx, c.insert())
			if err = tx.Rollback(); err != nil {
				b.Fatal(err)
			}
		}
	})
}

// benchSavepoint measures the isolation of a sub-session with a savepoint.
func benchSavepoint(t *testing.T, name string, db benchBeginner, c benchCell) {
	t.Helper()
	benchtest.Run(t, name, func(b *testing.B) {
		tx, err := db.BeginTx(b.Context(), nil)
		if err != nil {
			b.Fatal(err)
		}
		for b.Loop() {
			benchExec(b, tx, "SAVEPOINT s")
			benchExec(b, tx, c.insert())
			benchExec(b, tx, "ROLLBACK TO SAVEPOINT s")
			benchExec(b, tx, "RELEASE SAVEPOINT s")
		}
		if err = tx.Rollback(); err != nil {
			b.Fatal(err)
		}
	})
}

func TestBench_IsolationPostgres(t *testing.T) {
	admin := benchOpen(t, "postgres", pgDSN)
	defer admin.Close()
	var version string
	if err := admin.QueryRowContext(t.Context(), "SHOW server_version").Scan(&version); err != nil {
		t.Fatal(err)
	}
	fmt.Printf("# postgres %s\n", version)
	for _, c := range benchCells {
		benchPostgres(t, admin, c)
	}
}

func pgBenchDSN(t *testing.T, database string) string {
	t.Helper()
	u, err := url.Parse(pgDSN)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + database
	return u.String()
}

func benchPostgres(t *testing.T, admin *sql.DB, c benchCell) {
	t.Helper()
	src := c.source()
	benchExec(t, admin, "DROP DATABASE IF EXISTS "+benchCopy+" WITH (FORCE)")
	benchExec(t, admin, "DROP DATABASE IF EXISTS "+src+" WITH (FORCE)")
	benchExec(t, admin, "CREATE DATABASE "+src)

	// A copy needs a source without connections, so the source closes before
	// the copies.
	srcDB := benchOpen(t, "postgres", pgBenchDSN(t, src))
	tx, err := srcDB.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	seedSource(t, tx, "postgres", c)
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	benchRollback(t, c.name("postgres", "rollback"), srcDB, c)
	benchSavepoint(t, c.name("postgres", "savepoint"), srcDB, c)
	if err = srcDB.Close(); err != nil {
		t.Fatal(err)
	}

	copyDSN := pgBenchDSN(t, benchCopy)
	for _, m := range []struct{ name, strategy string }{
		{"template", ""},
		{"template-filecopy", " STRATEGY = FILE_COPY"},
	} {
		iterate := func(tb testing.TB, use func(testing.TB, *sql.DB)) {
			benchExec(tb, admin, "CREATE DATABASE "+benchCopy+" TEMPLATE "+src+m.strategy)
			db := benchOpen(tb, "postgres", copyDSN)
			use(tb, db)
			if closeErr := db.Close(); closeErr != nil {
				tb.Fatal(closeErr)
			}
			benchExec(tb, admin, "DROP DATABASE "+benchCopy+" WITH (FORCE)")
		}
		iterate(t, func(tb testing.TB, db *sql.DB) { checkCopy(tb, db, c) })
		benchtest.Run(t, c.name("postgres", m.name), func(b *testing.B) {
			for b.Loop() {
				iterate(b, func(tb testing.TB, db *sql.DB) { benchExec(tb, db, c.insert()) })
			}
		})
	}

	srcDB = benchOpen(t, "postgres", pgBenchDSN(t, src))
	checkSource(t, srcDB, c)
	if err = srcDB.Close(); err != nil {
		t.Fatal(err)
	}
	benchExec(t, admin, "DROP DATABASE "+src+" WITH (FORCE)")
}

func TestBench_IsolationSQLite(t *testing.T) {
	fmt.Printf("# sqlite files in %s\n", t.TempDir())
	for _, c := range benchCells {
		benchSQLite(t, c)
	}
}

func sqliteBenchDSN(path string) string {
	return "file:" + path + "?_pragma=foreign_keys(1)"
}

func benchSQLite(t *testing.T, c benchCell) {
	t.Helper()
	dir := t.TempDir()
	srcPath := filepath.Join(dir, "src.db")
	copyPath := filepath.Join(dir, "copy.db")

	srcDB := benchOpen(t, "sqlite", sqliteBenchDSN(srcPath))
	tx, err := srcDB.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	seedSource(t, tx, "sqlite", c)
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	benchRollback(t, c.name("sqlite", "rollback"), srcDB, c)
	benchSavepoint(t, c.name("sqlite", "savepoint"), srcDB, c)

	useCopy := func(tb testing.TB, use func(testing.TB, *sql.DB)) {
		db := benchOpen(tb, "sqlite", sqliteBenchDSN(copyPath))
		use(tb, db)
		if closeErr := db.Close(); closeErr != nil {
			tb.Fatal(closeErr)
		}
		if rmErr := os.Remove(copyPath); rmErr != nil {
			tb.Fatal(rmErr)
		}
	}
	check := func(tb testing.TB, db *sql.DB) { checkCopy(tb, db, c) }
	insert := func(tb testing.TB, db *sql.DB) { benchExec(tb, db, c.insert()) }

	vacuum := func(tb testing.TB, use func(testing.TB, *sql.DB)) {
		benchExec(tb, srcDB, "VACUUM INTO '"+copyPath+"'")
		useCopy(tb, use)
	}
	vacuum(t, check)
	benchtest.Run(t, c.name("sqlite", "vacuum-into"), func(b *testing.B) {
		for b.Loop() {
			vacuum(b, insert)
		}
	})
	checkSource(t, srcDB, c)
	if err = srcDB.Close(); err != nil {
		t.Fatal(err)
	}

	fileCopy := func(tb testing.TB, use func(testing.TB, *sql.DB)) {
		if cpErr := copyFile(srcPath, copyPath); cpErr != nil {
			tb.Fatal(cpErr)
		}
		useCopy(tb, use)
	}
	fileCopy(t, check)
	benchtest.Run(t, c.name("sqlite", "filecopy"), func(b *testing.B) {
		for b.Loop() {
			fileCopy(b, insert)
		}
	})
}

func copyFile(from, to string) (err error) {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(to)
	if err != nil {
		return err
	}
	if _, err = io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// TestBench_IsolationMySQL measures 3 servers. The first is the server of the
// other tests. The second is the same server, which then does not write its
// logs to the disk at each commit. The third is a server with its data in
// memory, which is the best case of a test server.
func TestBench_IsolationMySQL(t *testing.T) {
	root := mysqlBenchRoot(t, mysqlDSN)
	benchMySQLCells(t, "mysql", root)

	var flush, syncBinlog int
	ctx := t.Context()
	err := root.QueryRowContext(ctx,
		"SELECT @@GLOBAL.innodb_flush_log_at_trx_commit, @@GLOBAL.sync_binlog").Scan(&flush, &syncBinlog)
	if err != nil {
		t.Fatal(err)
	}
	benchExec(t, root, "SET GLOBAL innodb_flush_log_at_trx_commit = 0")
	benchExec(t, root, "SET GLOBAL sync_binlog = 0")
	benchMySQLCells(t, "mysql-nofsync", root)
	benchExec(t, root, fmt.Sprintf("SET GLOBAL innodb_flush_log_at_trx_commit = %d", flush))
	benchExec(t, root, fmt.Sprintf("SET GLOBAL sync_binlog = %d", syncBinlog))

	mem, err := tcmysql.Run(ctx, "mysql:8.0",
		tcmysql.WithDatabase("dokime_test"),
		tcmysql.WithUsername("root"),
		tcmysql.WithPassword("dokime"),
		testcontainers.WithTmpfs(map[string]string{"/var/lib/mysql": "rw"}),
	)
	if err != nil {
		t.Fatalf("start the MySQL server with its data in memory: %v", err)
	}
	defer func() { _ = testcontainers.TerminateContainer(mem) }()
	memDSN, err := mem.ConnectionString(ctx)
	if err != nil {
		t.Fatal(err)
	}
	benchMySQLCells(t, "mysql-tmpfs", mysqlBenchRoot(t, memDSN))
}

// mysqlBenchRoot opens the server of the DSN as the root user, without a
// database. The other user of the server cannot create a database.
func mysqlBenchRoot(t *testing.T, dsn string) *sql.DB {
	t.Helper()
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.User = "root"
	cfg.DBName = ""
	db := benchOpen(t, "mysql", cfg.FormatDSN())
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func benchMySQLCells(t *testing.T, backend string, root *sql.DB) {
	t.Helper()
	var version string
	var flush, syncBinlog int
	err := root.QueryRowContext(t.Context(),
		"SELECT VERSION(), @@GLOBAL.innodb_flush_log_at_trx_commit, @@GLOBAL.sync_binlog").
		Scan(&version, &flush, &syncBinlog)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("# %s %s innodb_flush_log_at_trx_commit=%d sync_binlog=%d\n", backend, version, flush, syncBinlog)
	for _, c := range benchCells {
		benchMySQL(t, backend, root, c)
	}
}

func benchMySQL(t *testing.T, backend string, root *sql.DB, c benchCell) {
	t.Helper()
	// USE and SET apply to 1 connection, so all statements use this one.
	ctx := t.Context()
	conn, err := root.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	src := c.source()
	benchExec(t, conn, "DROP DATABASE IF EXISTS "+benchCopy)
	benchExec(t, conn, "DROP DATABASE IF EXISTS "+src)
	benchExec(t, conn, "CREATE DATABASE "+src)
	benchExec(t, conn, "USE "+src)
	benchExec(t, conn, "SET SESSION cte_max_recursion_depth = 1000000")
	seedSource(t, conn, "mysql", c)

	benchRollback(t, c.name(backend, "rollback"), conn, c)
	benchSavepoint(t, c.name(backend, "savepoint"), conn, c)

	// A real copy can read the statements of the template 1 time, so the read
	// is not a part of the measurement.
	ddls := make([]string, 0, c.tables)
	for i := 1; i <= c.tables; i++ {
		var name, ddl string
		row := conn.QueryRowContext(ctx, fmt.Sprintf("SHOW CREATE TABLE t_%d", i))
		if err = row.Scan(&name, &ddl); err != nil {
			t.Fatal(err)
		}
		ddls = append(ddls, ddl)
	}

	// The tables of the copy refer to each other. The rows arrive in any
	// order, so the copy runs without the check of the foreign keys.
	iterate := func(tb testing.TB, use func(testing.TB)) {
		benchExec(tb, conn, "SET FOREIGN_KEY_CHECKS = 0")
		benchExec(tb, conn, "CREATE DATABASE "+benchCopy)
		benchExec(tb, conn, "USE "+benchCopy)
		for i, ddl := range ddls {
			benchExec(tb, conn, ddl)
			if c.rows > 0 {
				benchExec(tb, conn, fmt.Sprintf(
					"INSERT INTO t_%d SELECT id, parent_id, payload FROM %s.t_%d", i+1, src, i+1))
			}
		}
		benchExec(tb, conn, "SET FOREIGN_KEY_CHECKS = 1")
		use(tb)
		benchExec(tb, conn, "DROP DATABASE "+benchCopy)
	}
	iterate(t, func(tb testing.TB) { checkCopy(tb, conn, c) })
	benchtest.Run(t, c.name(backend, "schema-copy"), func(b *testing.B) {
		for b.Loop() {
			iterate(b, func(tb testing.TB) { benchExec(tb, conn, c.insert()) })
		}
	})

	benchExec(t, conn, "USE "+src)
	checkSource(t, conn, c)
	benchExec(t, conn, "DROP DATABASE "+src)
}

package parity_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"os"
	"sync"
	"testing"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/lib/pq"

	"github.com/sollniss/dokime/x/containers"
)

// container starts 1 database container for the package, on the first use.
type container struct {
	once  sync.Once
	start func(ctx context.Context, opts ...containers.Option) (*containers.Container, error)
	c     *containers.Container
	err   error
}

// dsn returns the DSN of the container. It starts the container on the first
// call.
func (c *container) dsn(t *testing.T) string {
	t.Helper()
	c.once.Do(func() {
		//nolint:usetesting // The container outlives the test that starts it.
		c.c, c.err = c.start(context.Background(), containers.Database("parity"))
	})
	if c.err != nil {
		t.Fatal(c.err)
	}
	return c.c.DSN
}

// The containers of the package.
//
//nolint:gochecknoglobals // The containers live as long as the test binary.
var (
	postgresContainer = &container{start: containers.Postgres}
	mysqlContainer    = &container{start: containers.MySQL}
)

func TestMain(m *testing.M) {
	code := m.Run()
	for _, c := range []*container{postgresContainer, mysqlContainer} {
		if c.c != nil {
			_ = c.c.Stop()
		}
	}
	os.Exit(code)
}

// sqlErrorKind describes an error of a database client by the properties that
// an application checks: the code of the database and the sentinel errors.
func sqlErrorKind(err error) string {
	switch {
	case err == nil:
		return "nil"
	case errors.Is(err, sql.ErrTxDone):
		return "sql.ErrTxDone"
	case errors.Is(err, sql.ErrConnDone):
		return "sql.ErrConnDone"
	case errors.Is(err, driver.ErrBadConn):
		return "driver.ErrBadConn"
	case errors.Is(err, pq.ErrInFailedTransaction):
		return "pq.ErrInFailedTransaction"
	case errors.Is(err, pgx.ErrTxCommitRollback):
		return "pgx.ErrTxCommitRollback"
	case errors.Is(err, pgx.ErrTxClosed):
		return "pgx.ErrTxClosed"
	case errors.Is(err, mysql.ErrInvalidConn):
		return "mysql.ErrInvalidConn"
	}
	if pqErr, ok := errors.AsType[*pq.Error](err); ok {
		return "SQLSTATE " + string(pqErr.Code)
	}
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok {
		return "SQLSTATE " + pgErr.Code
	}
	if myErr, ok := errors.AsType[*mysql.MySQLError](err); ok {
		return "MySQL " + string(myErr.SQLState[:])
	}
	return errorKind(err)
}

// sqlStep records the error of a step as its kind. See sqlErrorKind.
func (o *observation) sqlStep(step string, err error) {
	o.add(step, sqlErrorKind(err))
}

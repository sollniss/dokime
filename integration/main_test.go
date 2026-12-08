package integration_test

import (
	"context"
	"database/sql"
	"os"
	"testing"

	"github.com/sollniss/dokime/x/containers"
)

//nolint:gochecknoglobals // TestMain writes these DSNs once, before any test runs.
var (
	pgDSN    string
	mysqlDSN string
)

func TestMain(m *testing.M) {
	os.Exit(testMain(m))
}

// testMain wraps m.Run, so that the deferred calls that stop the containers
// run before [os.Exit].
func testMain(m *testing.M) int {
	ctx := context.Background()

	pg, err := containers.Postgres(ctx, containers.Database("dokime_test"))
	if err != nil {
		panic(err.Error())
	}
	defer pg.Stop()
	pgDSN = pg.DSN
	if schemaErr := initSchema("postgres", pgDSN); schemaErr != nil {
		panic("postgres schema: " + schemaErr.Error())
	}
	if tmplErr := initPgTemplate(ctx, pgDSN); tmplErr != nil {
		panic("postgres template: " + tmplErr.Error())
	}

	my, err := containers.MySQL(ctx, containers.Database("dokime_test"))
	if err != nil {
		panic(err.Error())
	}
	defer my.Stop()
	mysqlDSN = my.DSN
	if schemaErr := initSchema("mysql", mysqlDSN); schemaErr != nil {
		panic("mysql schema: " + schemaErr.Error())
	}

	return m.Run()
}

func initSchema(driverName, dsn string) error {
	db, err := sql.Open(driverName, dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	var ddl string
	switch driverName {
	case "postgres":
		ddl = schemaPostgres
	case "mysql":
		ddl = schemaMySQL
	default:
		ddl = schemaSQLite
	}
	_, err = db.ExecContext(context.Background(), ddl)
	return err
}

func allBackends(t *testing.T) []dbBackend {
	t.Helper()
	return []dbBackend{
		{
			name:    "postgres",
			driver:  "postgres",
			dsn:     func(*testing.T) string { return pgDSN },
			dialect: "postgres",
		},
		{
			name:    "mysql",
			driver:  "mysql",
			dsn:     func(*testing.T) string { return mysqlDSN },
			dialect: "mysql",
		},
		{
			name:    "sqlite",
			driver:  "sqlite",
			dsn:     func(t *testing.T) string { return t.TempDir() + "/test.db" },
			dialect: "sqlite",
		},
	}
}

package containers_test

import (
	"database/sql"
	"testing"

	_ "github.com/go-sql-driver/mysql"
	_ "github.com/lib/pq"

	"github.com/sollniss/dokime/x/containers"
)

func TestPostgres_ServesDatabase(t *testing.T) {
	pg, err := containers.Postgres(t.Context(), containers.Database("shop"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pg.Stop() })
	if got := queryString(t, "postgres", pg.DSN, "SELECT current_database()"); got != "shop" {
		t.Errorf("database = %q, want shop", got)
	}
}

func TestMySQL_ServesDatabase(t *testing.T) {
	my, err := containers.MySQL(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = my.Stop() })
	if got := queryString(t, "mysql", my.DSN, "SELECT DATABASE()"); got != "dokime" {
		t.Errorf("database = %q, want dokime", got)
	}
}

func queryString(t *testing.T, driver, dsn, query string) string {
	t.Helper()
	db, err := sql.Open(driver, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var got string
	if err = db.QueryRowContext(t.Context(), query).Scan(&got); err != nil {
		t.Fatal(err)
	}
	return got
}

package mysqlstore_test

import (
	"database/sql"
	"testing"

	_ "github.com/go-sql-driver/mysql"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/x/mysqlstore"
)

func TestWithDB_DialectOptionReplacesMySQLDialect(t *testing.T) {
	// sql.Open does not connect, so the test needs no server.
	db, err := sql.Open("mysql", "user@tcp(127.0.0.1:1)/test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	if _, err = httpenv.New(nil, mysqlstore.WithDB(db, dokime.WithDialect(mysqlstore.Dialect()))); err != nil {
		t.Fatalf("WithDB with a WithDialect option: %v", err)
	}
}

package pqstore_test

import (
	"database/sql"
	"testing"

	_ "github.com/lib/pq"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/x/pqstore"
)

func TestWithDB_AcceptsOwnDialectOption(t *testing.T) {
	// sql.Open does not connect, so the test needs no server.
	db, err := sql.Open("postgres", "postgres://user@127.0.0.1:1/test?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	if _, err = httpenv.New(nil, pqstore.WithDB(db, dokime.WithDialect(pqstore.Dialect()))); err != nil {
		t.Fatalf("WithDB with a WithDialect option: %v", err)
	}
}

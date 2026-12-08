package integration_test

import (
	"database/sql"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/sqlstore"
)

func TestDefaultDialect_SQLiteDuplicateHasTextOfSQLite(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	schema := schemaSQLite + `; CREATE UNIQUE INDEX items_name ON items (name)`
	if _, err = db.ExecContext(t.Context(), schema); err != nil {
		t.Fatal(err)
	}

	var insertErr error
	env, err := httpenv.New(func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
		appDB := sqlstore.DB(s)
		return http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			name := r.URL.Query().Get("name")
			_, insertErr = appDB.ExecContext(r.Context(), "INSERT INTO items (name) VALUES (?)", name)
		})
	}, sqlstore.WithDB(db))
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		s.App.POST("/?name=a").Expect()
		s.App.POST("/?name=a").Expect()
		// An application that checks the text, as many SQLite applications do.
		const unique = "UNIQUE constraint failed: items.name"
		if insertErr == nil || !strings.Contains(insertErr.Error(), unique) {
			t.Fatalf("real duplicate: %v, want %q", insertErr, unique)
		}

		s.Store[*sql.DB]().On("INSERT items").Times(1).FailDuplicate("items.name")
		s.App.POST("/?name=b").Expect()
		if insertErr == nil || !strings.Contains(insertErr.Error(), unique) {
			t.Errorf("injected duplicate: %v, want %q as in the real error", insertErr, unique)
		}
	})
}

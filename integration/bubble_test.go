package integration_test

import (
	"database/sql"
	"net/http"
	"testing"
	"time"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/sqlstore"
)

func TestRunInBubble_UsesRealDatabases(t *testing.T) {
	for _, backend := range allBackends(t) {
		t.Run(backend.name, func(t *testing.T) {
			env := newBubbleEnv(t, backend)

			env.RunInBubble(t, func(s *httpenv.Session) {
				postItem(s, "before-advance")
				s.Advance(1 * time.Nanosecond)
				postItem(s, "after-advance")

				// The handler stores time.Now, so the rows show the fake clock.
				var items []struct {
					CreatedAt int64 `json:"created_at"`
				}
				s.App.GET("/items").Expect().Status(http.StatusOK).As(&items)
				if len(items) != 2 {
					t.Fatalf("expected 2 items, got %d", len(items))
				}
				if diff := items[1].CreatedAt - items[0].CreatedAt; diff != 1 {
					t.Fatalf("expected 1ns difference, got %d", diff)
				}
			})
		})
	}
}

// newBubbleEnv creates an environment that RunInBubble can use. MySQL and
// SQLite use sqlstore.WithFactory, so that [sql.Open] runs in the bubble. The
// MySQL driver starts a goroutine for each connection. If the *[sql.DB] comes
// from outside the bubble, these goroutines panic. Postgres (lib/pq) has no
// such goroutines.
func newBubbleEnv(t *testing.T, backend dbBackend) *httpenv.Environment {
	t.Helper()
	if backend.dialect == "postgres" {
		return newItemsEnv(t, backend)
	}

	dsn := backend.dsn(t)
	env, err := httpenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			return newItemsHandler(sqlstore.DB(s), backend.dialect)
		},
		sqlstore.WithFactory(func(t *testing.T) *sql.DB {
			db, err := sql.Open(backend.driver, dsn)
			if err != nil {
				t.Fatalf("sql.Open: %v", err)
			}
			createSchema(t, db, backend.dialect)
			return db
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

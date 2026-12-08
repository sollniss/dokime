package integration_test

import (
	"context"
	"database/sql"
	"net/http"
	"testing"
	"time"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/fixture"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/sqlstore"
)

// The tests in this file run the SQL store of sqlstore against real
// databases.

//nolint:gocognit // The nested sub-tests tell 1 scenario in order, level by level.
func TestSQL_SubTestRollsBackToSavepoint(t *testing.T) {
	t.Parallel()
	for _, backend := range allBackends(t) {
		t.Run(backend.name, func(t *testing.T) {
			t.Parallel()
			env := newItemsEnv(t, backend)

			env.Run(t, func(s *httpenv.Session) {
				postItem(s, "level-0")

				s.Run("level-1", func(t *testing.T, l1 *httpenv.Session) {
					postItem(l1, "level-1")
					if got := countItems(t, l1); got != 2 {
						t.Fatalf("level-1: expected 2 rows, got %d", got)
					}

					l1.Run("level-2", func(t *testing.T, l2 *httpenv.Session) {
						postItem(l2, "level-2")
						if got := countItems(t, l2); got != 3 {
							t.Fatalf("level-2: expected 3 rows, got %d", got)
						}
					})

					if got := countItems(t, l1); got != 2 {
						t.Fatalf("level-1 after level-2: expected 2 rows, got %d", got)
					}
				})

				s.Run("sibling", func(t *testing.T, c *httpenv.Session) {
					if got := countItems(t, c); got != 1 {
						t.Fatalf("sibling: expected only the row of level-0, got %d rows", got)
					}
				})

				if got := countItems(t, s); got != 1 {
					t.Fatalf("top level after the sub-tests: expected 1 row, got %d", got)
				}
			})
		})
	}
}

//nolint:gocognit // The nested sub-tests tell 1 scenario in order, level by level.
func TestSQL_AppTransactionsBecomeSavepoints(t *testing.T) {
	t.Parallel()
	for _, backend := range allBackends(t) {
		t.Run(backend.name, func(t *testing.T) {
			t.Parallel()
			env := newItemsEnv(t, backend)

			env.Run(t, func(s *httpenv.Session) {
				// The rollback of the application transaction keeps the row
				// that the application wrote before it.
				postItem(s, "direct")
				s.App.POST("/tx/rollback").JSON(map[string]any{"name": "rolled-back"}).Expect().
					Status(http.StatusOK)
				if got := countItems(t, s); got != 1 {
					t.Fatalf("after rollback: expected 1 row, got %d", got)
				}

				s.App.POST("/tx/commit").JSON(map[string]any{"name": "committed"}).Expect().
					Status(http.StatusCreated)
				if got := countItems(t, s); got != 2 {
					t.Fatalf("after commit: expected 2 rows, got %d", got)
				}

				s.Run("sub", func(t *testing.T, c *httpenv.Session) {
					c.App.POST("/tx/commit").JSON(map[string]any{"name": "sub"}).Expect().
						Status(http.StatusCreated)
					if got := countItems(t, c); got != 3 {
						t.Fatalf("sub: expected 3 rows, got %d", got)
					}

					c.Run("nested", func(t *testing.T, n *httpenv.Session) {
						n.App.POST("/tx/rollback").JSON(map[string]any{"name": "nested"}).Expect().
							Status(http.StatusOK)
						if got := countItems(t, n); got != 3 {
							t.Fatalf("nested: expected 3 rows after rollback, got %d", got)
						}
					})
				})

				// The rollback of the sub-test also removes the row that the
				// application transaction of the sub-test committed.
				if got := countItems(t, s); got != 2 {
					t.Fatalf("top level after the sub-test: expected 2 rows, got %d", got)
				}
			})
		})
	}
}

func TestSQL_ParallelTestsDoNotShareData(t *testing.T) {
	t.Parallel()
	for _, backend := range allBackends(t) {
		if backend.dialect == "sqlite" {
			// SQLite allows 1 write transaction per file, so parallel tests on
			// a shared file wait for each other.
			continue
		}
		t.Run(backend.name, func(t *testing.T) {
			t.Parallel()
			env := newItemsEnv(t, backend)

			for range 5 {
				t.Run("worker", func(t *testing.T) {
					t.Parallel()
					env.Run(t, func(s *httpenv.Session) {
						postItem(s, "parallel-item")
						if got := countItems(t, s); got != 1 {
							t.Fatalf("expected only the own row, got %d rows", got)
						}
					})
				})
			}
		})
	}
}

func TestSQL_FixtureWritesIntoTestTransaction(t *testing.T) {
	t.Parallel()
	for _, backend := range allBackends(t) {
		t.Run(backend.name, func(t *testing.T) {
			t.Parallel()
			dialect := backend.dialect
			env := newItemsEnv(t, backend,
				dokime.WithFixture(func(ctx context.Context, db *sql.DB, modFn func(*Item)) (Item, error) {
					item := Item{Name: "default-item"}
					modFn(&item)
					id, err := insertItem(ctx, db, dialect, item.Name, time.Now().UnixNano())
					item.ID = id
					return item, err
				}),
			)

			env.Run(t, func(s *httpenv.Session) {
				item := s.Fixture[Item](fixture.Set(func(i *Item) { i.Name = "alice" }))
				if item.ID == 0 || item.Name != "alice" {
					t.Fatalf("unexpected fixture %+v", item)
				}
				if got := countItems(t, s); got != 1 {
					t.Fatalf("expected 1 row, got %d", got)
				}

				s.Run("sibling-a", func(t *testing.T, a *httpenv.Session) {
					a.Fixture[Item]()
					if got := countItems(t, a); got != 2 {
						t.Fatalf("sibling a: expected 2 rows, got %d", got)
					}
				})
				s.Run("sibling-b", func(t *testing.T, b *httpenv.Session) {
					if got := countItems(t, b); got != 1 {
						t.Fatalf("sibling b: expected 1 row, got %d", got)
					}
				})
			})
		})
	}
}

// newPostgresSQLEnv creates an environment with a SQL store on the Postgres
// container. Postgres aborts a transaction after an error, so these tests
// check that the per-test transaction does not stay in that state.
func newPostgresSQLEnv(t *testing.T, opts ...dokime.StoreOption) *httpenv.Environment {
	t.Helper()
	db, err := sql.Open("postgres", pgDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
		sqlstore.WithDB(db, opts...),
	)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestSQL_StatementSavepointsKeepTestTransactionAfterError(t *testing.T) {
	t.Parallel()
	// The store detects Postgres by the driver and adds the savepoints.
	env := newPostgresSQLEnv(t)

	env.Run(t, func(s *httpenv.Session) {
		ctx := s.Context()
		db := sqlstore.DB(s)
		if _, err := insertItem(ctx, db, "postgres", "kept", 1); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, "INSERT INTO missing_table VALUES (1)"); err == nil {
			t.Fatal("expected the statement to fail")
		}
		// The error affected only its statement, as on a real *sql.DB.
		if _, err := insertItem(ctx, db, "postgres", "after", 2); err != nil {
			t.Fatalf("the statement after the error must work: %v", err)
		}
		if got := countItems(t, s); got != 2 {
			t.Fatalf("expected 2 rows, got %d", got)
		}

		// The sub-test isolation still works with the savepoints of the
		// statements.
		s.Run("sub", func(t *testing.T, child *httpenv.Session) {
			if _, err := insertItem(child.Context(), sqlstore.DB(child), "postgres", "child", 3); err != nil {
				t.Fatal(err)
			}
		})
		if got := countItems(t, s); got != 2 {
			t.Fatalf("expected the rollback of the sub-test to remove its row, got %d rows", got)
		}
	})
}

func TestSQL_CommitOfFailedTransactionRollsBack(t *testing.T) {
	t.Parallel()
	env := newPostgresSQLEnv(t)

	env.Run(t, func(s *httpenv.Session) {
		ctx := s.Context()
		tx, err := sqlstore.DB(s).BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO items (name) VALUES ('lost')`); err != nil {
			t.Fatal(err)
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO missing_table VALUES (1)"); err == nil {
			t.Fatal("expected the statement to fail")
		}
		if err = tx.Commit(); err == nil {
			t.Fatal("expected the Commit of a failed transaction to fail")
		}
		// If the per-test transaction stays aborted, the count fails.
		if got := countItems(t, s); got != 0 {
			t.Fatalf("expected the failed transaction to roll back, got %d rows", got)
		}
	})
}

//nolint:tparallel // The sub-test uses Isolate, so it must not run in parallel.
func TestBegin_KeepsTransactionAfterErrorOnPostgres(t *testing.T) {
	t.Parallel()
	shared, err := sql.Open("postgres", pgDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = shared.Close() })
	count := func(t *testing.T, db *sql.DB) int {
		t.Helper()
		var n int
		if scanErr := db.QueryRowContext(t.Context(), "SELECT count(*) FROM items").Scan(&n); scanErr != nil {
			t.Fatal(scanErr)
		}
		return n
	}

	// Begin detects Postgres by the driver and adds the statement savepoints,
	// as a session does.
	db := sqlstore.Begin(t, shared)
	ctx := t.Context()
	if _, err = insertItem(ctx, db, "postgres", "kept", 1); err != nil {
		t.Fatal(err)
	}
	if _, err = db.ExecContext(ctx, "INSERT INTO missing_table VALUES (1)"); err == nil {
		t.Fatal("expected the statement to fail")
	}
	if _, err = insertItem(ctx, db, "postgres", "after", 2); err != nil {
		t.Fatalf("the statement after the error must work: %v", err)
	}

	t.Run("sub", func(t *testing.T) {
		sqlstore.Isolate(t, db)
		if _, insertErr := insertItem(t.Context(), db, "postgres", "child", 3); insertErr != nil {
			t.Fatal(insertErr)
		}
		if got := count(t, db); got != 3 {
			t.Fatalf("expected 3 rows in the sub-test, got %d", got)
		}
	})
	if got := count(t, db); got != 2 {
		t.Fatalf("expected the rollback of the sub-test to remove its row, got %d rows", got)
	}
}

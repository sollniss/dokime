package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/fixture"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/x/pgxstore"
)

// The tests in this file run the template store of x/pgxstore against the
// Postgres container. Each test gets a copy of the template database and a
// real *pgxpool.Pool on it.

// pgTemplate is the template database. The other tests connect to dokime_test,
// so dokime_test cannot be the template: a template must have no connections.
const pgTemplate = "dokime_tmpl"

// initPgTemplate creates the template database with the items table.
func initPgTemplate(ctx context.Context, dsn string) error {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return err
	}
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return err
	}
	_, err = conn.Exec(ctx, "CREATE DATABASE "+pgTemplate)
	_ = conn.Close(ctx)
	if err != nil {
		return err
	}

	cfg.Database = pgTemplate
	tmpl, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return err
	}
	defer tmpl.Close(ctx)
	_, err = tmpl.Exec(ctx, schemaPostgres)
	return err
}

func newTemplateEnv(t *testing.T, opts ...dokime.StoreOption) *httpenv.Environment {
	t.Helper()
	env, err := httpenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			return newPoolHandler(pgxstore.Pool(s))
		},
		pgxstore.WithTemplate(pgDSN, pgTemplate, opts...),
	)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

// pgxQuerier is the common part of pgx.Tx and *pgxpool.Pool.
type pgxQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func insertItemPgx(ctx context.Context, db pgxQuerier, name string) (int64, error) {
	var id int64
	err := db.QueryRow(ctx,
		`INSERT INTO items (name, created_at) VALUES ($1, $2) RETURNING id`,
		name, time.Now().UnixNano(),
	).Scan(&id)
	return id, err
}

func countItemsPool(t *testing.T, s *httpenv.Session) int64 {
	t.Helper()
	var n int64
	err := pgxstore.Pool(s).QueryRow(s.Context(), "SELECT COUNT(*) FROM items").Scan(&n)
	if err != nil {
		t.Fatalf("count items: %v", err)
	}
	return n
}

// newPoolHandler creates the items handler. Its "/tx/commit" route runs a real
// transaction on the pool.
func newPoolHandler(db *pgxpool.Pool) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("POST /items", func(w http.ResponseWriter, r *http.Request) {
		name, ok := decodeName(w, r)
		if !ok {
			return
		}
		id, err := insertItemPgx(r.Context(), db, name)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "name": name})
	})

	mux.HandleFunc("POST /tx/commit", func(w http.ResponseWriter, r *http.Request) {
		name, ok := decodeName(w, r)
		if !ok {
			return
		}
		tx, err := db.Begin(r.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		defer func() { _ = tx.Rollback(r.Context()) }() // After Commit, Rollback returns ErrTxClosed.
		if _, insErr := insertItemPgx(r.Context(), tx, name); insErr != nil {
			http.Error(w, insErr.Error(), http.StatusInternalServerError)
			return
		}
		if commitErr := tx.Commit(r.Context()); commitErr != nil {
			http.Error(w, commitErr.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusCreated)
	})

	return mux
}

// databaseExists reports whether the server has a database with the name. It
// takes a context, because a cleanup runs after Go canceled t.Context.
func databaseExists(ctx context.Context, t *testing.T, name string) bool {
	t.Helper()
	conn, err := pgx.Connect(ctx, pgDSN)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer conn.Close(ctx)
	var exists bool
	err = conn.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)", name).Scan(&exists)
	if err != nil {
		t.Fatalf("query pg_database: %v", err)
	}
	return exists
}

func TestPgxTemplate_RunsConcurrentTransactions(t *testing.T) {
	t.Parallel()
	// #region pgx_template
	env, err := httpenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			return newPoolHandler(pgxstore.Pool(s)) // pgxstore.Pool(s) returns the *pgxpool.Pool of the test.
		},
		pgxstore.WithTemplate(pgDSN, pgTemplate),
	)
	// #endregion
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		// Each worker runs its own transaction on the pool.
		errs := s.Concurrent(8, func(_ dokime.TestingT, s *httpenv.Session, _ int) error {
			tx, txErr := pgxstore.Pool(s).Begin(s.Context())
			if txErr != nil {
				return txErr
			}
			if _, insErr := insertItemPgx(s.Context(), tx, "worker"); insErr != nil {
				_ = tx.Rollback(s.Context())
				return insErr
			}
			return tx.Commit(s.Context())
		})
		for i, workerErr := range errs {
			if workerErr != nil {
				t.Fatalf("worker %d: %v", i, workerErr)
			}
		}
		if got := countItemsPool(t, s); got != 8 {
			t.Fatalf("expected 8 committed rows, got %d", got)
		}
	})
}

func TestPgxTemplate_EachRunStartsFromTemplate(t *testing.T) {
	t.Parallel()
	env := newTemplateEnv(t)

	env.Run(t, func(s *httpenv.Session) {
		postItem(s, "run1-data")
		if got := countItemsPool(t, s); got != 1 {
			t.Fatalf("expected 1 row, got %d", got)
		}
	})

	env.Run(t, func(s *httpenv.Session) {
		if got := countItemsPool(t, s); got != 0 {
			t.Fatalf("expected an empty copy of the template, got %d rows", got)
		}
	})
}

func TestPgxTemplate_SubTestGetsOwnCopy(t *testing.T) {
	t.Parallel()
	env := newTemplateEnv(t)

	env.Run(t, func(s *httpenv.Session) {
		postItem(s, "parent-seed")

		s.Run("first-child", func(t *testing.T, c *httpenv.Session) {
			// The handler commits a real transaction. The copy of the database
			// still isolates it.
			c.App.POST("/tx/commit").JSON(map[string]any{"name": "first-only"}).Expect().
				Status(http.StatusCreated)
			if got := countItemsPool(t, c); got != 2 {
				t.Fatalf("first child: expected 2 rows, got %d", got)
			}

			c.Run("grandchild", func(t *testing.T, g *httpenv.Session) {
				postItem(g, "grandchild")
				if got := countItemsPool(t, g); got != 3 {
					t.Fatalf("grandchild: expected 3 rows, got %d", got)
				}
			})
			if got := countItemsPool(t, c); got != 2 {
				t.Fatalf("first child after grandchild: expected 2 rows, got %d", got)
			}
		})

		s.Run("second-child", func(t *testing.T, c *httpenv.Session) {
			if got := countItemsPool(t, c); got != 1 {
				t.Fatalf("second child: expected 1 row, got %d", got)
			}
		})

		if got := countItemsPool(t, s); got != 1 {
			t.Fatalf("parent after children: expected 1 row, got %d", got)
		}
	})
}

func TestPgxTemplate_FixtureWritesIntoTestDatabase(t *testing.T) {
	t.Parallel()
	env := newTemplateEnv(t,
		// #region pgx_fixtures
		dokime.WithFixture(func(ctx context.Context, pool *pgxpool.Pool, modFn func(*Item)) (Item, error) {
			item := Item{Name: "default-item"}
			modFn(&item) // The caller can change any field.
			id, err := insertItemPgx(ctx, pool, item.Name)
			if err != nil {
				return Item{}, err
			}
			item.ID = id
			return item, nil
		}),
		// #endregion
	)

	env.Run(t, func(s *httpenv.Session) {
		// The pool finds the database of the test through the context, so the
		// fixture must get a context of the session.
		item := s.Fixture[Item](fixture.Set(func(i *Item) { i.Name = "alice" }))
		if item.ID == 0 || item.Name != "alice" {
			t.Fatalf("unexpected fixture %+v", item)
		}
		if got := countItemsPool(t, s); got != 1 {
			t.Fatalf("expected 1 row, got %d", got)
		}
	})
}

func TestPgxTemplate_DropsDatabaseAfterTest(t *testing.T) {
	t.Parallel()
	env := newTemplateEnv(t)

	var database string
	ctx := context.WithoutCancel(t.Context())
	// Go runs the cleanups in reverse order. The test registers this cleanup
	// before env.Run registers the cleanup of dokime, so this cleanup runs
	// after dokime removed the database.
	t.Cleanup(func() {
		if database == "" {
			t.Fatal("the test did not record the database")
		}
		if databaseExists(ctx, t, database) {
			t.Errorf("expected dokime to drop the database %s", database)
		}
	})

	env.Run(t, func(s *httpenv.Session) {
		database = pgxstore.Pool(s).Config().ConnConfig.Database
		if !strings.HasPrefix(database, "dokime_copy_") {
			t.Fatalf("unexpected database name %q", database)
		}
		if !databaseExists(s.Context(), t, database) {
			t.Fatalf("expected the database %s to exist during the test", database)
		}
	})
}

func TestPgxTemplate_HeldConnectionFailsSubTest(t *testing.T) {
	t.Parallel()
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		httpenv.Run(t, nil, func(s *httpenv.Session) {
			// The application holds a connection while a sub-test starts.
			// Postgres cannot copy a database with connections.
			conn, err := pgxstore.Pool(s).Acquire(s.Context())
			if err != nil {
				t.Fatal(err)
			}
			s.Run("sub", func(*testing.T, *httpenv.Session) {})
			conn.Release()
		}, pgxstore.WithTemplate(pgDSN, pgTemplate))
	})

	if !failed {
		t.Fatal("a held connection at the start of a sub-test must fail the test")
	}
	if !strings.Contains(out, "must release all connections to that database") {
		t.Fatalf("expected the held connection to be reported, output:\n%s", out)
	}
}

func TestPgxTemplate_ParallelSubTestsGetOwnCopies(t *testing.T) {
	t.Parallel()
	env := newTemplateEnv(t)

	env.Run(t, func(s *httpenv.Session) {
		postItem(s, "parent-seed")
		for range 4 {
			s.Run("parallel", func(t *testing.T, c *httpenv.Session) {
				t.Parallel()
				// The handler uses the pool of the top-level test. The context
				// of the request names the sub-test, so dokime connects the
				// call to the database of the sub-test.
				postItem(c, "sub-item")
				if got := countItemsPool(t, c); got != 2 {
					t.Fatalf("expected the seed row and the own row, got %d", got)
				}
			})
		}
	})
}

func TestPgxTemplate_ContextWithoutSessionUsesDatabaseOfPool(t *testing.T) {
	// t.Context() has no session. The pool has only 1 possible database while
	// no sub-test has a copy of that database.
	t.Parallel()
	env := newTemplateEnv(t)

	env.Run(t, func(s *httpenv.Session) {
		root := pgxstore.Pool(s)
		insert := func(pool *pgxpool.Pool, name string) error {
			_, err := pool.Exec(t.Context(), `INSERT INTO items (name) VALUES ($1)`, name)
			return err
		}
		if err := insert(root, "before"); err != nil {
			t.Fatalf("call before the sub-test: %v", err)
		}
		s.Run("sub", func(t *testing.T, c *httpenv.Session) {
			// The call can belong to the parent or to the sub-test.
			err := insert(root, "during")
			if err == nil || !strings.Contains(err.Error(), "no dokime session") {
				t.Fatalf("expected the call on the parent pool to fail, got %v", err)
			}
			// The pool of the sub-test has 1 database.
			if err = insert(pgxstore.Pool(c), "sub"); err != nil {
				t.Fatalf("call on the pool of the sub-test: %v", err)
			}
			if got := countItemsPool(t, c); got != 2 {
				t.Fatalf("expected the row of the parent and the row of the sub-test, got %d", got)
			}
		})
		if err := insert(root, "after"); err != nil {
			t.Fatalf("call after the sub-test: %v", err)
		}
		if got := countItemsPool(t, s); got != 2 {
			t.Fatalf("expected the 2 rows of the parent, got %d", got)
		}
	})
}

func TestPgxTemplate_MigratorTemplateIsReused(t *testing.T) {
	t.Parallel()
	migrator := pgxstore.SQLMigrator(schemaPostgres)
	newEnv := func(t *testing.T) *httpenv.Environment {
		t.Helper()
		env, err := httpenv.New(
			func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
				return newPoolHandler(pgxstore.Pool(s))
			},
			pgxstore.WithMigrator(pgDSN, migrator),
		)
		if err != nil {
			t.Fatal(err)
		}
		return env
	}

	var template string
	newEnv(t).Run(t, func(s *httpenv.Session) {
		postItem(s, "migrated")
		if got := countItemsPool(t, s); got != 1 {
			t.Fatalf("expected 1 row in the migrated database, got %d", got)
		}
		// The test database comes from the template of the migrator.
		conn, err := pgx.Connect(s.Context(), pgDSN)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(s.Context())
		err = conn.QueryRow(s.Context(),
			"SELECT datname FROM pg_database WHERE datistemplate AND datname LIKE 'dokime\\_tpl\\_%'",
		).Scan(&template)
		if err != nil {
			t.Fatalf("expected a template of the migrator: %v", err)
		}
	})

	// A second environment with the same migrator reuses the template.
	newEnv(t).Run(t, func(s *httpenv.Session) {
		if got := countItemsPool(t, s); got != 0 {
			t.Fatalf("expected an empty copy of the template, got %d rows", got)
		}
	})
	if !databaseExists(t.Context(), t, template) {
		t.Fatalf("expected the template %s to stay", template)
	}
}

func TestPgxTemplate_ParallelTestsGetOwnDatabases(t *testing.T) {
	t.Parallel()
	env := newTemplateEnv(t)

	for range 4 {
		t.Run("parallel_worker", func(t *testing.T) {
			t.Parallel()
			env.Run(t, func(s *httpenv.Session) {
				postItem(s, "parallel-item")
				if got := countItemsPool(t, s); got != 1 {
					t.Fatalf("expected 1 row, got %d", got)
				}
			})
		})
	}
}

func TestDropLeftoverCopies_DropsStrayCopies(t *testing.T) {
	// DropLeftoverCopies keeps the databases of the tests that run at the
	// same time, so this test can be parallel.
	t.Parallel()
	const stray = "dokime_copy_stray_from_test"
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, pgDSN)
	if err != nil {
		t.Fatal(err)
	}
	if _, execErr := conn.Exec(ctx, "CREATE DATABASE "+stray); execErr != nil {
		t.Fatal(execErr)
	}
	_ = conn.Close(ctx)

	n, err := pgxstore.DropLeftoverCopies(ctx, pgDSN)
	if err != nil {
		t.Fatal(err)
	}
	if n < 1 {
		t.Fatalf("expected at least the stray database to be dropped, got %d", n)
	}
	if databaseExists(ctx, t, stray) {
		t.Fatalf("expected %s to be dropped", stray)
	}
}

func TestDropLeftoverCopies_KeepsCopiesOfRunningProcesses(t *testing.T) {
	// Another test process can run at the same time, for example the tests
	// of another package.
	t.Parallel()
	const (
		run  = "dokime_copy_running_process"
		live = run + "_1"
		dead = "dokime_copy_ended_process_1"
	)
	// While the process runs, its connection to the maintenance database has
	// the run name as application_name, as the connection of WithTemplate.
	cfg, err := pgx.ParseConfig(pgDSN)
	if err != nil {
		t.Fatal(err)
	}
	cfg.RuntimeParams["application_name"] = run
	admin, err := pgx.ConnectConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx := context.WithoutCancel(t.Context())
		_, _ = admin.Exec(ctx, "DROP DATABASE IF EXISTS "+live+" WITH (FORCE)")
		_ = admin.Close(ctx)
	})
	for _, name := range []string{live, dead} {
		if _, execErr := admin.Exec(t.Context(), "CREATE DATABASE "+name); execErr != nil {
			t.Fatal(execErr)
		}
	}

	if _, err = pgxstore.DropLeftoverCopies(t.Context(), pgDSN); err != nil {
		t.Fatal(err)
	}
	if !databaseExists(t.Context(), t, live) {
		t.Errorf("the database of the running process %s must stay", live)
	}
	if databaseExists(t.Context(), t, dead) {
		t.Errorf("the database of the ended process %s must be dropped", dead)
	}
}

func TestPgxTemplate_RecordsStatements(t *testing.T) {
	t.Parallel()
	env := newTemplateEnv(t)

	env.Run(t, func(s *httpenv.Session) {
		ctx := s.Context()
		pool := pgxstore.Pool(s)
		db := s.Store[*pgxpool.Pool]()

		if _, err := pool.Exec(ctx, `INSERT INTO items (name) VALUES ('plain')`); err != nil {
			t.Fatal(err)
		}
		if c := db.Calls("INSERT items").Count(1).Last(); c.Rows != 1 || c.Tx != 0 {
			t.Errorf("INSERT: rows %d, tx %d, want 1 row outside a transaction", c.Rows, c.Tx)
		}

		// The statements of a transaction have the ID of the transaction.
		err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			_, execErr := tx.Exec(ctx, `UPDATE items SET name = 'tx'`)
			return execErr
		})
		if err != nil {
			t.Fatal(err)
		}
		db.Calls("tx").Count(2).SameTx()
		if c := db.Calls("UPDATE items").Count(1).Last(); c.Tx == 0 || c.Rows != 1 {
			t.Errorf("UPDATE: rows %d, tx %d, want 1 row in a transaction", c.Rows, c.Tx)
		}

		// A statement after the transaction has no transaction.
		if got := countItemsPool(t, s); got != 1 {
			t.Fatalf("expected 1 row, got %d", got)
		}
		if c := db.Calls("SELECT items").Last(); c.Tx != 0 || c.Rows != 1 {
			t.Errorf("SELECT: rows %d, tx %d, want 1 row outside a transaction", c.Rows, c.Tx)
		}
	})
}

func TestPgxTemplate_RecordsBatchAndCopy(t *testing.T) {
	t.Parallel()
	env := newTemplateEnv(t)

	env.Run(t, func(s *httpenv.Session) {
		ctx := s.Context()
		pool := pgxstore.Pool(s)
		db := s.Store[*pgxpool.Pool]()

		// Each statement of a batch has its own call.
		if _, err := pool.Exec(ctx, `INSERT INTO items (name) VALUES ('plain')`); err != nil {
			t.Fatal(err)
		}
		b := &pgx.Batch{}
		b.Queue("BEGIN")
		b.Queue(`INSERT INTO items (name) VALUES ('batch')`)
		b.Queue("COMMIT")
		b.Queue(`DELETE FROM items WHERE name = 'batch'`)
		if err := pool.SendBatch(ctx, b).Close(); err != nil {
			t.Fatal(err)
		}
		if c := db.Calls("INSERT items").Count(2).Last(); c.Tx == 0 {
			t.Error("the INSERT of the batch must be in the transaction of the batch")
		}
		if c := db.Calls("DELETE items").Count(1).Last(); c.Tx != 0 || c.Rows != 1 {
			t.Errorf("DELETE: rows %d, tx %d, want 1 row after the COMMIT of the batch", c.Rows, c.Tx)
		}

		n, err := pool.CopyFrom(ctx, pgx.Identifier{"items"}, []string{"name"},
			pgx.CopyFromRows([][]any{{"a"}, {"b"}}))
		if err != nil || n != 2 {
			t.Fatalf("CopyFrom: %d, %v", n, err)
		}
		if c := db.Calls("COPY items").Count(1).Last(); c.Rows != 2 {
			t.Errorf("COPY: rows %d, want 2", c.Rows)
		}
	})
}

func TestPgxTemplate_RecordsPreparedAndFailedStatements(t *testing.T) {
	t.Parallel()
	env := newTemplateEnv(t)

	env.Run(t, func(s *httpenv.Session) {
		ctx := s.Context()
		pool := pgxstore.Pool(s)
		db := s.Store[*pgxpool.Pool]()

		// A call with the name of a prepared statement records its text.
		conn, err := pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Release()
		if _, err = conn.Conn().Prepare(ctx, "del", `DELETE FROM items WHERE name = $1`); err != nil {
			t.Fatal(err)
		}
		if _, err = conn.Exec(ctx, "del", "a"); err != nil {
			t.Fatal(err)
		}
		db.Calls("DELETE items").Count(1)

		// A statement with an error is a call. ContextWithoutStoreCalls hides a
		// call.
		if _, err = pool.Exec(ctx, `DELETE FROM missing_table`); err == nil {
			t.Fatal("expected the statement to fail")
		}
		db.Calls("DELETE missing_table").Count(1)
		if _, err = pool.Exec(dokime.ContextWithoutStoreCalls(ctx), `DELETE FROM items`); err != nil {
			t.Fatal(err)
		}
		db.Calls("DELETE items").Count(1)
	})
}

func TestPgxTemplate_SubTestSeesOwnStatements(t *testing.T) {
	t.Parallel()
	env := newTemplateEnv(t)

	env.Run(t, func(s *httpenv.Session) {
		postItem(s, "parent")
		s.Run("sub", func(_ *testing.T, c *httpenv.Session) {
			db := c.Store[*pgxpool.Pool]()
			db.Calls("INSERT items").None()
			postItem(c, "sub")
			db.Calls("INSERT items").Count(1)
		})
		s.Store[*pgxpool.Pool]().Calls("INSERT items").Count(2)
	})
}

// countingTracer counts the queries of the application.
type countingTracer struct{ queries atomic.Int64 }

func (c *countingTracer) TraceQueryStart(
	ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData,
) context.Context {
	c.queries.Add(1)
	return ctx
}

func (*countingTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestPgxTemplate_TracerOfApplicationSeesCalls(t *testing.T) {
	t.Parallel()
	tracer := &countingTracer{}
	env := newTemplateEnv(t, pgxstore.WithPoolConfig(func(cfg *pgxpool.Config) {
		cfg.ConnConfig.Tracer = tracer
	}))

	env.Run(t, func(s *httpenv.Session) {
		if _, err := pgxstore.Pool(s).Exec(s.Context(), "SELECT 1"); err != nil {
			t.Fatal(err)
		}
		s.Store[*pgxpool.Pool]().Calls("SELECT").Count(1)
		if got := tracer.queries.Load(); got != 1 {
			t.Fatalf("the tracer of the application saw %d queries, want 1", got)
		}
	})
}

func TestPgxTemplate_WarmCopiesAreCleanForEachTest(t *testing.T) {
	// The test runs 1 at a time, so the second run uses a ready copy.
	migrator := pgxstore.SQLMigrator(schemaPostgres + "\n-- warm copies")
	env, err := httpenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			return newPoolHandler(pgxstore.Pool(s))
		},
		pgxstore.WithMigrator(pgDSN, migrator, pgxstore.WithWarmCopies(2)),
	)
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		t.Run("run", func(t *testing.T) {
			env.Run(t, func(s *httpenv.Session) {
				if got := countItemsPool(t, s); got != 0 {
					t.Fatalf("the copy must have no rows of an earlier test, got %d", got)
				}
				postItem(s, "x")
				s.Run("sub", func(t *testing.T, c *httpenv.Session) {
					if got := countItemsPool(t, c); got != 1 {
						t.Fatalf("the sub-test must see the row of its parent, got %d", got)
					}
				})
			})
		})
		// DropLeftoverCopies must keep the copies of a process that runs,
		// also between 2 tests. The sleep lets the goroutine of the copies end,
		// so only the connection of the pool shows that the process runs.
		time.Sleep(500 * time.Millisecond)
		if _, dropErr := pgxstore.DropLeftoverCopies(t.Context(), pgDSN); dropErr != nil {
			t.Fatal(dropErr)
		}
	}
}

// sql_test.go holds the examples of the guide for the SQL store and for
// fixtures. The database uses a driver that does nothing, so the examples need
// no database server.

package examples_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/fixture"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/sqlstore"
)

// nopDriver is a database/sql driver that does not fail for any statement.
type (
	nopDriver struct{}
	nopConn   struct{}
	nopTx     struct{}
	nopStmt   struct{}
	nopResult struct{}
	nopRows   struct{}
)

func (nopDriver) Open(string) (driver.Conn, error)         { return nopConn{}, nil }
func (nopConn) Prepare(string) (driver.Stmt, error)        { return nopStmt{}, nil }
func (nopConn) Close() error                               { return nil }
func (nopConn) Begin() (driver.Tx, error)                  { return nopTx{}, nil }
func (nopTx) Commit() error                                { return nil }
func (nopTx) Rollback() error                              { return nil }
func (nopStmt) Close() error                               { return nil }
func (nopStmt) NumInput() int                              { return -1 }
func (nopStmt) Exec([]driver.Value) (driver.Result, error) { return nopResult{}, nil }
func (nopStmt) Query([]driver.Value) (driver.Rows, error)  { return nopRows{}, nil }
func (nopResult) LastInsertId() (int64, error)             { return 1, nil }
func (nopResult) RowsAffected() (int64, error)             { return 1, nil }
func (nopRows) Columns() []string                          { return nil }
func (nopRows) Close() error                               { return nil }
func (nopRows) Next([]driver.Value) error                  { return io.EOF }

var registerNopDriver sync.Once //nolint:gochecknoglobals // sql.Register can register a name only once.

// openTestDB opens a database for the examples.
func openTestDB() *sql.DB {
	registerNopDriver.Do(func() { sql.Register("readmedb", nopDriver{}) })
	db, err := sql.Open("readmedb", "")
	if err != nil {
		panic(err)
	}
	return db
}

// newAppHandler creates the application on the per-test database.
func newAppHandler(db *sql.DB) http.Handler {
	next := newHandler()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			_, _ = db.ExecContext(r.Context(), "INSERT INTO audit_log (path) VALUES (?)", r.URL.Path)
		}
		next.ServeHTTP(w, r)
	})
}

type User struct {
	ID   int
	Name string
}

func TestWithDB_GivesAppPerTestDB(t *testing.T) {
	db := openTestDB()
	// #region sql_db
	env, err := httpenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			return newAppHandler(sqlstore.DB(s)) // sqlstore.DB(s) returns the per-test *sql.DB.
		},
		sqlstore.WithDB(db),
	)
	// #endregion
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		s.App.POST("/users").JSON(createUserRequest{Name: "alice"}).Expect().
			Status(http.StatusCreated)
		s.Store[*sql.DB]().Calls("INSERT audit_log").Count(1)
	})
}

func TestWithFactory_OpensDBPerTest(t *testing.T) {
	// WithFactory is for databases that have no shared connection pool.
	// #region sql_factory
	env, err := httpenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			return newAppHandler(sqlstore.DB(s))
		},
		sqlstore.WithFactory(func(_ *testing.T) *sql.DB {
			return openTestDB() // For example, call sql.Open with the driver "sqlite".
		}),
	)
	// #endregion
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		s.App.POST("/users").JSON(createUserRequest{Name: "alice"}).Expect().
			Status(http.StatusCreated)
		s.Store[*sql.DB]().Calls("INSERT audit_log").Count(1)
	})
}

func TestFixture_AppliesModifier(t *testing.T) {
	db := openTestDB()
	// #region fixtures
	env, err := httpenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			return newAppHandler(sqlstore.DB(s))
		},
		sqlstore.WithDB(db,
			dokime.WithFixture(func(ctx context.Context, db *sql.DB, mod func(*User)) (User, error) {
				u := User{Name: "default-name"}
				mod(&u) // The caller can change any field.
				_, err := db.ExecContext(ctx, "INSERT INTO users (name) VALUES (?)", u.Name)
				return u, err
			}),
		),
	)
	// #endregion
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		// #region fixture_use
		alice := s.Fixture[User](fixture.Set(func(u *User) { u.Name = "alice" }))

		s.App.DELETE("/users/" + alice.Name).Expect().Status(http.StatusNoContent)
		// #endregion
	})
}

type Post struct {
	ID     int
	UserID int
	Title  string
}

func TestWithLinks_CreatesRequiredEntity(t *testing.T) {
	db := openTestDB()

	// #region links
	// postAuthor says that a post needs an author. With Required, a call to
	// s.Fixture for a Post also creates the user.
	postAuthor := fixture.NewLink(func(p *Post, u User) { p.UserID = u.ID }, fixture.Required())
	// #endregion

	var userNames []string
	env, err := httpenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler { return newAppHandler(sqlstore.DB(s)) },
		sqlstore.WithDB(db,
			dokime.WithFixture(func(ctx context.Context, db *sql.DB, mod func(*User)) (User, error) {
				u := User{Name: "default-name"}
				mod(&u)
				userNames = append(userNames, u.Name)
				u.ID = len(userNames) // A real fixture reads the ID from the database.
				_, err := db.ExecContext(ctx, "INSERT INTO users (name) VALUES (?)", u.Name)
				return u, err
			}),
			dokime.WithFixture(func(ctx context.Context, db *sql.DB, mod func(*Post)) (Post, error) {
				p := Post{Title: "default-title"}
				mod(&p)
				_, err := db.ExecContext(ctx, "INSERT INTO posts (user_id, title) VALUES (?, ?)",
					p.UserID, p.Title)
				return p, err
			}),
		),
		dokime.WithLinks(postAuthor),
	)
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		// #region link_use
		// One call creates the post and the user that the post needs. The Set
		// function changes the user.
		post := s.Fixture[Post](fixture.Set(func(u *User) { u.Name = "alice" }))

		s.App.GET(fmt.Sprintf("/users/%d", post.UserID)).Expect().Status(http.StatusOK)

		// The 3 posts share the same author.
		author := s.Fixture[User]()
		s.FixtureN[Post](3, fixture.For(author))

		s.App.DELETE("/users/" + author.Name).Expect().Status(http.StatusNoContent)
		// #endregion
		// The link created "alice" for the first post. The 3 posts reuse the author.
		if want := []string{"alice", "default-name"}; !slices.Equal(userNames, want) {
			t.Errorf("created users = %q, want %q", userNames, want)
		}
	})
}

func TestStoreSpanCalls_CountsRequestStatements(t *testing.T) {
	env, err := httpenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler { return newAppHandler(sqlstore.DB(s)) },
		sqlstore.WithDB(openTestDB()),
	)
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		// #region store_calls
		db := s.Store[*sql.DB]()
		resp := s.App.POST("/users").JSON(createUserRequest{Name: "alice"}).Expect().
			Status(http.StatusCreated)

		db.SpanCalls(resp.Span(), "INSERT audit_log").Count(1)
		db.SpanCalls(resp.Span(), "read *").AtMost(2) // No N+1 queries.
		db.Calls("DELETE *").None()
		// #endregion
	})
}

func TestStoreOn_InjectsFaults(t *testing.T) {
	env, err := httpenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler { return newAppHandler(sqlstore.DB(s)) },
		sqlstore.WithDB(openTestDB()),
	)
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		// #region store_rules
		db := s.Store[*sql.DB]()
		// The first INSERT fails, as after a conflict with another transaction.
		db.On("INSERT audit_log").Times(1).Fail(dokime.FaultConflict)
		// The COMMIT runs, but its answer does not reach the application.
		db.On("COMMIT").AfterEffect().Fail(dokime.FaultConnLost)
		// Each read waits for 2 seconds. In a bubble, the wait uses the fake clock.
		db.On("read *").Delay(2 * time.Second)
		// #endregion

		s.App.POST("/users").JSON(createUserRequest{Name: "alice"}).Expect().
			Status(http.StatusCreated)
		if !db.Calls("INSERT audit_log").Last().Injected {
			t.Error("the rule did not fail the INSERT")
		}
	})
}

// openUsersDB opens a SQLite database with a users table.
func openUsersDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", t.TempDir()+"/users.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err = db.Exec(`CREATE TABLE users (name TEXT PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	return db
}

func newUsersApp(db *sql.DB) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /users", func(w http.ResponseWriter, r *http.Request) {
		var req createUserRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if _, err := db.ExecContext(r.Context(), "INSERT INTO users (name) VALUES (?)", req.Name); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusCreated)
	})
	mux.HandleFunc("DELETE /users/{name}", func(w http.ResponseWriter, r *http.Request) {
		res, err := db.ExecContext(r.Context(), "DELETE FROM users WHERE name = ?", r.PathValue("name"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if n, _ := res.RowsAffected(); n == 0 {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /users/{name}", func(w http.ResponseWriter, r *http.Request) {
		var name string
		err := db.QueryRowContext(r.Context(), "SELECT name FROM users WHERE name = ?", r.PathValue("name")).Scan(&name)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			http.NotFound(w, r)
		case err != nil:
			http.Error(w, err.Error(), http.StatusInternalServerError)
		default:
			_ = json.NewEncoder(w).Encode(createUserRequest{Name: name})
		}
	})
	return mux
}

func TestBegin_IsolatesSubTest(t *testing.T) {
	shared := openUsersDB(t)
	count := func() (n int) {
		if err := shared.QueryRow("SELECT count(*) FROM users").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	t.Run("run", func(t *testing.T) {
		// #region standalone_sql
		db := sqlstore.Begin(t, shared)
		if _, err := db.Exec("INSERT INTO users (name) VALUES ('alice')"); err != nil {
			t.Fatal(err)
		}

		t.Run("create bob", func(t *testing.T) {
			sqlstore.Isolate(t, db)
			if _, err := db.Exec("INSERT INTO users (name) VALUES ('bob')"); err != nil {
				t.Fatal(err)
			}
		})
		// The rollback of the sub-test removed bob. When the test ends,
		// Begin rolls back the user alice.
		// #endregion

		var n int
		if err := db.QueryRow("SELECT count(*) FROM users").Scan(&n); err != nil || n != 1 {
			t.Fatalf("users in the test = %d, %v, want 1", n, err)
		}
	})
	if n := count(); n != 0 {
		t.Errorf("users after the test = %d, want 0", n)
	}
}

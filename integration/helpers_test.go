package integration_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
	_ "github.com/lib/pq"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/sqlstore"

	_ "modernc.org/sqlite"
)

const (
	schemaPostgres = `CREATE TABLE IF NOT EXISTS items (id SERIAL PRIMARY KEY, name TEXT NOT NULL, created_at BIGINT NOT NULL DEFAULT 0)`
	schemaMySQL    = "CREATE TABLE IF NOT EXISTS items (id INT AUTO_INCREMENT PRIMARY KEY, name VARCHAR(255) NOT NULL, created_at BIGINT NOT NULL DEFAULT 0)"
	schemaSQLite   = `CREATE TABLE IF NOT EXISTS items (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, created_at BIGINT NOT NULL DEFAULT 0)`
)

func createSchema(t *testing.T, db *sql.DB, dialect string) {
	t.Helper()
	var ddl string
	switch dialect {
	case "postgres":
		ddl = schemaPostgres
	case "mysql":
		ddl = schemaMySQL
	default:
		ddl = schemaSQLite
	}
	if _, err := db.ExecContext(t.Context(), ddl); err != nil {
		t.Fatalf("createSchema(%s): %v", dialect, err)
	}
}

type dbBackend struct {
	name    string
	driver  string
	dsn     func(t *testing.T) string
	dialect string
}

func insertItem(ctx context.Context, db *sql.DB, dialect, name string, createdAt int64) (int64, error) {
	if dialect == "postgres" {
		var id int64
		err := db.QueryRowContext(ctx, `INSERT INTO items (name, created_at) VALUES ($1, $2) RETURNING id`, name, createdAt).
			Scan(&id)
		return id, err
	}
	result, err := db.ExecContext(ctx, "INSERT INTO items (name, created_at) VALUES (?, ?)", name, createdAt)
	if err != nil {
		return 0, err
	}
	return result.LastInsertId()
}

func insertItemTx(ctx context.Context, tx *sql.Tx, dialect, name string, createdAt int64) error {
	if dialect == "postgres" {
		var id int64
		return tx.QueryRowContext(ctx, `INSERT INTO items (name, created_at) VALUES ($1, $2) RETURNING id`, name, createdAt).
			Scan(&id)
	}
	_, err := tx.ExecContext(ctx, "INSERT INTO items (name, created_at) VALUES (?, ?)", name, createdAt)
	return err
}

type Item struct {
	ID   int64
	Name string
}

// countItems returns the number of rows that the SQL store of the session
// sees. dokime does not record the statement, so the recorded statements stay
// the same.
func countItems(t *testing.T, s *httpenv.Session) int64 {
	t.Helper()
	var n int64
	ctx := dokime.ContextWithoutStoreCalls(s.Context())
	if err := sqlstore.DB(s).QueryRowContext(ctx, "SELECT COUNT(*) FROM items").Scan(&n); err != nil {
		t.Fatalf("count items: %v", err)
	}
	return n
}

func postItem(s *httpenv.Session, name string) {
	s.App.POST("/items").JSON(map[string]any{"name": name}).Expect().Status(http.StatusCreated)
}

func decodeName(w http.ResponseWriter, r *http.Request) (string, bool) {
	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return "", false
	}
	return req.Name, true
}

// newItemsHandler creates the items application. "POST /items" inserts a row
// directly. "POST /tx/commit" and "POST /tx/rollback" insert a row in a
// transaction of the application and then commit or roll back that
// transaction.
func newItemsHandler(db *sql.DB, dialect string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /items", createItemHandler(db, dialect))
	mux.HandleFunc("GET /items", listItemsHandler(db))
	mux.HandleFunc("POST /tx/commit", insertInTxHandler(db, dialect, true, http.StatusCreated))
	mux.HandleFunc("POST /tx/rollback", insertInTxHandler(db, dialect, false, http.StatusOK))
	return mux
}

// createItemHandler returns the handler of "POST /items".
func createItemHandler(db *sql.DB, dialect string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name, ok := decodeName(w, r)
		if !ok {
			return
		}
		id, err := insertItem(r.Context(), db, dialect, name, time.Now().UnixNano())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "name": name})
	}
}

// listItemsHandler returns the handler of "GET /items".
func listItemsHandler(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rows, err := db.QueryContext(r.Context(), "SELECT id, name, created_at FROM items ORDER BY id")
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		defer rows.Close()
		var items []map[string]any
		for rows.Next() {
			var id, createdAt int64
			var name string
			if scanErr := rows.Scan(&id, &name, &createdAt); scanErr != nil {
				http.Error(w, scanErr.Error(), http.StatusInternalServerError)
				return
			}
			items = append(items, map[string]any{"id": id, "name": name, "created_at": createdAt})
		}
		if rowsErr := rows.Err(); rowsErr != nil {
			http.Error(w, rowsErr.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(items)
	}
}

// insertInTxHandler returns a handler that inserts a row in a transaction of
// the application. If commit is true, the handler commits the transaction.
// Otherwise it rolls the transaction back. On success, the handler writes
// status.
func insertInTxHandler(db *sql.DB, dialect string, commit bool, status int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name, ok := decodeName(w, r)
		if !ok {
			return
		}
		tx, err := db.BeginTx(r.Context(), nil)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if insErr := insertItemTx(r.Context(), tx, dialect, name, time.Now().UnixNano()); insErr != nil {
			_ = tx.Rollback()
			http.Error(w, insErr.Error(), http.StatusInternalServerError)
			return
		}
		end := tx.Rollback
		if commit {
			end = tx.Commit
		}
		if endErr := end(); endErr != nil {
			http.Error(w, endErr.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(status)
	}
}

func newItemsEnv(t *testing.T, backend dbBackend, opts ...dokime.StoreOption) *httpenv.Environment {
	t.Helper()
	db, err := sql.Open(backend.driver, backend.dsn(t))
	if err != nil {
		t.Fatalf("sql.Open(%s): %v", backend.name, err)
	}
	t.Cleanup(func() { _ = db.Close() })
	createSchema(t, db, backend.dialect)

	env, err := httpenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			return newItemsHandler(sqlstore.DB(s), backend.dialect)
		},
		sqlstore.WithDB(db, opts...),
	)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

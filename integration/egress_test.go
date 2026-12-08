package integration_test

import (
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/sqlstore"
)

// notifierHandler returns an application that writes a row and then sends a
// request to an upstream. So 1 request uses both the database and the egress.
func notifierHandler(db *sql.DB, dialect string, client *http.Client) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("POST /items", func(w http.ResponseWriter, r *http.Request) {
		name, ok := decodeName(w, r)
		if !ok {
			return
		}

		id, err := insertItem(r.Context(), db, dialect, name, 0)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}

		req, err := http.NewRequestWithContext(
			r.Context(), http.MethodPost,
			"https://notify.example/v1/events",
			strings.NewReader(`{"name":"`+name+`"}`),
		)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		req.Header.Set("Content-Type", "application/json")

		resp, err := client.Do(req)
		if err != nil {
			http.Error(w, "notifier unreachable", http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]int64{"id": id})
	})

	return mux
}

func notifyStub() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/events", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	})
	return mux
}

func newNotifierEnv(t *testing.T, backend dbBackend) *httpenv.Environment {
	t.Helper()
	db, err := sql.Open(backend.driver, backend.dsn(t))
	if err != nil {
		t.Fatalf("open %s: %v", backend.name, err)
	}
	t.Cleanup(func() { _ = db.Close() })
	createSchema(t, db, backend.dialect)

	env, err := httpenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			return notifierHandler(sqlstore.DB(s), backend.dialect, httpenv.EgressClientFor(s))
		},
		sqlstore.WithDB(db),
		httpenv.WithUpstream("notify.example", notifyStub()),
	)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestRun_IsolatesDatabaseAndEgress(t *testing.T) {
	t.Parallel()
	for _, backend := range allBackends(t) {
		t.Run(backend.name, func(t *testing.T) {
			t.Parallel()
			env := newNotifierEnv(t, backend)

			// Each run must start with an empty table and an empty egress
			// history. Each run must see its own row and request.
			for _, name := range []string{"first", "second"} {
				t.Run(name, func(t *testing.T) {
					env.Run(t, func(s *httpenv.Session) {
						if got := countItems(t, s); got != 0 {
							t.Fatalf("expected an empty table, got %d rows", got)
						}
						s.HTTPUpstream("notify.example").Calls("POST /v1/events").None()

						postItem(s, "widget")

						if got := countItems(t, s); got != 1 {
							t.Fatalf("expected the row of the run, got %d rows", got)
						}
						s.HTTPUpstream("notify.example").Calls("POST /v1/events").
							Count(1).
							Last().Status(http.StatusAccepted)
					})
				})
			}
		})
	}
}

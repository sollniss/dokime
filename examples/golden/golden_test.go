// Package golden_test holds the example of the guide that compares responses
// and calls with golden files of go-snaps. The snapshots are in
// __snapshots__/golden_test.snap. The command UPDATE_SNAPS=true go test writes
// them again.
package golden_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/gkampitakis/go-snaps/match"
	"github.com/gkampitakis/go-snaps/snaps"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/examples/tour/userapi"
	"github.com/sollniss/dokime/fixture"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/sqlstore"
)

var env *httpenv.Environment

func TestMain(m *testing.M) {
	os.Exit(run(m))
}

func run(m *testing.M) int {
	dir, err := os.MkdirTemp("", "golden")
	if err != nil {
		return setupFailed(err)
	}
	defer os.RemoveAll(dir)

	db, err := userapi.Open(filepath.Join(dir, "users.db"))
	if err != nil {
		return setupFailed(err)
	}
	defer db.Close()

	env, err = httpenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			return userapi.New(sqlstore.DB(s), httpenv.EgressClientFor(s))
		},
		sqlstore.WithDB(db, dokime.WithFixture(insertUser)),
		httpenv.WithUpstream("verify.example", verifyFake(), dokime.WithName("verify")),
	)
	if err != nil {
		return setupFailed(err)
	}
	// #region golden_clean
	code := m.Run()

	// snaps.Clean reports the snapshots of tests that no longer exist. With
	// UPDATE_SNAPS=clean, it removes them. Sort keeps the order of the
	// snapshots in the file stable.
	dirty, err := snaps.Clean(m, snaps.CleanOpts{Sort: true})
	if err != nil {
		return setupFailed(err)
	}
	if dirty {
		return 1
	}
	return code
	// #endregion
}

func setupFailed(err error) int {
	fmt.Fprintln(os.Stderr, "setup:", err)
	return 1
}

func TestVerifyUser_Golden(t *testing.T) {
	env.Run(t, func(s *httpenv.Session) {
		// #region golden
		// The test sets the values that go into the snapshot. Values from
		// s.Rand() can change with a new version of dokime.
		alice := s.Fixture[userapi.User](fixture.Set(func(u *userapi.User) {
			u.Name = "alice"
			u.Email = "alice@example.com"
		}))

		resp := s.App.POST(fmt.Sprintf("/users/%d/verify", alice.ID)).Expect().
			Status(http.StatusOK)

		// The response. match.Any replaces the ID, because on some databases
		// the ID depends on the tests that ran before.
		snaps.MatchJSON(t, resp.Body(), match.Any("id"))

		// The request that the application sent to the fake upstream.
		check := s.HTTPUpstream("verify").Calls("POST /v1/checks").Count(1).Last()
		snaps.MatchJSON(t, check.Sent().Body())
		// #endregion
	})
}

func verifyFake() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/checks", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]bool{"valid": true})
	})
	return mux
}

func insertUser(ctx context.Context, db *sql.DB, mod func(*userapi.User)) (userapi.User, error) {
	s, _ := dokime.SessionFromContext(ctx)
	name := "user-" + dokime.CoreOf(s).Rand().String(6)
	u := userapi.User{Name: name, Email: name + "@example.com"}
	mod(&u)
	res, err := db.ExecContext(ctx,
		"INSERT INTO users (name, email) VALUES (?, ?)", u.Name, u.Email)
	if err != nil {
		return u, err
	}
	u.ID, err = res.LastInsertId()
	return u, err
}

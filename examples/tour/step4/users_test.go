package step4_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/examples/tour/userapi"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/sqlstore"
)

var env *httpenv.Environment

func TestMain(m *testing.M) {
	os.Exit(run(m))
}

func run(m *testing.M) int {
	dir, err := os.MkdirTemp("", "users")
	if err != nil {
		return setupFailed(err)
	}
	defer os.RemoveAll(dir)

	db, err := userapi.Open(filepath.Join(dir, "users.db"))
	if err != nil {
		return setupFailed(err)
	}
	defer db.Close()

	// #region tour_upstream_register
	env, err = httpenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			// httpenv.EgressClientFor(s) sends the requests of the application
			// to the fakes. The application keeps its production URLs.
			return userapi.New(sqlstore.DB(s), httpenv.EgressClientFor(s))
		},
		sqlstore.WithDB(db, dokime.WithFixture(insertUser)),
		// A fake upstream for the host verify.example. The fake is a plain
		// http.Handler.
		httpenv.WithUpstream("verify.example", verifyFake(), dokime.WithName("verify")),
	)
	// #endregion
	if err != nil {
		return setupFailed(err)
	}
	return m.Run()
}

func setupFailed(err error) int {
	fmt.Fprintln(os.Stderr, "setup:", err)
	return 1
}

// #region tour_upstream_fake
// verifyFake accepts every email address.
func verifyFake() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/checks", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]bool{"valid": true})
	})
	return mux
}

// #endregion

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

// #region tour_upstream
func TestVerifyUser(t *testing.T) {
	env.Run(t, func(s *httpenv.Session) {
		alice := s.Fixture[userapi.User]()

		var verified userapi.User
		s.App.POST(fmt.Sprintf("/users/%d/verify", alice.ID)).Expect().
			Status(http.StatusOK).
			As(&verified)
		if !verified.Verified {
			t.Error("the user is not verified")
		}

		// The fake recorded the call of the application.
		s.HTTPUpstream("verify").Calls("POST /v1/checks").Count(1).Last().
			Sent().ContentType("application/json")
	})
}

func TestVerifyUser_UpstreamIsDown(t *testing.T) {
	env.Run(t, func(s *httpenv.Session) {
		alice := s.Fixture[userapi.User]()

		// A rule answers in place of the fake, for this test only.
		s.Egress().On("POST https://verify.example/v1/checks").
			Respond(http.StatusServiceUnavailable, `{"error":"down"}`)

		s.App.POST(fmt.Sprintf("/users/%d/verify", alice.ID)).Expect().
			Status(http.StatusBadGateway)
	})
}

// #endregion

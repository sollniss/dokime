package step5_test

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
	"github.com/sollniss/dokime/x/jsonq"
)

// #region tour_response
// Resp is the response type of the tests. ResponseBase gives it the methods
// of a response, such as Status. JSONExt adds JSON queries, such as
// JSON("name").String("alice").
type Resp struct {
	httpenv.ResponseBase[*Resp]
	jsonq.JSONExt[*Resp]
}

// Verified checks that the response is the user with the verified flag. A
// failure points to the line that calls Verified.
func (r *Resp) Verified(name string) *Resp {
	r.Response.T.Helper()
	return r.Status(http.StatusOK).
		JSON("name").String(name).
		JSON("verified").Bool(true)
}

// Session is the session type of NewWithResponse.
type Session = httpenv.ResponseSession[*Resp]

var env *dokime.EnvironmentOf[*Session]

// #endregion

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

	// #region tour_response_env
	env, err = httpenv.NewWithResponse[*Resp](
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			return userapi.New(sqlstore.DB(s), httpenv.EgressClientFor(s))
		},
		sqlstore.WithDB(db, dokime.WithFixture(insertUser)),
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

// #region tour_response_use
func TestVerifyUser(t *testing.T) {
	env.Run(t, func(s *Session) {
		alice := s.Fixture[userapi.User]()

		s.App.POST(fmt.Sprintf("/users/%d/verify", alice.ID)).Expect().
			Verified(alice.Name)

		s.HTTPUpstream("verify").Calls("POST /v1/checks").Count(1)
	})
}

// #endregion

package step6_test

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

type Resp struct {
	httpenv.ResponseBase[*Resp]
	jsonq.JSONExt[*Resp]
}

func (r *Resp) Verified(name string) *Resp {
	r.Response.T.Helper()
	return r.Status(http.StatusOK).
		JSON("name").String(name).
		JSON("verified").Bool(true)
}

// #region tour_session
// Session is the session of the tests. The embedded mixins add methods:
// CallsAs adds HTTPUpstream and Egress, with calls of the type *Resp.
// DBMixin adds DB.
type Session struct {
	dokime.SessionBase[*Session]
	httpenv.CallsAs[*Resp]
	sqlstore.DBMixin

	App httpenv.AppOf[*httpenv.DefaultRequest[*Resp], *Resp]
}

// Verify sends the request that verifies the user u.
func (s *Session) Verify(u userapi.User) *Resp {
	return s.App.POST(fmt.Sprintf("/users/%d/verify", u.ID)).Expect()
}

// VerifiedInDB reads the verified flag of the user u from the database.
func (s *Session) VerifiedInDB(u userapi.User) bool {
	s.T().Helper()
	var verified bool
	err := s.DB().QueryRowContext(s.Context(),
		"SELECT verified FROM users WHERE id = ?", u.ID).Scan(&verified)
	if err != nil {
		s.T().Fatal(err)
	}
	return verified
}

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

	// #region tour_session_env
	env, err = dokime.NewCustomEnvironment(
		// The factory builds the application and returns the session.
		func(_ *testing.T, s *dokime.FactoryContext) *Session {
			app := userapi.New(sqlstore.DB(s), httpenv.EgressClientFor(s))
			return &Session{App: httpenv.NewAppOf[*httpenv.DefaultRequest[*Resp], *Resp](s, app)}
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

// #region tour_session_use
func TestVerifyUser(t *testing.T) {
	env.Run(t, func(s *Session) {
		alice := s.Fixture[userapi.User]()

		s.Verify(alice).Verified(alice.Name)

		if !s.VerifiedInDB(alice) {
			t.Error("the database has no verified flag for the user")
		}
		// The recorded call has the type *Resp, so JSON works on the
		// response of the fake too.
		s.HTTPUpstream("verify").Calls("POST /v1/checks").Count(1).Last().
			JSON("valid").Bool(true)
	})
}

// #endregion

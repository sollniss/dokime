package step3_test

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"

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

	// #region tour_fixture_register
	env, err = httpenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			return userapi.New(sqlstore.DB(s), http.DefaultClient)
		},
		sqlstore.WithDB(db,
			dokime.WithFixture(insertUser), // s.Fixture[userapi.User] calls insertUser.
		),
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

// #region tour_fixture
// insertUser creates a user with default values. mod changes the fields that
// matter to a test. The defaults come from the Rand of the session, so each
// run of a test gets the same values.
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

// #endregion

// #region tour_subsessions
func TestDeleteUser(t *testing.T) {
	env.Run(t, func(s *httpenv.Session) {
		alice := s.Fixture[userapi.User](fixture.Set(func(u *userapi.User) {
			u.Name = "alice"
		}))
		path := fmt.Sprintf("/users/%d", alice.ID)

		// s.Run starts a sub-session in a savepoint. A sub-session sees
		// alice, but not the changes of another sub-session.
		s.Run("deletes the user", func(_ *testing.T, s *httpenv.Session) {
			s.App.DELETE(path).Expect().Status(http.StatusNoContent)
			s.App.GET(path).Expect().Status(http.StatusNotFound)
		})
		s.Run("still finds the user", func(_ *testing.T, s *httpenv.Session) {
			s.App.GET(path).Expect().Status(http.StatusOK)
		})
	})
}

// #endregion

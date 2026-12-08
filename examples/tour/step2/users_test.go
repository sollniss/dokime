package step2_test

import (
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

// #region tour_environment
// env is the environment of all tests of the package.
var env *httpenv.Environment

func TestMain(m *testing.M) {
	os.Exit(run(m))
}

// run returns the exit code, so that its deferred cleanups run before
// [os.Exit].
func run(m *testing.M) int {
	dir, err := os.MkdirTemp("", "users")
	if err != nil {
		return setupFailed(err)
	}
	defer os.RemoveAll(dir)

	// 1 database for all tests.
	db, err := userapi.Open(filepath.Join(dir, "users.db"))
	if err != nil {
		return setupFailed(err)
	}
	defer db.Close()

	env, err = httpenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			// sqlstore.DB(s) is the database inside the transaction of
			// the test.
			return userapi.New(sqlstore.DB(s), http.DefaultClient)
		},
		sqlstore.WithDB(db),
	)
	if err != nil {
		return setupFailed(err)
	}
	return m.Run()
}

// #endregion

func setupFailed(err error) int {
	fmt.Fprintln(os.Stderr, "setup:", err)
	return 1
}

// #region tour_isolation
// TestCreateUser and TestCreateUser_NameIsTaken both create the user "alice".
// The name must be unique. Each test runs in its own transaction. dokime rolls
// the transaction back at the end of the test. So no test sees the alice of
// the other test.
func TestCreateUser(t *testing.T) {
	env.Run(t, func(s *httpenv.Session) {
		s.App.POST("/users").JSON(userapi.NewUser{Name: "alice"}).Expect().
			Status(http.StatusCreated)
	})
}

func TestCreateUser_NameIsTaken(t *testing.T) {
	env.Run(t, func(s *httpenv.Session) {
		s.App.POST("/users").JSON(userapi.NewUser{Name: "alice"}).Expect().
			Status(http.StatusCreated)
		s.App.POST("/users").JSON(userapi.NewUser{Name: "alice"}).Expect().
			Status(http.StatusConflict)
	})
}

// #endregion

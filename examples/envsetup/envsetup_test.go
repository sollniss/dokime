// Package envsetup_test holds the example of the guide that creates the
// environment once and uses it in every test. The example uses a real TestMain.
package envsetup_test

import (
	"net/http"
	"os"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
)

// #region env_setup
// env is the environment for all tests. Create it once, in TestMain.
var env *httpenv.Environment

func TestMain(m *testing.M) {
	var err error
	env, err = httpenv.New(func(_ *testing.T, _ *dokime.FactoryContext) http.Handler {
		return newHandler()
	})
	if err != nil {
		panic(err)
	}
	os.Exit(m.Run())
}

// TestFoo uses the shared environment, as every other test does.
func TestFoo(t *testing.T) {
	env.Run(t, func(s *httpenv.Session) {
		// s.App is an *App that dokime binds to the session of this test.
		s.App.GET("/users/alice").Expect().Status(http.StatusOK)
	})
}

// #endregion

func newHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /users/{id}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	return mux
}

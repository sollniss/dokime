// Package lazyenv_test holds the example of the guide that creates the
// environment on its first use. The package has no TestMain.
package lazyenv_test

import (
	"net/http"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
)

// #region lazy_env
// env is the environment for the tests that use it. dokime calls the
// function once, when the first of these tests starts.
var env = dokime.NewLazyEnv(func() (*httpenv.Environment, error) {
	// Put the code that opens the database or starts the containers here.
	return httpenv.New(func(_ *testing.T, _ *dokime.FactoryContext) http.Handler {
		return newHandler()
	})
})

// TestFoo uses the environment. A test that does not use it, for example a
// unit test in the same package, does not create it.
func TestFoo(t *testing.T) {
	env.Run(t, func(s *httpenv.Session) {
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

// httpexpect_test.go holds the example of the guide that uses only the
// x/httpexpect extension.

package examples_test

import (
	"net/http"
	"testing"

	"github.com/sollniss/dokime"
	dokimehttpexpect "github.com/sollniss/dokime/x/httpexpect"
)

func TestHTTPExpectEnv_ChainsAssertions(t *testing.T) {
	// #region httpexpect_standalone
	env, err := dokimehttpexpect.New(func(_ *testing.T, _ *dokime.FactoryContext) http.Handler {
		return newHandler()
	})
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *dokimehttpexpect.Session) {
		s.App.HTTPExpect().GET("/users/alice").
			Expect().
			Status(http.StatusOK).
			JSON().Object().HasValue("name", "alice")

		// The request methods of dokime, such as DELETE, are also available.
		// If you do not need a chain of httpexpect methods, use them.
		s.App.DELETE("/users/alice").Expect().Status(http.StatusNoContent)
	})
	// #endregion
}

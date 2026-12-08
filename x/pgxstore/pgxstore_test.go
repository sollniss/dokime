package pgxstore_test

import (
	"net/http"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/x/pgxstore"
)

// The tests of the stores are in the files with the internal tests and in the
// integration module, which has a real database.

func TestPool_PanicsWithoutStore(t *testing.T) {
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
	)
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *httpenv.Session) {
		defer func() {
			if recover() == nil {
				t.Error("Pool must panic when the environment has no pgx store")
			}
		}()
		_ = pgxstore.Pool(s)
	})
}

// session_mixin_test.go holds the example of the guide for the helpers that
// other packages add to a session.

package examples_test

import (
	"database/sql"
	"net/http"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/sqlstore"
)

// #region session_mixin
type ShopSession struct {
	dokime.SessionBase[*ShopSession]
	// DBMixin is an embedded mixin, so its methods become methods of the
	// session: s.DB().
	sqlstore.DBMixin

	App httpenv.App
}

// Users is a method of your own, with a name of your choice.
func (s *ShopSession) Users() *sql.DB { return sqlstore.DB(s) }

// #endregion

func TestDBMixin_GivesSessionDBMethod(t *testing.T) {
	env, envErr := dokime.NewCustomEnvironment(
		func(_ *testing.T, s *dokime.FactoryContext) *ShopSession {
			return &ShopSession{App: httpenv.NewApp(s, newUsersApp(sqlstore.DB(s)))}
		},
		sqlstore.WithDB(openUsersDB(t)),
	)
	if envErr != nil {
		t.Fatal(envErr)
	}

	env.Run(t, func(s *ShopSession) {
		// #region session_mixin_use
		s.App.POST("/users").JSON(createUserRequest{Name: "alice"}).
			Expect().Status(http.StatusCreated)

		// The function, the mixin, and your own method give the same
		// database.
		for _, db := range []*sql.DB{sqlstore.DB(s), s.DB(), s.Users()} {
			var n int
			err := db.QueryRowContext(s.Context(), "SELECT count(*) FROM users").Scan(&n)
			if err != nil || n != 1 {
				t.Errorf("users = %d, %v, want 1", n, err)
			}
		}
		// #endregion
	})
}

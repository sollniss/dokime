package step1_test

import (
	"fmt"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/sollniss/dokime/examples/tour/userapi"
	"github.com/sollniss/dokime/httpenv"
)

func TestCreateUser(t *testing.T) {
	db, err := userapi.Open(filepath.Join(t.TempDir(), "users.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	// httpenv.Run serves the real handler of the application on an HTTP
	// server and gives the test a session. s.App sends requests to the
	// application. Expect sends the request. Status checks the response.
	httpenv.Run(t, userapi.New(db, http.DefaultClient), func(s *httpenv.Session) {
		var alice userapi.User
		s.App.POST("/users").
			JSON(userapi.NewUser{Name: "alice", Email: "alice@example.com"}).
			Expect().
			Status(http.StatusCreated).
			As(&alice) // Decode the JSON body into alice.

		s.App.GET(fmt.Sprintf("/users/%d", alice.ID)).Expect().Status(http.StatusOK)
		s.App.GET("/users/0").Expect().Status(http.StatusNotFound)
	})
}

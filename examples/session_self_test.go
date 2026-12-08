// session_self_test.go shows helpers that embed dokime.Self. Each helper can
// reach its session, also in sub-tests and in Concurrent workers.

package examples_test

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/examples/internal/scenario"
	"github.com/sollniss/dokime/httpenv"
)

// shopSession is a custom session that gives the test its API as a set of
// helpers.
type shopSession struct {
	dokime.SessionBase[*shopSession]

	App httpenv.App

	Users   users
	Admin   admin
	Journal scenario.Journal[*shopSession]
}

// users is a helper. Its methods name the steps of the test and use the App.
type users struct{ dokime.Self[*shopSession] }

// SignUp creates a user through the API and returns the ID of the user.
func (u users) SignUp(name string) string {
	u.Owner.Journal.Stepf("sign up %s", name)
	var created struct {
		ID string `json:"id"`
	}
	u.Owner.App.POST("/users").
		JSON(createUserRequest{Name: name, Email: name + "@example.com"}).
		Expect().Status(http.StatusCreated).
		As(&created)
	return created.ID
}

func (u users) MustExist(id string) {
	u.Owner.App.GET("/users/" + id).Expect().Status(http.StatusOK)
}

// admin uses another helper through the same Owner. The helpers have no start
// order, so any helper can use any other helper.
type admin struct{ dokime.Self[*shopSession] }

func (a admin) SeedUsers(names ...string) []string {
	ids := make([]string, 0, len(names))
	for _, name := range names {
		ids = append(ids, a.Owner.Users.SignUp(name))
	}
	return ids
}

func newShopEnv(t *testing.T) *dokime.EnvironmentOf[*shopSession] {
	t.Helper()
	env, err := dokime.NewCustomEnvironment(
		func(_ *testing.T, s *dokime.FactoryContext) *shopSession {
			// The factory creates only the App. SessionBase and every helper start as
			// zero values.
			return &shopSession{App: httpenv.NewApp(s, newHandler())}
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestSelf_HelpersShareOwner(t *testing.T) {
	newShopEnv(t).Run(t, func(s *shopSession) {
		id := s.Users.SignUp("alice")
		s.Users.MustExist(id)

		for _, id := range s.Admin.SeedUsers("bob", "carol") {
			s.Users.MustExist(id)
		}
	})
}

func TestSelf_FollowsSubTestsAndWorkers(t *testing.T) {
	newShopEnv(t).Run(t, func(s *shopSession) {
		// #region typed_run_concurrent
		// SessionBase gives Run the session type, so you do not write a Run
		// method.
		s.Run("helpers report to the sub-test", func(t *testing.T, s *shopSession) {
			if s.Users.Owner.T() != t {
				t.Fatal("helper must be bound to the sub-test's session")
			}
			s.Users.MustExist(s.Users.SignUp("dave"))
		})

		// SessionBase also gives Concurrent the session type, so each worker can
		// use its own helpers.
		ids := s.Concurrent(3, func(_ dokime.TestingT, w *shopSession, i int) string {
			return w.Users.SignUp(fmt.Sprintf("worker-%d", i))
		})
		if want := []string{"worker-0", "worker-1", "worker-2"}; !slices.Equal(ids, want) {
			t.Errorf("ids = %v, want %v", ids, want)
		}
		// #endregion
	})
}

func TestJournal_ForksWithSession(t *testing.T) {
	newShopEnv(t).Run(t, func(s *shopSession) {
		s.Users.SignUp("erin")

		s.Run("child", func(t *testing.T, s *shopSession) {
			s.Users.SignUp("frank")
			if got, want := s.Journal.Steps(), []string{"sign up erin", "sign up frank"}; !slices.Equal(got, want) {
				t.Fatalf("child steps: got %v, want %v", got, want)
			}
		})

		if got, want := s.Journal.Steps(), []string{"sign up erin"}; !slices.Equal(got, want) {
			t.Fatalf("a sub-test's steps must stay in the sub-test: got %v, want %v", got, want)
		}
	})
}

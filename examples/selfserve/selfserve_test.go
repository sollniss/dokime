package selfserve_test

import (
	"database/sql"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/examples/selfserve"
	"github.com/sollniss/dokime/examples/tour/userapi"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/netfault"
	"github.com/sollniss/dokime/sqlstore"
)

// env starts the application with Signups set to true. closed starts it with
// Signups set to false.
var env, closed *httpenv.Environment

func TestMain(m *testing.M) {
	os.Exit(run(m))
}

func run(m *testing.M) int {
	dir, err := os.MkdirTemp("", "selfserve")
	if err != nil {
		return setupFailed(err)
	}
	defer os.RemoveAll(dir)
	db, err := userapi.Open(filepath.Join(dir, "users.db"))
	if err != nil {
		return setupFailed(err)
	}
	defer db.Close()

	// #region register_driver
	// The application opens its database with sql.Open("dokime", ...). Each
	// statement then runs in the transaction of its test.
	sqlstore.RegisterDriver("dokime")
	// #endregion

	// #region server_at
	env, err = httpenv.New(func(t *testing.T, c *dokime.FactoryContext) http.Handler {
		cfg, _ := dokime.EnvValue[selfserve.Config](c)
		cfg.Addr = httpenv.FreeAddr()
		cfg.DBDriver = "dokime"
		srv, startErr := selfserve.Start(cfg)
		if startErr != nil {
			t.Fatal(startErr)
		}
		t.Cleanup(srv.Stop)
		// The application serves HTTP itself, so the test sends its requests
		// to the address of the application.
		return httpenv.ServerAt("http://" + cfg.Addr)
	}, sqlstore.WithDB(db), dokime.WithEnvValue(selfserve.Config{Signups: true}),
		// The application calls verify.example with http.DefaultClient. Each
		// session points the default transport to its fakes.
		httpenv.WithUpstream("verify.example", verifyFake(), dokime.WithName("verify")),
		dokime.WithGlobal(func(s dokime.Session) func() {
			prev := http.DefaultTransport
			http.DefaultTransport = httpenv.EgressClientFor(s).Transport
			return func() { http.DefaultTransport = prev }
		}),
		netfault.WithFaults("verify"))
	// #endregion
	if err != nil {
		return setupFailed(err)
	}

	// #region env_with
	// The environment closed is env with another configuration of the
	// application.
	closed, err = env.With(dokime.WithEnvValue(selfserve.Config{Signups: false}))
	// #endregion
	if err != nil {
		return setupFailed(err)
	}
	return m.Run()
}

// verifyFake answers that each email address is valid.
func verifyFake() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"valid":true}`))
	})
}

func setupFailed(err error) int {
	fmt.Fprintln(os.Stderr, "setup:", err)
	return 1
}

// TestCreateUser and TestCreateUser_NameIsTaken both create the user "alice".
// The name must be unique. The statements of the application run in the
// transaction of each test, so the tests do not see the alice of each other.
func TestCreateUser(t *testing.T) {
	env.Run(t, func(s *httpenv.Session) {
		s.App.POST("/users").JSON(userapi.NewUser{Name: "alice"}).Expect().
			Status(http.StatusCreated)
		s.Store[*sql.DB]().Calls("INSERT users").Count(1)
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

func TestCreateUser_SignupsAreClosed(t *testing.T) {
	closed.Run(t, func(s *httpenv.Session) {
		s.App.POST("/users").JSON(userapi.NewUser{Name: "alice"}).Expect().
			Status(http.StatusForbidden)
		s.Store[*sql.DB]().Calls("INSERT users").None()
	})
}

func TestCreateUser_SubSessionsRollBack(t *testing.T) {
	env.Run(t, func(s *httpenv.Session) {
		s.Run("first", func(_ *testing.T, s *httpenv.Session) {
			s.App.POST("/users").JSON(userapi.NewUser{Name: "bob"}).Expect().
				Status(http.StatusCreated)
		})
		// The savepoint of the sub-session rolled back the first bob.
		s.App.POST("/users").JSON(userapi.NewUser{Name: "bob"}).Expect().
			Status(http.StatusCreated)
	})
}

func TestVerifyUser_CallsTheFake(t *testing.T) {
	env.Run(t, func(s *httpenv.Session) {
		var alice userapi.User
		s.App.POST("/users").JSON(userapi.NewUser{Name: "alice", Email: "a@example.com"}).Expect().
			Status(http.StatusCreated).As(&alice)
		s.App.POST(fmt.Sprintf("/users/%d/verify", alice.ID)).Expect().Status(http.StatusOK)
		s.HTTPUpstream("verify").Calls("POST /v1/checks").Count(1)
	})
}

func TestVerifyUser_ConnectionResetGivesBadGateway(t *testing.T) {
	env.Run(t, func(s *httpenv.Session) {
		var alice userapi.User
		s.App.POST("/users").JSON(userapi.NewUser{Name: "alice", Email: "a@example.com"}).Expect().
			Status(http.StatusCreated).As(&alice)
		netfault.NetworkFor(s, "verify").Add(netfault.ResetAfter(netfault.Downstream, 0))
		s.App.POST(fmt.Sprintf("/users/%d/verify", alice.ID)).Expect().Status(http.StatusBadGateway)
	})
}

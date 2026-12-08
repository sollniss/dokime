// Package httpenv_test holds the example regions that godocsync copies into
// the godoc comments of package httpenv. To copy your changes into the godoc
// comments, run the sync-docs task.
package httpenv_test

import (
	"net/http"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/internal/docs/authx"
	"github.com/sollniss/dokime/internal/docs/jsonq"
	"github.com/sollniss/dokime/internal/docs/redis"
)

// Environment (environment.go).

func WithRedis(
	client *redis.Client,
	opts ...dokime.StoreOption,
) dokime.EnvironmentOption {
	return dokime.EnvironmentOptionFunc(
		func(c *dokime.EnvironmentConfig) error {
			opt := dokime.WithStore(client, opts...)
			return opt.Apply(c)
		},
	)
}

// HTTP apps (http_app.go).

// #example AppOf
type MyReq struct {
	httpenv.RequestBase[*MyReq, *MyResp]
	// AuthExt adds builder methods,
	// for example WithBearer.
	authx.AuthExt[*MyReq]
}

type MyResp struct {
	httpenv.ResponseBase[*MyResp]
	// JSONExt adds response assertions,
	// for example JSON.
	jsonq.JSONExt[*MyResp]
}

// #endexample

// Request mixins (mixin.go).

// #example RequestMixinBase
type AuthExt[Self httpenv.RequestMixin] struct {
	*httpenv.RequestMixinBase[Self]
}

func (e *AuthExt[Self]) WithBearer(tok string) Self {
	e.Request = e.Request.
		Header("Authorization", "Bearer "+tok)
	return e.Owner
}

// #endexample

// The package documentation (doc.go).

func _() {
	var t *testing.T
	var env *httpenv.Environment

	// #example package
	env.Run(t, func(s *httpenv.Session) {
		s.App.POST("/users").
			JSON(map[string]string{"name": "alice"}).
			Expect().
			Status(http.StatusCreated)
	})
	// #endexample
}

// Session is the custom session type of the examples.
type Session struct {
	dokime.SessionBase[*Session]
	httpenv.CallsAs[*httpenv.DefaultResponse]

	App httpenv.App
}

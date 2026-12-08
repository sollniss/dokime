package dokimex

import (
	"net/http"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/netfault"
	"github.com/sollniss/dokime/sqlstore"
	"github.com/sollniss/dokime/x/fake"
	"github.com/sollniss/dokime/x/htmlq"
	"github.com/sollniss/dokime/x/jsonq"
)

// Response is the response mixin with all extensions of this package. It
// combines [httpenv.ResponseBase], [jsonq.JSONExt], and [htmlq.HTMLExt]. All
// chain methods return *Response.
type Response struct {
	httpenv.ResponseBase[*Response]

	jsonq.JSONExt[*Response]
	htmlq.HTMLExt[*Response]
}

// Request is the default builder, bound to [*Response].
type Request = httpenv.DefaultRequest[*Response]

// App is an HTTP app with all extensions of this package. Its builder
// methods return responses that have the JSON and HTML methods.
type App = httpenv.AppOf[*Request, *Response]

// Session is the per-test handle that each test body gets. It embeds these
// types:
//
//   - [dokime.SessionBase]
//   - [fake.FakeMixin]
//   - [sqlstore.DBMixin]
//   - [netfault.NetworkMixin]
//   - [httpenv.CallsAs]
//
// The recorded calls
// have the type [*Response], so the JSON and HTML assertions also apply to the
// outbound requests.
type Session struct {
	dokime.SessionBase[*Session]
	fake.FakeMixin
	sqlstore.DBMixin
	netfault.NetworkMixin
	httpenv.CallsAs[*Response]

	App App
}

// Environment is the environment type that creates [*Session] values.
type Environment = dokime.EnvironmentOf[*Session]

// New creates an [Environment] with [*Session] as the session type.
// All extensions are available from the start, also in sub-sessions.
func New(
	factory func(t *testing.T, c *dokime.FactoryContext) http.Handler,
	opts ...dokime.EnvironmentOption,
) (*Environment, error) {
	return dokime.NewCustomEnvironment(
		func(t *testing.T, c *dokime.FactoryContext) *Session {
			// SessionBase and the mixins keep their zero value.
			// NewCustomEnvironment binds them.
			return &Session{
				App: httpenv.NewAppOf[*Request, *Response](c, factory(t, c)),
			}
		},
		opts...,
	)
}

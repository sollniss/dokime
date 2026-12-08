package authx

import "github.com/sollniss/dokime/httpenv"

// AuthExt is a request mixin that you can use together with other mixins. It
// adds methods for the Authorization header. These methods return the
// composite type Self, so the chain continues.
type AuthExt[Self httpenv.RequestMixin] struct {
	*httpenv.RequestMixinBase[Self]
}

// WithBearer sets the Authorization header to the value "Bearer <token>".
func (e *AuthExt[Self]) WithBearer(token string) Self {
	e.Request = e.Request.Header("Authorization", "Bearer "+token)
	return e.Owner
}

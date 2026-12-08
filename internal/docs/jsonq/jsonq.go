package jsonq

import "github.com/sollniss/dokime/httpenv"

// JSONExt replaces the response mixin of x/jsonq. This type has no methods.
type JSONExt[Self httpenv.ResponseMixin] struct {
	*httpenv.ResponseBase[Self]
}

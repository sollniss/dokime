package myapp

import (
	"database/sql"
	"net/http"
)

// Deps holds the values that the factory gives to an application. HTTP is the
// outbound HTTP client, for example the client of httpenv.EgressClientFor,
// which records each call.
type Deps struct {
	HTTP *http.Client
}

// New replaces the function that creates the application. New returns an
// empty [http.ServeMux].
func New(_ *sql.DB, _ ...Deps) http.Handler { return http.NewServeMux() }

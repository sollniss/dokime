package sqlstore

import (
	"database/sql"

	"github.com/sollniss/dokime/ext"
)

// DBMixin gives a custom session the method DB. Embed it in a session that
// [dokime.NewCustomEnvironment] creates. The function [DB] works without the
// mixin.
type DBMixin struct {
	s ext.SessionRef
}

// DB returns the database of the session, as the function [DB] does.
func (m *DBMixin) DB(name ...string) *sql.DB {
	return DB(m.s.Session(), name...)
}

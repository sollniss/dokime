package pgxstore

import (
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sollniss/dokime/ext"
)

// PoolMixin gives a custom session of [dokime.NewCustomEnvironment] the method
// Pool. The method returns the pool of the session, sub-session, or worker
// that runs. The function [Pool] works without the mixin.
type PoolMixin struct {
	s ext.SessionRef
}

// Pool returns the pool of the session, as the function [Pool] does.
func (m *PoolMixin) Pool(name ...string) *pgxpool.Pool {
	return Pool(m.s.Session(), name...)
}

package redisstore

import (
	"github.com/redis/go-redis/v9"

	"github.com/sollniss/dokime/ext"
)

// RedisMixin gives a custom session of [dokime.NewCustomEnvironment] the
// method Redis. The method returns the client of the session, sub-session, or
// worker that runs. The function [Redis] works without the mixin.
type RedisMixin struct {
	s ext.SessionRef
}

// Redis returns the client of the session that runs. It calls the package
// function [Redis].
func (m *RedisMixin) Redis(name ...string) *redis.Client {
	return Redis(m.s.Session(), name...)
}

package ext

import (
	"reflect"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/internal/engine"
)

// Part is the part of a protocol package in an environment. An option of the
// package adds it with [AddPart]. Each function is optional.
type Part struct {
	// Key identifies the part. Use a value of an unexported type of your
	// package. If 2 options add a part with the same key, the environment
	// keeps the first part.
	Key any
	// Start runs once for each top-level test, after the stores open and
	// before the session factory. If Start returns an error, the test fails
	// and stops.
	Start func(s *dokime.Core) error
	// Child runs for each sub-session, after [dokime.SessionBase.Run] creates
	// the core of the sub-session. Child runs before Run forks the stores and
	// binds the session. A [dokime.SessionBase.Concurrent] worker shares the
	// state of its parent, so Child does not run for a worker.
	Child func(parent, child *dokime.Core)
	// EndChild runs when a sub-session ends.
	EndChild func(child *dokime.Core)
	// Validate runs once, when [dokime.NewCustomEnvironment] creates the
	// environment. The session parameter is the type of the session of the
	// environment. Return an error for a configuration that cannot work.
	Validate func(c *dokime.EnvironmentConfig, session reflect.Type) error
}

// The engine types, for the core types of package dokime.
type (
	engineConfig = engine.Config[dokime.Core, dokime.EnvironmentConfig]
	enginePart   = engine.Part[dokime.Core, dokime.EnvironmentConfig]
)

// configOf returns the engine state of the configuration c.
func configOf(c *dokime.EnvironmentConfig) *engineConfig {
	return engine.ConfigOf[dokime.Core, dokime.EnvironmentConfig](c)
}

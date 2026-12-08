package dokime

import (
	"context"
	"io"
)

// FactoryContext returns the FactoryContext of the session. It is the same
// value on each call. The function that creates the Core sets the value.
// FactoryContext only reads the value, so handler goroutines can call it.
func (s *Core) FactoryContext() *FactoryContext {
	return s.fc
}

// factoryContext returns the FactoryContext of the session, so the factory,
// the function of [WithRebind], and the Bind hooks see the same value. A
// session that no environment created gets a new value.
func (s *Core) factoryContext() *FactoryContext {
	if s.fc == nil {
		s.fc = &FactoryContext{s: s}
	}
	return s.fc
}

// FactoryContext is the context of the factory of an environment for 1
// top-level test. It is also the context of the Bind hook of a [Binder] for 1
// session. Both also receive the test as their first argument. A
// FactoryContext is a [Session], so the functions of the adapters accept it,
// for example sqlstore.DB(c) and httpenv.EgressClientFor(c).
type FactoryContext struct {
	s *Core
}

// Context returns the context of the test, as [Core.Context] does.
func (c *FactoryContext) Context() context.Context { return c.s.Context() }

// Store returns the typed handle of a registered store, as
// [Core.Store] does.
func (c *FactoryContext) Store[S any](name ...string) StoreHandle[S] {
	return c.s.Store[S](name...)
}

// Upstream returns the typed handle of a registered upstream, as
// [Core.Upstream] does.
func (c *FactoryContext) Upstream[H any](name string) UpstreamHandle[H] {
	return c.s.Upstream[H](name)
}

// Output returns the writer for the logs of the application, as
// [Core.Output] does.
func (c *FactoryContext) Output() io.Writer { return c.s.Output() }

// Rand returns the deterministic random generator of the session, as
// [Core.Rand] does.
//
// In the factory, Rand returns the generator of the top-level test. All
// requests of the top-level test and of the sub-sessions then share it. For the
// generator of the session that sent a request, use [SessionFromContext].
func (c *FactoryContext) Rand() *Rand { return c.s.rng }

func (c *FactoryContext) core() *Core { return c.s }

// This file contains the link between this package and its engine state. It
// also contains the primitives of package ext that still need the internal
// state of this package.
// Package ext reads the engine state itself, see package engine.

package dokime

import (
	"reflect"

	"github.com/sollniss/dokime/internal/engine"
)

// The engine types of dokime. Core, EnvironmentConfig, and StoreConfig embed
// them through these unexported aliases. So the engine state adds no field and
// no method to the API of package dokime.
type (
	coreState          = engine.Session[Core]
	configState        = engine.Config[Core, EnvironmentConfig]
	part               = engine.Part[Core, EnvironmentConfig]
	coreRef            = engine.Ref[Core]
	storeSettingsState = engine.StoreSettings
)

func validateParts(c *EnvironmentConfig, session reflect.Type) error {
	for _, p := range engine.Parts(&c.configState) {
		if p.Validate == nil {
			continue
		}
		if err := p.Validate(c, session); err != nil {
			return err
		}
	}
	return nil
}

// startParts runs the Start functions of the parts for a top-level test.
func startParts(s *Core) {
	s.t.Helper()
	for _, p := range s.parts {
		if p.Start == nil {
			continue
		}
		if err := p.Start(s); err != nil {
			s.t.Fatal(err.Error())
		}
	}
}

// childParts runs the Child functions of the parts for a sub-session and
// registers the EndChild functions as cleanups of the sub-session.
func childParts(parent, child *Core) {
	for _, p := range child.parts {
		if p.Child != nil {
			p.Child(parent, child)
		}
		if p.EndChild != nil {
			end := p.EndChild
			child.t.Cleanup(func() { end(child) })
		}
	}
}

// cleanupSubSession calls CleanupSubSession on each value of the session tree that
// has the method.
func cleanupSubSession(parent, child *Core) {
	vs := engine.TreeValues(&parent.coreState)
	if vs == nil {
		return
	}
	vs.Range(func(v any) {
		if c, ok := v.(interface{ CleanupSubSession(child Session) }); ok {
			c.CleanupSubSession(child)
		}
	})
}

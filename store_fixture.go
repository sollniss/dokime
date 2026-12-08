// This file contains the fixtures that a store registers with [WithFixture],
// [WithWriter], and [WithUpdate].

package dokime

import (
	"context"
	"errors"
	"fmt"
	"reflect"
)

// WithFixture registers a fixture on the store. The constructor creates the
// default entity of type T, calls the function that it receives, and writes
// the entity to the store. That function is never nil. It applies the
// [fixture.Set] functions of the call and the foreign keys of the links. If
// the constructor returns an error, [Core.Fixture] fails the test and stops it.
func WithFixture[T any, S any](
	constructor func(ctx context.Context, store S, modFn func(*T)) (T, error),
	opts ...RegisteredFixtureOption,
) StoreOption {
	return StoreOptionFunc(func(sc *StoreConfig) error {
		if _, err := typedConfig[S](sc, "WithFixture"); err != nil {
			return err
		}
		if constructor == nil {
			return errors.New("dokime: WithFixture: constructor must not be nil")
		}

		fixture := registeredFixture{
			fixtureType: reflect.TypeFor[T](),
			create: func(ctx context.Context, storeAny any, mods func(ptr any)) (any, error) {
				store, ok := storeAny.(S)
				if !ok {
					panic(fmt.Sprintf(
						"dokime: WithFixture: internal store type mismatch: expected=%s got=%T",
						reflect.TypeFor[S](), storeAny,
					))
				}
				modFn := func(*T) {}
				if mods != nil {
					modFn = func(v *T) { mods(v) }
				}
				return constructor(ctx, store, modFn)
			},
		}
		for _, o := range opts {
			o.applyRegisteredFixture(&fixture)
		}
		sc.cfg.fixtures = append(sc.cfg.fixtures, fixture)
		return nil
	})
}

// WithWriter registers a second store that writes an entity that another store
// creates. After the fixture returns, each writer runs in the order of the
// stores. A writer receives a pointer to the entity, so it can set fields on
// it.
//
// A writer never creates the entity, so the type needs a [WithFixture] on
// another store. If a store registers a fixture and a writer for the same
// type, the function that creates the environment returns an error.
func WithWriter[T any, S any](
	write func(ctx context.Context, store S, v *T) error,
) StoreOption {
	return StoreOptionFunc(func(sc *StoreConfig) error {
		if _, err := typedConfig[S](sc, "WithWriter"); err != nil {
			return err
		}
		if write == nil {
			return errors.New("dokime: WithWriter: write must not be nil")
		}
		sc.cfg.writers = append(sc.cfg.writers, registeredWriter{
			fixtureType: reflect.TypeFor[T](),
			write:       eraseEntityFn("with writer", write),
		})
		return nil
	})
}

// WithUpdate registers a function that writes an entity of type T a second
// time, after the fixture created it. The child type of a [fixture.Deferred]
// link needs this function. [Core.Fixture] creates the entity, sets the
// deferred foreign keys in it, and then calls the function.
func WithUpdate[T any, S any](
	update func(ctx context.Context, store S, v *T) error,
) StoreOption {
	return StoreOptionFunc(func(sc *StoreConfig) error {
		if _, err := typedConfig[S](sc, "WithUpdate"); err != nil {
			return err
		}
		if update == nil {
			return errors.New("dokime: WithUpdate: update must not be nil")
		}
		sc.cfg.updates = append(sc.cfg.updates, registeredUpdate{
			fixtureType: reflect.TypeFor[T](),
			update:      eraseEntityFn("with update", update),
		})
		return nil
	})
}

// Primary marks this store as the default store of [Core.Fixture] for the
// type. If 2 or more stores can create the type, a call without a [fixture.In]
// option creates the entity in this store. A type that has its entities on
// different shards has no correct default store. Do not use Primary for it.
func Primary() RegisteredFixtureOption {
	return registeredFixtureOption(func(f *registeredFixture) { f.primary = true })
}

// RegisteredFixtureOption is an option of a fixture that [WithFixture]
// registers. Only the options of this package implement it.
type RegisteredFixtureOption interface {
	applyRegisteredFixture(f *registeredFixture)
}

// registeredFixtureOption is the [RegisteredFixtureOption] of a function.
type registeredFixtureOption func(*registeredFixture)

func (o registeredFixtureOption) applyRegisteredFixture(f *registeredFixture) { o(f) }

// The options of type [RegisteredFixtureOption].
func _() {
	_ = []RegisteredFixtureOption{
		Primary(),
	}
}

type registeredFixture struct {
	fixtureType reflect.Type
	// create runs the constructor. If the modifier argument is nil, the
	// modifier function of the constructor does nothing.
	create func(ctx context.Context, store any, mods func(ptr any)) (any, error)
	// update writes an entity a second time. The third argument is a *T in an
	// any value.
	update func(context.Context, any, any) error
	// primary marks this store as the default store of [Core.Fixture]
	// for the type.
	primary bool
}

// buildFixtures puts the fixtures and the update functions of the options into
// a map.
func buildFixtures(
	key storeKey,
	fixtures []registeredFixture,
	updates []registeredUpdate,
) (map[reflect.Type]registeredFixture, error) {
	m := make(map[reflect.Type]registeredFixture, len(fixtures))
	for _, f := range fixtures {
		if _, ok := m[f.fixtureType]; ok {
			return nil, fmt.Errorf(
				"dokime: WithStore: duplicate fixture registration: storeType=%s name=%s fixture=%s",
				key.storeType, key.name, f.fixtureType,
			)
		}
		m[f.fixtureType] = f
	}
	for _, u := range updates {
		f, ok := m[u.fixtureType]
		if !ok {
			return nil, fmt.Errorf(
				"dokime: WithStore: update registered without a fixture: storeType=%s name=%s fixture=%s",
				key.storeType, key.name, u.fixtureType,
			)
		}
		if f.update != nil {
			return nil, fmt.Errorf(
				"dokime: WithStore: duplicate update registration: storeType=%s name=%s fixture=%s",
				key.storeType, key.name, u.fixtureType,
			)
		}
		f.update = u.update
		m[u.fixtureType] = f
	}
	return m, nil
}

// registeredWriter is a function that a store runs for an entity that another
// store creates. The third argument is a *T in an any value.
type registeredWriter struct {
	fixtureType reflect.Type
	write       func(context.Context, any, any) error
}

// buildWriters puts the registered writers of a store into a map.
func buildWriters(
	key storeKey,
	fixtures map[reflect.Type]registeredFixture,
	writers []registeredWriter,
) (map[reflect.Type]registeredWriter, error) {
	m := make(map[reflect.Type]registeredWriter, len(writers))
	for _, w := range writers {
		if _, ok := fixtures[w.fixtureType]; ok {
			return nil, fmt.Errorf(
				"dokime: WithStore: %s has both a fixture factory and a writer on the same "+
					"store (storeType=%s name=%s); a writer is for an entity another store creates",
				w.fixtureType, key.storeType, key.name,
			)
		}
		if _, ok := m[w.fixtureType]; ok {
			return nil, fmt.Errorf(
				"dokime: WithStore: duplicate writer registration: storeType=%s name=%s fixture=%s",
				key.storeType, key.name, w.fixtureType,
			)
		}
		m[w.fixtureType] = w
	}
	return m, nil
}

// registeredUpdate holds an update function until buildFixtures adds it to the
// fixture of the type. [WithUpdate] can come before or after [WithFixture], so
// WithUpdate cannot add it earlier.
type registeredUpdate struct {
	fixtureType reflect.Type
	update      func(context.Context, any, any) error
}

// eraseEntityFn converts a typed entity function into a function that uses the
// type any for the store and for the entity pointer. A wrong type is a bug in
// this package, so the returned function panics and does not return an error.
func eraseEntityFn[T any, S any](
	kind string,
	fn func(ctx context.Context, store S, v *T) error,
) func(context.Context, any, any) error {
	return func(ctx context.Context, storeAny any, ptrAny any) error {
		store, ok := storeAny.(S)
		if !ok {
			panic(fmt.Sprintf(
				"dokime: %s: internal store type mismatch: expected=%s got=%T",
				kind, reflect.TypeFor[S](), storeAny,
			))
		}
		ptr, ok := ptrAny.(*T)
		if !ok {
			panic(fmt.Sprintf(
				"dokime: %s: internal entity type mismatch: expected=*%s got=%T",
				kind, reflect.TypeFor[T](), ptrAny,
			))
		}
		return fn(ctx, store, ptr)
	}
}

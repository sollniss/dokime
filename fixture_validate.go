// This file contains the checks of the links and the fixtures of an
// environment. Go checks the types of a named link at compile time.
// validateLinks checks the links and the stores when [NewCustomEnvironment]
// creates the environment. A fixture call checks its options itself, in
// fixtureRun.checkOptions.

package dokime

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
)

// validateLinks returns an error for links that cannot work. The links are
// immutable after [NewCustomEnvironment] creates the environment, so
// validateLinks checks each link only once for all tests.
func validateLinks(b *environmentBase) error {
	keys := make([]linkKey, 0, len(b.links))
	for k := range b.links {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, compareLinkKeys)

	for _, k := range keys {
		link := b.links[k]
		if !link.required {
			continue
		}
		if !hasBaseFixture(b, k.parent) {
			return fmt.Errorf(
				"dokime: link %s -> %s is Required but %s has no fixture factory; "+
					"register one with dokime.WithFixture or drop Required",
				k.child, k.parent, k.parent,
			)
		}
		if !link.deferred {
			continue
		}
		if !hasBaseFixture(b, k.child) {
			return fmt.Errorf(
				"dokime: link %s -> %s is Deferred but %s has no fixture factory",
				k.child, k.parent, k.child,
			)
		}
		if !hasUpdateFor(b, k.child) {
			return fmt.Errorf(
				"dokime: link %s -> %s is Deferred but %s has no update function; "+
					"register one with dokime.WithUpdate",
				k.child, k.parent, k.child,
			)
		}
	}

	if err := validateStores(b); err != nil {
		return err
	}
	return validateNoRequiredCycle(b, keys)
}

// validateStores returns an error for a store configuration that cannot work.
func validateStores(b *environmentBase) error {
	keys := make([]storeKey, 0, len(b.stores))
	for k := range b.stores {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b storeKey) int {
		if c := compareTypes(a.storeType, b.storeType); c != 0 {
			return c
		}
		return strings.Compare(a.name, b.name)
	})

	primaries := map[reflect.Type]storeKey{}
	for _, k := range keys {
		for _, f := range sortedFixtures(b.stores[k].fixtures) {
			if !f.primary {
				continue
			}
			if prev, ok := primaries[f.fixtureType]; ok {
				return fmt.Errorf(
					"dokime: WithStore: %s is marked dokime.Primary() on two stores (%s and %s); "+
						"exactly one store can be the default",
					f.fixtureType, renderStoreKey(prev), renderStoreKey(k),
				)
			}
			primaries[f.fixtureType] = k
		}
	}

	for _, k := range keys {
		for _, w := range sortedWriters(b.stores[k].writers) {
			if !hasBaseFixture(b, w.fixtureType) {
				return fmt.Errorf(
					"dokime: WithStore: %s has a writer on %s but no store creates it; "+
						"register a dokime.WithFixture for it somewhere",
					w.fixtureType, renderStoreKey(k),
				)
			}
		}
	}
	return nil
}

// hasUpdateFor reports whether the call that creates the type without
// [fixture.In] can update it. As at run time, that call uses the only store
// with a fixture for the type, or else the store with [Primary]. Without such
// a store, each call names its store, so hasUpdateFor reports whether any
// store can update the type. A call on a store without an update function
// then fails at run time.
func hasUpdateFor(b *environmentBase, t reflect.Type) bool {
	var candidates []registeredFixture
	for _, rs := range b.stores {
		if f, ok := rs.fixtures[t]; ok {
			candidates = append(candidates, f)
		}
	}
	if len(candidates) == 1 {
		return candidates[0].update != nil
	}
	for _, f := range candidates {
		if f.primary {
			return f.update != nil
		}
	}
	return slices.ContainsFunc(candidates, func(f registeredFixture) bool { return f.update != nil })
}

func sortedFixtures(m map[reflect.Type]registeredFixture) []registeredFixture {
	out := make([]registeredFixture, 0, len(m))
	for _, f := range m {
		out = append(out, f)
	}
	slices.SortFunc(out, func(a, b registeredFixture) int {
		return strings.Compare(typeIdentity(a.fixtureType), typeIdentity(b.fixtureType))
	})
	return out
}

func sortedWriters(m map[reflect.Type]registeredWriter) []registeredWriter {
	out := make([]registeredWriter, 0, len(m))
	for _, w := range m {
		out = append(out, w)
	}
	slices.SortFunc(out, func(a, b registeredWriter) int {
		return strings.Compare(typeIdentity(a.fixtureType), typeIdentity(b.fixtureType))
	})
	return out
}

// validateNoRequiredCycle reports a cycle of links that are [fixture.Required]
// and not [fixture.Deferred]. The calls for the entities of such a cycle always
// fail.
func validateNoRequiredCycle(b *environmentBase, keys []linkKey) error {
	parents := map[reflect.Type][]linkKey{}
	for _, k := range keys {
		if link := b.links[k]; link.required && !link.deferred {
			parents[k.child] = append(parents[k.child], k)
		}
	}

	const (
		gray  = 1
		black = 2
	)
	state := map[reflect.Type]int{}

	var path []reflect.Type
	var visit func(t reflect.Type) error
	visit = func(t reflect.Type) error {
		switch state[t] {
		case black:
			return nil
		case gray:
			// For a link from a type to itself, Deferred gives a row that is
			// its own parent. The error message must not suggest Deferred.
			if slices.Index(path, t) == len(path)-1 {
				return fmt.Errorf(
					"dokime: %s is a Required parent of itself; a type cannot require "+
						"its own kind, because every instance would need another one first. "+
						"Drop Required to make the link optional, then supply the parent for "+
						"each level with fixture.For. Do not use fixture.Deferred() here: it "+
						"would make every row its own parent",
					t,
				)
			}
			return fmt.Errorf(
				"dokime: cycle of Required links: %s; every entity in the cycle would "+
					"need its parent to exist first. Mark one link fixture.Deferred() and "+
					"give its child a dokime.WithUpdate function",
				renderCycle(path, t),
			)
		}
		state[t] = gray
		path = append(path, t)
		for _, k := range parents[t] {
			if err := visit(k.parent); err != nil {
				return err
			}
		}
		path = path[:len(path)-1]
		state[t] = black
		return nil
	}

	// Sort the start types, so the reported cycle is the same on each run.
	roots := make([]reflect.Type, 0, len(parents))
	for t := range parents {
		roots = append(roots, t)
	}
	slices.SortFunc(roots, func(a, b reflect.Type) int {
		return strings.Compare(typeIdentity(a), typeIdentity(b))
	})
	for _, t := range roots {
		if err := visit(t); err != nil {
			return err
		}
	}
	return nil
}

func renderCycle(path []reflect.Type, closing reflect.Type) string {
	start := max(slices.Index(path, closing), 0)
	names := make([]string, 0, len(path)-start+1)
	for _, t := range path[start:] {
		names = append(names, t.String())
	}
	return strings.Join(append(names, closing.String()), " -> ")
}

// hasBaseFixture reports whether a store has a fixture of the type. It works
// before the environment creates a session.
func hasBaseFixture(b *environmentBase, t reflect.Type) bool {
	for _, st := range b.stores {
		if _, ok := st.fixtures[t]; ok {
			return true
		}
	}
	return false
}

func compareLinkKeys(a, b linkKey) int {
	if c := strings.Compare(typeIdentity(a.child), typeIdentity(b.child)); c != 0 {
		return c
	}
	if c := strings.Compare(typeIdentity(a.parent), typeIdentity(b.parent)); c != 0 {
		return c
	}
	return strings.Compare(a.role, b.role)
}

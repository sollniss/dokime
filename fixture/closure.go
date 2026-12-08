package fixture

import (
	"iter"
	"reflect"

	"github.com/sollniss/dokime/internal/fixturespec"
)

// ClosureEntry is an entity that a [dokime.SessionBase.Fixture] call created, with
// its type and its role.
type ClosureEntry struct {
	Type  reflect.Type
	Role  string
	Value any
}

// Closure holds all entities that a [dokime.SessionBase.Fixture] call created.
// [Record] fills it. To get only 1 entity, use [Into].
type Closure struct {
	closureState
}

// closureState is the content of a [Closure]. The fixture call sets it at the
// end of the call.
type closureState = fixturespec.Closure

// Len returns the number of entities that the call created. Len does not count
// the entities that [For] provided, because the call did not create them.
func (c *Closure) Len() int { return len(c.entries()) }

// All returns an iterator over the entities that the call created and their
// index, in the order that the call created them.
func (c *Closure) All() iter.Seq2[int, ClosureEntry] {
	return func(yield func(int, ClosureEntry) bool) {
		for i, e := range c.entries() {
			if !yield(i, ClosureEntry(e)) {
				return
			}
		}
	}
}

// entries returns the entities of the closure. The caller must not change the
// result.
func (c *Closure) entries() []fixturespec.ClosureEntry {
	return fixturespec.ClosureEntries(&c.closureState)
}

// Created returns all entities of type T in the Closure, for all roles, in the
// order that the call created them.
func Created[T any](c *Closure) []T {
	want := reflect.TypeFor[T]()
	var out []T
	for _, e := range c.entries() {
		if e.Type == want {
			out = append(out, e.Value.(T)) //nolint:errcheck // The if statement checks the type.
		}
	}
	return out
}

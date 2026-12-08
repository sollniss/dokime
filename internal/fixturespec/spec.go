package fixturespec

import (
	"reflect"
	"strconv"
)

// Target is the type that an option applies to, and the role if the option
// has one.
type Target struct {
	// Kind is the name of the option for error messages, for example
	// "fixture.Set".
	Kind    string
	Type    reflect.Type
	Role    string
	RoleSet bool
	// AnyRole is true after OnAny: the option matches all roles on purpose.
	AnyRole bool
}

// SpecKind is the kind of an option.
type SpecKind int

const (
	KindSet SpecKind = iota + 1
	// KindPin provides an entity: For and Via.
	KindPin
	KindInto
	KindBare
	KindIn
	KindRecord
	KindPreset
	// KindCustom is an option of package dokime, for example Forwarded.
	KindCustom
)

// Spec is the content of 1 option.
type Spec struct {
	Kind SpecKind
	// Target is the target of a Set, a pin, or an Into option. The pointer
	// stays the same for the same option value.
	Target *Target
	// SetFn changes the entity that ptr points to. The second argument is the
	// index of the sibling.
	SetFn     func(ptr any, idx int)
	Pin       any
	Into      reflect.Value
	StoreType reflect.Type
	StoreName string
	// Closure is the closure of a Record option.
	Closure *Closure
	Members []Option
	// Custom is the value that NewCustom got.
	Custom any
}

// LinkSpec is the content of a link.
type LinkSpec struct {
	Child, Parent reflect.Type
	Role          string
	Required      bool
	Deferred      bool
	// Apply sets the foreign key on the child entity that the first argument
	// points to.
	Apply func(childPtr any, parent any)
}

// ClosureEntry is 1 entity of a closure.
type ClosureEntry struct {
	Type  reflect.Type
	Role  string
	Value any
}

// Matches reports whether the target applies to an entity of the type with
// the role.
func (t *Target) Matches(typ reflect.Type, role string) bool {
	return t.Type == typ && (!t.RoleSet || t.Role == role)
}

// String names the target in error messages, for example
// "fixture.Set(main.User)".
func (t *Target) String() string {
	if t.RoleSet {
		return t.Kind + "(" + t.Type.String() + " on " + strconv.Quote(t.Role) + ")"
	}
	return t.Kind + "(" + t.Type.String() + ")"
}

package fixture

import (
	"fmt"
	"reflect"

	"github.com/sollniss/dokime/internal/fixturespec"
)

// Option changes a [dokime.SessionBase.Fixture] call or a
// [dokime.SessionBase.FixtureN] call. An option selects an entity by its type:
// the entity that the call returns or a parent entity that the call creates
// for it. An option value is immutable, so tests can share it in a package
// variable.
//
// If an option matches no entity of the call, the option fails the test. If an
// option matches entities under more than 1 [Role] and names no role, the
// option also fails the test.
type Option interface {
	fixturespec.Option
}

// optState is the content of an option. Each option type embeds it, so the
// option implements [Option].
type optState = fixturespec.Opt

// The options of type [Option].
func _() {
	_ = []Option{
		Set[any](nil),
		SetEach[any](nil),
		For[any](nil),
		Via(Edge[any, any]{}, nil),
		Into[any](nil),
		In[any](""),
		Bare(),
		Record(nil),
		Preset(),
	}
}

// target returns the target of an option for the type T. The methods that
// change an option must return a copy, because tests share options.
func target[T any](kind string) fixturespec.Target {
	return fixturespec.Target{Kind: kind, Type: reflect.TypeFor[T]()}
}

// withRole returns a copy of the option o with the role of the target.
func withRole(o optState, role string) optState {
	t := fixturespec.TargetOf(&o)
	t.Role, t.RoleSet = role, true
	return o
}

// withAnyRole returns a copy of the option o whose target matches all roles.
func withAnyRole(o optState) optState {
	fixturespec.TargetOf(&o).AnyRole = true
	return o
}

// SetOption is the value that [Set] and [SetEach] return.
type SetOption[T any] struct {
	optState
}

// On limits the option to the entity that fills the link of a named [Edge]. The
// parent type of the [Edge] must be T, so a wrong link does not compile.
func (o *SetOption[T]) On[Child any](e Edge[Child, T]) *SetOption[T] {
	return &SetOption[T]{withRole(o.optState, fixturespec.LinkOf(e).Role)}
}

// OnRole limits the option to the [Role] with the given name. If the link is a
// named [Edge], use [SetOption.On] instead.
func (o *SetOption[T]) OnRole(role string) *SetOption[T] {
	return &SetOption[T]{withRole(o.optState, role)}
}

// OnAny applies the option to all roles.
func (o *SetOption[T]) OnAny() *SetOption[T] {
	return &SetOption[T]{withAnyRole(o.optState)}
}

// Set changes the fields of the entity of type T that the call creates. T can
// be the type of the entity that the call returns, or the type of a parent
// entity that the call creates for it.
func Set[T any](fn func(v *T)) *SetOption[T] {
	set := func(ptr any, _ int) { fn(ptr.(*T)) } //nolint:errcheck // The type is always correct.
	return &SetOption[T]{fixturespec.NewOpt(
		fixturespec.Spec{Kind: fixturespec.KindSet, SetFn: set}, target[T]("fixture.Set"),
	)}
}

// SetEach is [Set] with the index of the sibling. Use SetEach for a field that
// must differ between the siblings of a [dokime.SessionBase.FixtureN] call.
func SetEach[T any](fn func(v *T, i int)) *SetOption[T] {
	set := func(ptr any, i int) { fn(ptr.(*T), i) } //nolint:errcheck // The type is always correct.
	return &SetOption[T]{fixturespec.NewOpt(
		fixturespec.Spec{Kind: fixturespec.KindSet, SetFn: set}, target[T]("fixture.SetEach"),
	)}
}

// ForOption is the value that [For] and [Via] return.
type ForOption[T any] struct {
	optState
}

// On limits the provided entity to the link that an [Edge] names. The parent
// type of the [Edge] must be T, so a wrong link does not compile. [Via] is a
// shorter form of For and On together.
func (o *ForOption[T]) On[Child any](e Edge[Child, T]) *ForOption[T] {
	return &ForOption[T]{withRole(o.optState, fixturespec.LinkOf(e).Role)}
}

// OnRole limits the provided entity to the [Role] with the given name. If the
// link is a named [Edge], use [Via] or [ForOption.On] instead.
func (o *ForOption[T]) OnRole(role string) *ForOption[T] {
	return &ForOption[T]{withRole(o.optState, role)}
}

// OnAny provides the entity for all roles.
func (o *ForOption[T]) OnAny() *ForOption[T] {
	return &ForOption[T]{withAnyRole(o.optState)}
}

// For provides an entity that the test already has. The call uses this entity
// and creates no new entity of that type and no parent entities for it. If a
// call reaches the same type through more than 1 link, use [Via].
func For[T any](v T) *ForOption[T] {
	return &ForOption[T]{fixturespec.NewOpt(
		fixturespec.Spec{Kind: fixturespec.KindPin, Pin: v}, target[T]("fixture.For"),
	)}
}

// Via provides an entity for a named link. Via is the form of [For] that Go
// checks at compile time.
func Via[Child any, Parent any](e Edge[Child, Parent], v Parent) *ForOption[Parent] {
	spec := fixturespec.LinkOf(e)
	return &ForOption[Parent]{fixturespec.NewOpt(
		fixturespec.Spec{Kind: fixturespec.KindPin, Pin: v},
		fixturespec.Target{Kind: "fixture.Via", Type: spec.Parent, Role: spec.Role, RoleSet: true},
	)}
}

// IntoOption is the value that [Into] returns.
type IntoOption[T any] struct {
	optState
}

// On limits [Into] to the link that an [Edge] names. The parent type of the
// [Edge] must be T, so a wrong link does not compile.
func (o *IntoOption[T]) On[Child any](e Edge[Child, T]) *IntoOption[T] {
	return &IntoOption[T]{withRole(o.optState, fixturespec.LinkOf(e).Role)}
}

// OnRole limits [Into] to the [Role] with the given name. If the link is a
// named [Edge], use [IntoOption.On] instead.
func (o *IntoOption[T]) OnRole(role string) *IntoOption[T] {
	return &IntoOption[T]{withRole(o.optState, role)}
}

// OnAny copies the entity of type T that the call created last.
func (o *IntoOption[T]) OnAny() *IntoOption[T] {
	return &IntoOption[T]{withAnyRole(o.optState)}
}

// Into copies a parent entity that the call creates into the value that dst
// points to. If dst is nil, Into panics. If the call reaches the type through
// more than 1 link, add [IntoOption.On].
func Into[T any](dst *T) *IntoOption[T] {
	if dst == nil {
		panic(fmt.Sprintf("fixture: Into[%s]: destination must not be nil", reflect.TypeFor[T]()))
	}
	return &IntoOption[T]{fixturespec.NewOpt(
		fixturespec.Spec{Kind: fixturespec.KindInto, Into: reflect.ValueOf(dst)}, target[T]("fixture.Into"),
	)}
}

// Bare disables the automatic parent entities of [Required] links. The call
// creates only the entity that it returns. Use Bare to count rows, or to test a
// foreign key to a parent entity that does not exist. The call still sets the
// links to the parent entities that [For] or [Via] provides.
func Bare() Option {
	o := fixturespec.NewOpt(fixturespec.Spec{Kind: fixturespec.KindBare}, fixturespec.Target{})
	return &o
}

// Record writes all entities that the call creates into the [Closure]. It does
// not write an entity that [For] or [Via] provided. If 1 Record option goes to
// more than 1 call, for example through [dokime.Forwarded], the Closure holds
// the entities of all these calls.
func Record(dst *Closure) Option {
	o := fixturespec.NewOpt(
		fixturespec.Spec{Kind: fixturespec.KindRecord, Closure: &dst.closureState},
		fixturespec.Target{},
	)
	return &o
}

// In names the store in which the call creates its entities. In changes only
// the types that have a fixture factory on that store. If the test selects
// the store, use In. If the application selects the store, add
// [dokime.Primary] to the fixture on 1 store instead.
func In[S any](name string) Option {
	o := fixturespec.NewOpt(
		fixturespec.Spec{Kind: fixturespec.KindIn, StoreType: reflect.TypeFor[S](), StoreName: name},
		fixturespec.Target{},
	)
	return &o
}

// Preset puts the given options into 1 value. A call applies the value as if
// it got the options 1 by 1. If an option of the value matches no entity of
// the call, the call fails and names that option. To give the options of a
// caller to more than 1 call, use [dokime.Forwarded].
func Preset(opts ...Option) Option {
	members := make([]fixturespec.Option, len(opts))
	for i, o := range opts {
		members[i] = o
	}
	o := fixturespec.NewOpt(fixturespec.Spec{Kind: fixturespec.KindPreset, Members: members}, fixturespec.Target{})
	return &o
}

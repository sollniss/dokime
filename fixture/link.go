package fixture

import (
	"reflect"

	"github.com/sollniss/dokime/internal/fixturespec"
)

// LinkOption changes a link of [dokime.WithLink] or [NewLink].
type LinkOption struct {
	linkOptState
}

// linkOptState is the content of a link option. LinkOption embeds it, so
// [dokime.WithLink] can apply the option.
type linkOptState = fixturespec.LinkOpt

// The options of type [LinkOption].
func _() {
	_ = []LinkOption{
		Required(),
		Role(""),
		Deferred(),
	}
}

// Required marks the parent entity as necessary. [dokime.SessionBase.Fixture]
// creates the parent entity, and the parent entities of that entity, before the
// child entity. If the call provides a parent entity with [For] or [Via],
// Fixture does not create it.
//
// If the parent type has no fixture, the function that creates the
// environment returns an error. A Required link from a type to itself also gives this
// error. To create a tree of 1 type, use [dokime.SessionBase.FixtureTree].
func Required() LinkOption {
	return LinkOption{fixturespec.NewLinkOpt(func(l *fixturespec.LinkSpec) { l.Required = true })}
}

// Role names a link of a child type that has more than 1 link to the same
// parent type. Without the roles, such links are the same link. So the
// function that creates the environment returns an error. In 1 call, links to
// the same parent type with the same role resolve to the same entity, also
// from different child types. Links with different roles resolve to different
// entities. An option for the parent type must then name its role, for example
// with [ForOption.OnRole].
func Role(name string) LinkOption {
	return LinkOption{fixturespec.NewLinkOpt(func(l *fixturespec.LinkSpec) { l.Role = name })}
}

// Deferred sets the link after the store writes the child entity, not before,
// with the [dokime.WithUpdate] function of the store. Use Deferred for the
// link that closes a cycle. Only 1 link of the cycle needs Deferred. Deferred
// also sets [Required].
//
// If the child type has no [dokime.WithUpdate] function, the function that
// creates the environment returns an error. Do not use Deferred for a link
// from a type to itself.
//
// The entity that a call returns is never a parent entity of the other
// entities of that call. So a call for a type in the cycle can create 2
// entities of that type. Create the other type. Then get the entity with [Into].
func Deferred() LinkOption {
	return LinkOption{fixturespec.NewLinkOpt(func(l *fixturespec.LinkSpec) { l.Required, l.Deferred = true, true })}
}

// Link is a named link that [dokime.WithLinks] registers. Only [Edge]
// implements it.
//
// Link embeds an interface of an internal package of dokime. So only the
// links of this package implement it.
type Link interface {
	fixturespec.Link
}

// Edge is a named link between 2 entity types. [NewLink] returns an Edge.
// [dokime.WithLinks] registers it. [Via] and the On methods take an Edge, so Go
// checks the types of the 2 ends at compile time.
type Edge[Child any, Parent any] struct {
	edgeState
}

// edgeState is the content of an [Edge]. Edge embeds it, so Edge implements
// [Link].
type edgeState = fixturespec.Edge

// NewLink creates a named [Edge]. It takes the same arguments as [dokime.WithLink],
// but it returns a value that you can keep in a variable and give to [Via]:
//
//	var postAuthor = fixture.NewLink(
//		func(p *Post, u User) {
//			p.UserID = u.ID
//		},
//		fixture.Required(),
//	)
func NewLink[Child any, Parent any](apply func(*Child, Parent), opts ...LinkOption) Edge[Child, Parent] {
	spec := fixturespec.LinkSpec{
		Child:  reflect.TypeFor[Child](),
		Parent: reflect.TypeFor[Parent](),
		Apply: func(childPtr any, parent any) {
			apply(childPtr.(*Child), parent.(Parent)) //nolint:errcheck // The type is always correct.
		},
	}
	for _, o := range opts {
		fixturespec.ApplyLinkOption(o, &spec)
	}
	return Edge[Child, Parent]{fixturespec.NewEdge(spec)}
}

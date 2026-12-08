package dokime

import (
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/sollniss/dokime/fixture"
	"github.com/sollniss/dokime/internal/fixturespec"
)

// WithLink registers a link from a child entity to its parent entity, for all
// stores. The function argument gets a pointer to the child entity and the
// parent value. The function sets the foreign key field.
//
// Without options,
// [Core.Fixture] applies the link only if the call provides the parent entity
// with [fixture.For]. With [fixture.Required], the call creates the parent
// entity. [fixture.Role] separates 2 links between the same types.
// [fixture.Deferred] sets the link after the store writes the child entity.
//
// To give the link a name, use [fixture.NewLink] and [WithLinks] instead.
func WithLink[Child any, Parent any](apply func(*Child, Parent), opts ...fixture.LinkOption) EnvironmentOption {
	return EnvironmentOptionFunc(func(c *EnvironmentConfig) error {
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
		return registerLink(c, spec, "with link")
	})
}

// WithLinks registers the named links that [fixture.NewLink] creates. Go checks
// the types of the calls that use a named link at compile time.
func WithLinks(links ...fixture.Link) EnvironmentOption {
	return EnvironmentOptionFunc(func(c *EnvironmentConfig) error {
		for _, l := range links {
			if err := registerLink(c, fixturespec.LinkOf(l), "with links"); err != nil {
				return err
			}
		}
		return nil
	})
}

type linkKey struct {
	child, parent reflect.Type
	role          string
}

type registeredLink struct {
	apply    func(childPtr any, parent any)
	required bool
	deferred bool
}

func registerLink(c *EnvironmentConfig, spec fixturespec.LinkSpec, option string) error {
	key := linkKey{child: spec.Child, parent: spec.Parent, role: spec.Role}
	if _, ok := c.base.links[key]; ok {
		return fmt.Errorf(
			"dokime: %s: duplicate link registration: child=%s parent=%s role=%q",
			option, key.child, key.parent, key.role,
		)
	}
	if c.base.links == nil {
		c.base.links = make(map[linkKey]registeredLink)
	}
	c.base.links[key] = registeredLink{apply: spec.Apply, required: spec.Required, deferred: spec.Deferred}
	return nil
}

type fixtureEdge struct {
	parent   reflect.Type
	role     string
	required bool
	deferred bool
	apply    func(childPtr any, parent any)
}

// linkEdges returns all links of a child type in a fixed order, so the values
// from the seeded [Rand] are the same on each run. The caller must not change
// the result, because the sessions of an environment share it.
func (s *Core) linkEdges(child reflect.Type) []fixtureEdge {
	if s.edges != nil {
		return s.edges[child]
	}
	// A session that no environment created has no index.
	return linkEdgesOf(s.links, child)
}

func indexLinkEdges(links map[linkKey]registeredLink) map[reflect.Type][]fixtureEdge {
	if len(links) == 0 {
		return nil
	}
	index := make(map[reflect.Type][]fixtureEdge)
	for key := range links {
		if _, done := index[key.child]; !done {
			index[key.child] = linkEdgesOf(links, key.child)
		}
	}
	return index
}

func linkEdgesOf(links map[linkKey]registeredLink, child reflect.Type) []fixtureEdge {
	var out []fixtureEdge
	for key, link := range links {
		if key.child != child {
			continue
		}
		out = append(out, fixtureEdge{
			parent:   key.parent,
			role:     key.role,
			required: link.required,
			deferred: link.deferred,
			apply:    link.apply,
		})
	}
	slices.SortFunc(out, func(a, b fixtureEdge) int {
		if c := strings.Compare(a.role, b.role); c != 0 {
			return c
		}
		return compareTypes(a.parent, b.parent)
	})
	return out
}

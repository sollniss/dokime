package fixturespec

// Option is an option of a fixture call. fixture.Option embeds it, so only
// the types of package fixture and of this package implement it.
type Option interface {
	optionSpec() Spec
}

// SpecOf returns the content of the option.
func SpecOf(o Option) Spec { return o.optionSpec() }

// Opt is the content of an option. Each option type of package fixture embeds
// it. An option with a target keeps the target in Opt, so the pointer in
// [Spec.Target] stays the same for the same option value.
type Opt struct {
	spec   Spec
	target Target
}

// NewOpt returns the content of an option. For an option of the kind KindSet,
// KindPin, or KindInto, t is the target. NewOpt ignores Spec.Target of s.
func NewOpt(s Spec, t Target) Opt { return Opt{spec: s, target: t} }

func (o *Opt) optionSpec() Spec {
	s := o.spec
	if s.Kind == KindSet || s.Kind == KindPin || s.Kind == KindInto {
		s.Target = &o.target
	}
	return s
}

// TargetOf returns the target of the option o. The methods of an option that
// return a changed copy change the target of the copy.
func TargetOf(o *Opt) *Target { return &o.target }

// NewCustom returns an option with the kind KindCustom. [SpecOf] gives v back
// in Spec.Custom.
func NewCustom(v any) Option { return &Opt{spec: Spec{Kind: KindCustom, Custom: v}} }

// LinkOpt is the content of a fixture.LinkOption.
type LinkOpt struct {
	apply func(*LinkSpec)
}

// NewLinkOpt returns the content of a link option that changes a [LinkSpec].
func NewLinkOpt(apply func(*LinkSpec)) LinkOpt { return LinkOpt{apply: apply} }

func (o LinkOpt) applyLink(s *LinkSpec) { o.apply(s) }

// LinkOption is an option of a link. fixture.LinkOption embeds a [LinkOpt],
// so it implements LinkOption.
type LinkOption interface {
	applyLink(s *LinkSpec)
}

// ApplyLinkOption applies the option o to s.
func ApplyLinkOption(o LinkOption, s *LinkSpec) { o.applyLink(s) }

// Edge is the content of a link. fixture.Edge embeds it.
type Edge struct {
	spec LinkSpec
}

// NewEdge returns the content of a link.
func NewEdge(s LinkSpec) Edge { return Edge{spec: s} }

func (e Edge) linkSpec() LinkSpec { return e.spec }

// Link is a link between 2 entity types. fixture.Link embeds it, so only the
// types of package fixture implement it.
type Link interface {
	linkSpec() LinkSpec
}

// LinkOf returns the content of the link l.
func LinkOf(l Link) LinkSpec { return l.linkSpec() }

// Closure is the content of a fixture.Closure: the entities that a fixture
// call created.
type Closure struct {
	entries []ClosureEntry
}

// ClosureEntries returns the entities of c. The caller must not change the
// result.
func ClosureEntries(c *Closure) []ClosureEntry { return c.entries }

// SetClosure sets the entities of c.
func SetClosure(c *Closure, entries []ClosureEntry) { c.entries = entries }

// AppendClosure adds entities to c. The caller holds a lock for c, because
// more than 1 goroutine can add to the same c.
func AppendClosure(c *Closure, entries []ClosureEntry) { c.entries = append(c.entries, entries...) }

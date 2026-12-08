// This file contains the functions that create fixtures, and the options of a
// fixture call.

package dokime

import (
	"fmt"
	"reflect"
	"runtime/trace"
	"slices"
	"strings"
	"sync"

	"github.com/sollniss/dokime/fixture"
	"github.com/sollniss/dokime/internal/fixturespec"
)

// Fixture creates an entity of type T and each parent entity that the call
// reaches through [fixture.Required] links. The call creates each parent
// entity once for each type and [fixture.Role]. It does not create a parent
// entity that the call provides with [fixture.For] or [fixture.Via]. If more
// than 1 store can create a type, the call uses the store of [fixture.In]. The
// default is the store with the [Primary] mark.
//
// If the call fails, Fixture fails the test and stops it. To get the failure
// as an error, use [Core.TryFixture].
func (api sessionAPI) Fixture[T any](opts ...fixture.Option) T {
	s := api.c
	if !s.helpers.has(markFixture) {
		s.t.Helper()
		s.helpers.add(markFixture)
	}
	out, err := createN[T](s, 1, opts)
	if err != nil {
		s.t.Fatal(err.Error())
		var zero T
		return zero
	}
	return out[0]
}

// FixtureN creates n siblings of type T. The siblings share their parent
// entities. To give the siblings different values, use [fixture.SetEach].
func (api sessionAPI) FixtureN[T any](n int, opts ...fixture.Option) []T {
	s := api.c
	if !s.helpers.has(markFixtureN) {
		s.t.Helper()
		s.helpers.add(markFixtureN)
	}
	out, err := createN[T](s, n, opts)
	if err != nil {
		s.t.Fatal(err.Error())
		return nil
	}
	return out
}

// TryFixture is [Core.Fixture], but it returns the failure and does not fail
// the test. The store keeps the entities that the call created before the
// failure.
func (api sessionAPI) TryFixture[T any](opts ...fixture.Option) (T, error) {
	s := api.c
	if !s.helpers.has(markTryFixture) {
		s.t.Helper()
		s.helpers.add(markTryFixture)
	}
	out, err := createN[T](s, 1, opts)
	if err != nil {
		var zero T
		return zero, err
	}
	return out[0], nil
}

// TryFixtureN is [Core.FixtureN], but it returns the failure and
// does not fail the test.
func (api sessionAPI) TryFixtureN[T any](n int, opts ...fixture.Option) ([]T, error) {
	s := api.c
	if !s.helpers.has(markTryFixtureN) {
		s.t.Helper()
		s.helpers.add(markTryFixtureN)
	}
	return createN[T](s, n, opts)
}

// FixtureTree creates a tree of type T below root, with the given depth and
// the given number of child entities for each parent entity. Each child entity
// gets a link to its parent entity through the registered link from T to T,
// which must not be [fixture.Required]. FixtureTree returns the new entities,
// without root, in depth-first order:
//
//	all := s.FixtureTree(root, 2, 2)
//	// all holds 6 entities in this order:
//	//
//	//	root
//	//	├── all[0]
//	//	│   ├── all[1]
//	//	│   └── all[2]
//	//	└── all[3]
//	//	    ├── all[4]
//	//	    └── all[5]
//
// If an argument for the size of the tree is 0, FixtureTree returns nil. If one is negative,
// or if an option provides T itself, FixtureTree fails the test and stops it.
// FixtureTree gives the options to each [Core.FixtureN] call through
// [Forwarded], so only siblings share the Required parent entities of other
// types. To use 1 such entity for the whole tree, provide it with
// [fixture.For].
func (api sessionAPI) FixtureTree[T any](root T, depth, branching int, opts ...fixture.Option) []T {
	s := api.c
	s.t.Helper()

	if depth < 0 || branching < 0 {
		s.t.Fatalf("dokime: FixtureTree: depth and branching must be >= 0, got %d and %d",
			depth, branching)
		return nil
	}
	// A Preset can hold the pin, so check the members of each Preset too.
	for _, o := range flattenPresets(opts) {
		if _, ok := o.(*fixture.ForOption[T]); ok {
			s.t.Fatalf(
				"dokime: FixtureTree: %s pins %s, the tree's own type, which FixtureTree supplies "+
					"at every level, so it could never apply. Pass the node the tree should "+
					"hang from as root instead",
				fixturespec.SpecOf(o).Target.Kind, reflect.TypeFor[T](),
			)
			return nil
		}
	}
	// Return before Forwarded, so that an empty tree does not report every
	// option as not applied.
	if depth == 0 || branching == 0 {
		return nil
	}

	fwd := Forwarded(s, opts)

	var out []T
	var grow func(parent T, remaining int)
	grow = func(parent T, remaining int) {
		if remaining == 0 {
			return
		}
		for _, child := range s.FixtureN[T](branching, fixture.For(parent), fwd) {
			out = append(out, child)
			grow(child, remaining-1)
		}
	}
	grow(root, depth)
	return out
}

// Forwarded puts the options of a caller into 1 value. A function can give this
// value to more than 1 [Core.Fixture] call. Each call applies the
// options that match it and ignores the other options. When the test ends, the
// value fails the test for the options that no call applied.
func Forwarded(s Session, opts []fixture.Option) fixture.Option {
	core := CoreOf(s)
	// A Preset value names no entity. Track its members instead, so the
	// report names the member that no call applied.
	opts = flattenPresets(opts)
	g := &forwardGroup{
		opts:  opts,
		used:  make([]bool, len(opts)),
		names: make([]string, len(opts)),
	}

	// Record the names now, so the report can name an option that no call saw.
	// An option that selects no entity, such as Bare or Record, always applies.
	// An In option can fail to apply, so the report tracks it.
	tracked := false
	for i, o := range opts {
		switch sp := fixturespec.SpecOf(o); sp.Kind {
		case fixturespec.KindSet, fixturespec.KindPin, fixturespec.KindInto:
			g.names[i] = sp.Target.String()
		case fixturespec.KindIn:
			g.names[i] = "fixture.In(" + renderStoreKey(storeKey{storeType: sp.StoreType, name: sp.StoreName}) + ")"
		case fixturespec.KindRecord:
			// Each call of the group adds its entities, so the closure
			// starts empty.
			fixturespec.SetClosure(sp.Closure, nil)
			g.used[i] = true
			continue
		case fixturespec.KindBare, fixturespec.KindPreset, fixturespec.KindCustom:
			fallthrough
		default:
			g.used[i] = true
			continue
		}
		tracked = true
	}

	if tracked {
		core.t.Cleanup(func() { g.report(core) })
	}
	return fixturespec.NewCustom(g)
}

func createN[T any](s *Core, n int, opts []fixture.Option) ([]T, error) {
	if !s.helpers.has(markCreateN) {
		s.t.Helper()
		s.helpers.add(markCreateN)
	}

	if n < 0 {
		return nil, fmt.Errorf("dokime: FixtureN: n must be >= 0, got %d", n)
	}
	if n == 0 {
		return []T{}, nil
	}
	defer trace.StartRegion(s.ctx, traceFixture).End()
	if trace.IsEnabled() {
		trace.Log(s.ctx, traceLogFixture, reflect.TypeFor[T]().String())
	}

	plan := &fixturePlan{}
	for _, o := range opts {
		plan.addSpec(fixturespec.SpecOf(o))
	}

	rootKey := fixtureKey{typ: reflect.TypeFor[T]()}
	run := &fixtureRun{s: s, plan: plan, root: rootKey.typ}
	sc := run.newScope(nil)

	// Resolve the parent entities once, so the siblings share them.
	wiring, deferred, ok := sc.resolveParents(rootKey.typ)
	if !ok {
		return nil, run.err
	}

	recs := make([]*fixtureRecord, n)
	for i := range n {
		recs[i] = sc.create(rootKey, wiring, deferred, i)
		if recs[i] == nil {
			return nil, run.err
		}
	}

	if !run.wireDeferred() {
		return nil, run.err
	}
	run.recapture()
	run.record()
	if err := run.checkOptions(); err != nil {
		return nil, err
	}

	out := make([]T, n)
	for i, rec := range recs {
		out[i] = rec.val.(T) //nolint:errcheck // The type is always correct: rec.key.typ == TypeFor[T]().
	}
	return out, nil
}

// fixturePlan holds the options of a call. The flags that record whether an
// option applied are in fixturePlan, so the option values stay immutable.
type fixturePlan struct {
	sets  []*setEntry
	pins  []*pinEntry
	intos []*intoEntry

	// bare disables the automatic parent entities of Required links.
	bare bool
	// store is the store that [fixture.In] names, or nil.
	//
	// If the In option came through [Forwarded], the In option can apply to no
	// type of this call. The group in storeGroup checks the option across all
	// calls.
	store         *storeKey
	storeUsed     bool
	storeGroup    *forwardGroup
	storeGroupIdx int
	// closure is the closure of [fixture.Record], or nil.
	closure *fixturespec.Closure
	// closureGroup is the [Forwarded] group of the closure, or nil. All calls
	// of the group add their entities to the closure. A Record option that
	// the call itself got replaces the closure.
	closureGroup *forwardGroup
}

func (p *fixturePlan) addSpec(sp fixturespec.Spec) {
	switch sp.Kind {
	case fixturespec.KindSet:
		p.sets = append(p.sets, &setEntry{opt: sp.Target, fn: sp.SetFn})
	case fixturespec.KindPin:
		p.pins = append(p.pins, &pinEntry{opt: sp.Target, val: sp.Pin})
	case fixturespec.KindInto:
		p.intos = append(p.intos, &intoEntry{opt: sp.Target, dst: sp.Into})
	case fixturespec.KindBare:
		p.bare = true
	case fixturespec.KindIn:
		p.store, p.storeGroup = &storeKey{storeType: sp.StoreType, name: sp.StoreName}, nil
	case fixturespec.KindRecord:
		p.closure, p.closureGroup = sp.Closure, nil
	case fixturespec.KindPreset:
		for _, m := range sp.Members {
			p.addSpec(fixturespec.SpecOf(m))
		}
	case fixturespec.KindCustom:
		sp.Custom.(planOption).addTo(p) //nolint:errcheck // This package creates only planOption values.
	}
}

func (p *fixturePlan) hasPin(typ reflect.Type, role string) bool {
	for _, pin := range p.pins {
		if pin.opt.Matches(typ, role) {
			return true
		}
	}
	return false
}

// optTarget is the target inside the option value of package fixture.
//
// Never write to an optTarget. Tests and [SessionBase.Concurrent] workers can share an
// option value in a package variable.
type optTarget = fixturespec.Target

// planOption is an option that this package creates through
// fixturespec.NewCustom, for example [Forwarded].
type planOption interface{ addTo(p *fixturePlan) }

// entryState holds the per-call state of an option entry. The call needs the
// roles to report an option that matches more than 1 role.
type entryState struct {
	used  bool
	roles []string
	// group is the forwardGroup of an option that came through [Forwarded].
	// Such an option can match nothing in this call, because the group checks
	// the option across all the calls that got it.
	group    *forwardGroup
	groupIdx int
}

// claim marks the entry with the group of a [Forwarded] option. If an inner
// Forwarded option already marked the entry, the entry keeps that mark.
func (e *entryState) claim(g *forwardGroup, idx int) {
	if e.group == nil {
		e.group, e.groupIdx = g, idx
	}
}

func (e *entryState) markUsed(role string) {
	e.used = true
	if !slices.Contains(e.roles, role) {
		e.roles = append(e.roles, role)
	}
	if e.group != nil {
		e.group.markUsed(e.groupIdx)
	}
}

// setEntry, pinEntry, and intoEntry are non-generic, because the plan does not
// need the type parameter of the option.
type setEntry struct {
	entryState

	opt *optTarget
	fn  func(ptr any, idx int)
}

type pinEntry struct {
	entryState

	opt *optTarget
	val any
}

type intoEntry struct {
	entryState

	opt *optTarget
	dst reflect.Value
}

// flattenPresets replaces each [fixture.Preset] value in opts with its
// members.
func flattenPresets(opts []fixture.Option) []fixture.Option {
	flat := make([]fixture.Option, 0, len(opts))
	for _, o := range opts {
		if sp := fixturespec.SpecOf(o); sp.Kind == fixturespec.KindPreset {
			members := make([]fixture.Option, len(sp.Members))
			for i, m := range sp.Members {
				members[i] = m
			}
			flat = append(flat, flattenPresets(members)...)
			continue
		}
		flat = append(flat, o)
	}
	return flat
}

// forwardGroup records which options of a caller the [Core.Fixture]
// calls used, across all the calls that get the group. More than 1
// [SessionBase.Concurrent] worker can get the same [Forwarded] option, so a mutex guards
// the use marks.
type forwardGroup struct {
	mu   sync.Mutex
	opts []fixture.Option
	used []bool
	// names is empty for an option that always applies.
	names []string
}

// addTo forwards each option into the fixturePlan of a call and marks the
// entries that it added. The marks go to entries of only 1 call, so addTo
// needs no mutex.
//
// An inner [Forwarded] option marks its entries first and keeps them, because
// the inner option reports them.
func (g *forwardGroup) addTo(p *fixturePlan) {
	for i, o := range g.opts {
		sp := fixturespec.SpecOf(o)
		if sp.Kind == fixturespec.KindIn {
			p.addSpec(sp)
			p.storeGroup, p.storeGroupIdx = g, i
			continue
		}
		sets, pins, intos := len(p.sets), len(p.pins), len(p.intos)
		p.addSpec(sp)
		if sp.Kind == fixturespec.KindRecord {
			p.closureGroup = g
		}
		for _, e := range p.sets[sets:] {
			e.claim(g, i)
		}
		for _, e := range p.pins[pins:] {
			e.claim(g, i)
		}
		for _, e := range p.intos[intos:] {
			e.claim(g, i)
		}
	}
}

func (g *forwardGroup) markUsed(idx int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.used[idx] = true
}

// report fails the test for the forwarded options that no call used.
func (g *forwardGroup) report(s *Core) {
	s.t.Helper()

	g.mu.Lock()
	defer g.mu.Unlock()

	var dead []string
	for i, used := range g.used {
		if !used {
			dead = append(dead, g.names[i])
		}
	}
	if len(dead) == 0 {
		return
	}
	s.t.Errorf(
		"dokime: forwarded options never applied by any call: %s; "+
			"nothing this scenario creates is addressed by them",
		strings.Join(dead, ", "),
	)
}

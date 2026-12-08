// This file contains the run of 1 fixture call.
//
// A store cannot write a child entity before its parent entity, so a fixture
// call always creates the parent entity first. A call creates the parent entities
// automatically. The test creates each child entity with its own call.

package dokime

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/sollniss/dokime/internal/fixturespec"
)

// fixtureRun is the state of a Fixture call or a FixtureN call.
type fixtureRun struct {
	s       *Core
	plan    *fixturePlan
	root    reflect.Type // the type of the entity that the call returns
	created []*fixtureRecord
	// err holds the first failure. The run does not call Fatalf, so that
	// TryFixture can return the failure. Each caller in the run must check for
	// a failure and return.
	err error
}

func (run *fixtureRun) newScope(memo map[fixtureKey]any) *fixtureScope {
	if memo == nil {
		memo = make(map[fixtureKey]any)
	}
	return &fixtureScope{run: run, memo: memo, visiting: make(map[fixtureKey]bool)}
}

func (run *fixtureRun) failf(format string, args ...any) {
	if run.err == nil {
		run.err = fmt.Errorf(format, args...)
	}
}

func (run *fixtureRun) checkOptions() error {
	if run.plan.store != nil && !run.plan.storeUsed && run.plan.storeGroup == nil {
		return fmt.Errorf(
			"dokime: Fixture: fixture.In(%s) was never applied; no type this call creates "+
				"has a fixture factory on that store",
			renderStoreKey(*run.plan.store),
		)
	}

	dead, ambiguous := run.collectProblems()
	if len(dead) == 0 && len(ambiguous) == 0 {
		return nil
	}

	var b strings.Builder
	if len(dead) > 0 {
		// The words "never applied" alone do not tell the reader what to do,
		// so the message shows the closure of the call and what to change.
		b.WriteString("dokime: Fixture: options never applied:")
		for _, o := range dead {
			b.WriteString(run.diagnose(o))
		}
	}
	if len(ambiguous) > 0 {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString("dokime: Fixture: ambiguous options:")
		for _, o := range ambiguous {
			b.WriteString(run.diagnoseAmbiguous(o))
		}
	}
	return errors.New(b.String())
}

// capture copies the value into each [fixture.Into] pointer that matches the type and
// the role.
func (run *fixtureRun) capture(typ reflect.Type, role string, val any) {
	for _, into := range run.plan.intos {
		if into.opt.Matches(typ, role) {
			into.markUsed(role)
			into.dst.Elem().Set(reflect.ValueOf(val))
		}
	}
}

// recapture copies the values into the [fixture.Into] pointers a second time,
// so the values contain the foreign keys of the deferred step.
func (run *fixtureRun) recapture() {
	for _, rec := range run.created {
		run.capture(rec.key.typ, rec.key.role, rec.val)
	}
}

func (run *fixtureRun) record() {
	if run.plan.closure == nil {
		return
	}
	entries := make([]fixturespec.ClosureEntry, 0, len(run.created))
	for _, rec := range run.created {
		entries = append(entries, fixturespec.ClosureEntry{
			Type:  rec.key.typ,
			Role:  rec.key.role,
			Value: rec.val,
		})
	}
	if g := run.plan.closureGroup; g != nil {
		g.mu.Lock()
		defer g.mu.Unlock()
		fixturespec.AppendClosure(run.plan.closure, entries)
		return
	}
	fixturespec.SetClosure(run.plan.closure, entries)
}

// creatorFor selects the store that creates the entities of the given type. If
// the call and the [Primary] marks select no store, creatorFor fails. It does
// not use the first store, because the first store can be the wrong shard.
func (run *fixtureRun) creatorFor(t reflect.Type) (registeredStore, registeredFixture, bool) {
	s := run.s

	// Usually only 1 store can create the type, so the first pass needs no
	// slices.
	var (
		first      registeredStore
		firstFix   registeredFixture
		candidateN int
	)
	for _, key := range s.storeOrder {
		rs := s.stores[key]
		f, ok := rs.fixtures[t]
		if !ok {
			continue
		}
		if p := run.plan; p.store != nil && *p.store == key {
			run.plan.storeUsed = true
			if g := run.plan.storeGroup; g != nil {
				g.markUsed(run.plan.storeGroupIdx)
			}
			return rs, f, true
		}
		if candidateN == 0 {
			first, firstFix = rs, f
		}
		candidateN++
	}

	switch candidateN {
	case 0:
		run.failf("dokime: Fixture: no fixture factory registered for type %s", t)
		return registeredStore{}, registeredFixture{}, false
	case 1:
		return first, firstFix, true
	}
	return run.primaryCreator(t)
}

// primaryCreator selects the store for a type that 2 or more stores can
// create. That is the store with the [Primary] mark. Without exactly 1 such
// store, primaryCreator fails.
func (run *fixtureRun) primaryCreator(t reflect.Type) (registeredStore, registeredFixture, bool) {
	s := run.s
	var (
		candidates []registeredStore
		fixtures   []registeredFixture
	)
	for _, key := range s.storeOrder {
		rs := s.stores[key]
		if f, ok := rs.fixtures[t]; ok {
			candidates = append(candidates, rs)
			fixtures = append(fixtures, f)
		}
	}

	primary := -1
	for i, f := range fixtures {
		if !f.primary {
			continue
		}
		if primary >= 0 {
			run.failf(
				"dokime: Fixture: %s is marked dokime.Primary() on more than one store (%s and %s)",
				t, renderStoreKey(candidates[primary].key), renderStoreKey(candidates[i].key),
			)
			return registeredStore{}, registeredFixture{}, false
		}
		primary = i
	}
	if primary >= 0 {
		return candidates[primary], fixtures[primary], true
	}

	names := make([]string, 0, len(candidates))
	for _, c := range candidates {
		names = append(names, renderStoreKey(c.key))
	}
	run.failf(
		"dokime: Fixture: %s can be created by %d stores (%s) and this call did not say which; "+
			"name one with fixture.In[StoreType](%q), or mark one dokime.Primary() at registration",
		t, len(candidates), strings.Join(names, ", "), candidates[0].key.name,
	)
	return registeredStore{}, registeredFixture{}, false
}

// runWriters runs the [WithWriter] functions of the other stores for the type.
func (run *fixtureRun) runWriters(typ reflect.Type, creator storeKey, val any) (any, bool) {
	s := run.s

	var ptr reflect.Value
	for _, key := range s.storeOrder {
		if key == creator {
			continue
		}
		w, ok := s.stores[key].writers[typ]
		if !ok {
			continue
		}
		if !ptr.IsValid() {
			ptr = reflect.New(typ)
			ptr.Elem().Set(reflect.ValueOf(val))
		}
		if err := w.write(s.fixtureCtx, s.stores[key].ref, ptr.Interface()); err != nil {
			run.failf("dokime: Fixture: error writing %s to store %s: %w", typ, renderStoreKey(key), err)
			return nil, false
		}
	}
	if !ptr.IsValid() {
		return val, true
	}
	return ptr.Elem().Interface(), true
}

// wireDeferred is the second step. For each entity with a [fixture.Deferred]
// link, wireDeferred resolves the parent entities and sets the foreign keys.
// Then it writes the entity again with [WithUpdate].
//
// The new fixtureScope of an entity also contains the entity itself, so a link
// back to the entity does not create a second one. After the step,
// wireDeferred copies the new entities back, so the siblings of a FixtureN
// call share a deferred parent entity.
func (run *fixtureRun) wireDeferred() bool {
	s := run.s
	if !s.helpers.has(markWireDeferred) {
		s.t.Helper()
		s.helpers.add(markWireDeferred)
	}

	//nolint:intrange // run.created increases in the for statement. A range reads the length once.
	for i := 0; i < len(run.created); i++ {
		rec := run.created[i]
		if len(rec.deferred) == 0 {
			continue
		}
		if rec.fixture.update == nil {
			run.failf(
				"dokime: Fixture: %s has a deferred link but no update function; "+
					"register one with dokime.WithUpdate",
				rec.key.typ,
			)
			return false
		}

		sc := run.newScope(maps.Clone(rec.scopeMemo))
		sc.memo[rec.key] = rec.val

		ptr := reflect.New(rec.key.typ)
		ptr.Elem().Set(reflect.ValueOf(rec.val))
		for _, e := range rec.deferred {
			parent := sc.resolve(e.parent, e.role)
			if parent == nil {
				return false
			}
			e.apply(ptr.Interface(), parent)
		}

		if err := rec.fixture.update(s.fixtureCtx, rec.store.ref, ptr.Interface()); err != nil {
			run.failf("dokime: Fixture: error updating %s: %w", rec.key.typ, err)
			return false
		}
		rec.val = ptr.Elem().Interface()
		rec.keepDeferredParents(sc)
	}
	return true
}

// collectProblems returns the options that matched nothing, and the options
// that name no role but matched more than 1 role.
func (run *fixtureRun) collectProblems() (dead []*optTarget, ambiguous []ambiguousOption) {
	visit := func(st *entryState, o *optTarget) {
		switch {
		case !st.used:
			// The group checks a forwarded option across all calls.
			if st.group == nil {
				dead = append(dead, o)
			}
		case len(st.roles) > 1 && !o.RoleSet && !o.AnyRole:
			ambiguous = append(ambiguous, ambiguousOption{opt: o, roles: st.roles})
		}
	}
	for _, o := range run.plan.sets {
		visit(&o.entryState, o.opt)
	}
	for _, o := range run.plan.pins {
		visit(&o.entryState, o.opt)
	}
	for _, o := range run.plan.intos {
		visit(&o.entryState, o.opt)
	}
	return dead, ambiguous
}

// diagnose explains why an option matched nothing, so the error message can say
// what to change.
func (run *fixtureRun) diagnose(o *optTarget) string {
	var b strings.Builder
	w := func(s string) { b.WriteString(s) }
	typ := o.Type.String()

	w("\n  ")
	w(o.Kind)
	w(" targets ")
	w(typ)
	if o.RoleSet {
		w(" under role ")
		w(strconv.Quote(o.Role))
	}

	w("\n  this call created: ")
	sameType := map[string]bool{}
	for i, rec := range run.created {
		if i > 0 {
			w(", ")
		}
		w(renderSlot(rec.key))
		if rec.key.typ == o.Type {
			sameType[rec.key.role] = true
		}
	}

	switch {
	case o.Type == run.root && !o.RoleSet:
		// Set and Into always reach the root entity, so only a pin comes here.
		w("\n  ")
		w(typ)
		w(" is the type this call creates, and a call always creates the entity " +
			"asked for, so it cannot be supplied. Use the existing value directly, or " +
			"pin it in a call for one of its children")

	case len(sameType) > 0:
		// The type is correct, but the role is wrong.
		w(diagnoseWrongRole(typ, sameType))

	case run.hasReverseLink(o.Type):
		// Usually the caller swapped the parent type and the child type.
		w("\n  no link goes from this call's entities to ")
		w(typ)
		w(", but ")
		w(typ)
		w(" links TO one of them. Did you mean s.Fixture[")
		w(typ)
		w("](...) instead?")

	case run.hasAnyLink(o.Type):
		w("\n  ")
		w(typ)
		w(" has links registered, but none of them is reachable from this call. " +
			"Mark the connecting link fixture.Required(), or create ")
		w(typ)
		w(" in its own call")

	default:
		w("\n  no link is registered between ")
		w(typ)
		w(" and anything else; register one with dokime.WithLink or fixture.NewLink")
	}
	return b.String()
}

func (run *fixtureRun) diagnoseAmbiguous(a ambiguousOption) string {
	quoted := make([]string, 0, len(a.roles))
	for _, r := range a.roles {
		quoted = append(quoted, fmt.Sprintf("%q", r))
	}
	slices.Sort(quoted)

	return fmt.Sprintf(
		"\n  %s targets %s, which this call reached under %d different links (roles %s)."+
			"\n  Name the one you mean with .On(edge), fixture.Via(edge, v) or .OnRole(...), "+
			"or write .OnAny() to mean all of them",
		a.opt.Kind, a.opt.Type, len(a.roles), strings.Join(quoted, ", "),
	)
}

// hasReverseLink reports whether a registered link goes from the type to the
// type of an entity that this call created.
func (run *fixtureRun) hasReverseLink(typ reflect.Type) bool {
	for key := range run.s.links {
		if key.child != typ {
			continue
		}
		for _, rec := range run.created {
			if rec.key.typ == key.parent {
				return true
			}
		}
	}
	return false
}

func (run *fixtureRun) hasAnyLink(typ reflect.Type) bool {
	for key := range run.s.links {
		if key.child == typ || key.parent == typ {
			return true
		}
	}
	return false
}

// fixtureScope holds the entities that 1 step can use when it resolves links. Each deferred step gets its own fixtureScope.
type fixtureScope struct {
	run      *fixtureRun
	memo     map[fixtureKey]any
	visiting map[fixtureKey]bool
}

// resolveParents resolves the parent entities of a type for the links that are
// not [fixture.Deferred]. It returns the functions that set the foreign keys,
// and the deferred links.
//
// resolveParents skips a link that is not [fixture.Required] if the call
// provided no value for the link. [fixture.Bare] applies this rule to Required
// links too.
func (sc *fixtureScope) resolveParents(typ reflect.Type) ([]func(childPtr any), []fixtureEdge, bool) {
	if !sc.run.s.helpers.has(markResolveParents) {
		sc.run.s.t.Helper()
		sc.run.s.helpers.add(markResolveParents)
	}

	var (
		wiring   []func(childPtr any)
		deferred []fixtureEdge
	)
	for _, e := range sc.run.s.linkEdges(typ) {
		autoCreate := e.required && !sc.run.plan.bare
		if !autoCreate && !sc.run.plan.hasPin(e.parent, e.role) {
			continue
		}
		if e.deferred {
			deferred = append(deferred, e)
			continue
		}
		parent := sc.resolve(e.parent, e.role)
		if parent == nil {
			return nil, nil, false
		}
		wiring = append(wiring, func(childPtr any) { e.apply(childPtr, parent) })
	}
	return wiring, deferred, true
}

// resolve returns the entity for a type and a role: an entity of the scope, an
// entity that the call provided, or a new entity.
func (sc *fixtureScope) resolve(typ reflect.Type, role string) any {
	s := sc.run.s
	if !s.helpers.has(markResolve) {
		s.t.Helper()
		s.helpers.add(markResolve)
	}

	key := fixtureKey{typ: typ, role: role}
	if v, ok := sc.memo[key]; ok {
		return v
	}
	for _, pin := range sc.run.plan.pins {
		if pin.opt.Matches(typ, role) {
			pin.markUsed(role)
			sc.memo[key] = pin.val
			sc.run.capture(typ, role, pin.val)
			return pin.val
		}
	}
	if sc.visiting[key] {
		sc.run.failf(
			"dokime: Fixture: required-link cycle through %s (role %q); mark one edge "+
				"fixture.Deferred() and register dokime.WithUpdate for its child",
			typ, role,
		)
		return nil
	}
	sc.visiting[key] = true

	wiring, deferred, ok := sc.resolveParents(typ)
	if !ok {
		return nil
	}
	rec := sc.create(key, wiring, deferred, 0)
	if rec == nil {
		return nil
	}

	delete(sc.visiting, key)
	sc.memo[key] = rec.val
	return rec.val
}

// create runs the fixture factory for an entity. The [fixture.Set] functions run
// before the functions that set the foreign keys.
func (sc *fixtureScope) create(key fixtureKey, wiring []func(any), deferred []fixtureEdge, idx int) *fixtureRecord {
	s := sc.run.s
	if !s.helpers.has(markCreate) {
		s.t.Helper()
		s.helpers.add(markCreate)
	}

	store, fixture, ok := sc.run.creatorFor(key.typ)
	if !ok {
		return nil
	}

	mods := func(ptr any) {
		for _, set := range sc.run.plan.sets {
			if set.opt.Matches(key.typ, key.role) {
				set.markUsed(key.role)
				set.fn(ptr, idx)
			}
		}
		for _, w := range wiring {
			w(ptr)
		}
	}

	val, err := fixture.create(s.fixtureCtx, store.ref, mods)
	if err != nil {
		sc.run.failf("dokime: Fixture: error creating fixture %s: %w", key.typ, err)
		return nil
	}

	val, ok = sc.run.runWriters(key.typ, store.key, val)
	if !ok {
		return nil
	}

	rec := &fixtureRecord{
		key:       key,
		store:     store,
		fixture:   fixture,
		val:       val,
		deferred:  deferred,
		scopeMemo: sc.memo,
	}
	sc.run.created = append(sc.run.created, rec)
	sc.run.capture(key.typ, key.role, val)
	return rec
}

// fixtureKey identifies the position of an entity in a call. 2 links to a type
// share an entity only if they have the same role.
type fixtureKey struct {
	typ  reflect.Type
	role string
}

// fixtureRecord is an entity that the call created.
type fixtureRecord struct {
	key      fixtureKey
	store    registeredStore
	fixture  registeredFixture
	val      any
	deferred []fixtureEdge
	// scopeMemo is the entity map of the fixtureScope that created this entity.
	// A deferred step starts from a copy of this map.
	scopeMemo map[fixtureKey]any
}

// keepDeferredParents copies the new entities of the deferred step sc into
// the map of the fixtureScope that created rec.
//
// The entry for the entity itself belongs only to this step. It must not go
// back into the map of the fixtureScope that created the entity. Otherwise a
// sibling becomes the parent entity of the next sibling.
func (rec *fixtureRecord) keepDeferredParents(sc *fixtureScope) {
	for key, val := range sc.memo {
		if key == rec.key {
			continue
		}
		if _, ok := rec.scopeMemo[key]; !ok {
			rec.scopeMemo[key] = val
		}
	}
}

type ambiguousOption struct {
	opt   *optTarget
	roles []string
}

// diagnoseWrongRole explains that the call created the type of an option, but
// only under the roles of the set roles.
func diagnoseWrongRole(typ string, roles map[string]bool) string {
	var named, all []string
	for r := range roles {
		all = append(all, strconv.Quote(r))
		if r != "" {
			named = append(named, r)
		}
	}
	slices.Sort(all)
	slices.Sort(named)

	var b strings.Builder
	b.WriteString("\n  ")
	b.WriteString(typ)
	b.WriteString(" was created, but under role ")
	b.WriteString(strings.Join(all, " and "))
	b.WriteString(".")
	if len(named) > 0 {
		b.WriteString(" Target it with .On(edge) for that link, or .OnRole(")
		b.WriteString(strconv.Quote(named[0]))
		b.WriteString(").")
	}
	if len(named) < len(all) {
		b.WriteString(" The default role is reached by dropping the role restriction entirely.")
	}
	return b.String()
}

func renderSlot(k fixtureKey) string {
	if k.role == "" {
		return k.typ.String()
	}
	return fmt.Sprintf("%s(%q)", k.typ, k.role)
}

func renderStoreKey(k storeKey) string {
	if k.name == "" {
		return k.storeType.String()
	}
	return fmt.Sprintf("%s(%q)", k.storeType, k.name)
}

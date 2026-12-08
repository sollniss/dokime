// This file contains the bind of each copy of a custom session. The bind
// checks the session type, gives each copy its fields, and runs the hooks of
// the helpers.

package dokime

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sollniss/dokime/internal/engine"
)

// sessionShape records the fields that the environment binds and the hooks
// that it runs for a session that it creates or copies. [NewCustomEnvironment]
// inspects the session type once, when it creates the environment.
type sessionShape struct {
	// refPaths are the fields of the type engine.Ref, for example the field
	// of an ext.SessionRef inside a mixin.
	refPaths [][]int
	// corePaths are the *Core fields of the types of this package, for
	// example the field of an UpstreamHandle that the session holds.
	// [sessionShape.tie] sets no other field by its type.
	corePaths  [][]int
	boundPaths [][]int
	selfPaths  [][]int
	// ifaceFields are the fields of an interface type. [sessionShape.tie] sees
	// the values in these fields only after the factory returns a session.
	ifaceFields []ifaceField
	// ifaceSeen caches the result of reachesBindTarget per type, so the shape
	// looks into each type once, not once per copy.
	ifaceSeen *sync.Map
	hooks     helperHooks
}

type ifaceField struct {
	path []int
	name string
}

// inspectSessionShape validates the session type S and finds its sessionShape.
// If lenient is true, inspectSessionShape allows the session types that a
// [WithRebind] function can complete.
func inspectSessionShape[S any](lenient bool) (sessionShape, error) {
	shape := sessionShape{ifaceSeen: &sync.Map{}}
	st := reflect.TypeFor[S]()
	elem := st.Elem()
	w := &sessionWalk{owner: st, lenient: lenient, shape: &shape}
	if err := w.walk(elem, nil, st.String(), false); err != nil {
		return shape, err
	}
	if !w.hasBase && !lenient {
		return shape, fmt.Errorf(
			"dokime: session type %s has no dokime.SessionBase[%s]; embed it as a value field",
			st, st,
		)
	}
	for i := range elem.NumField() {
		f := elem.Field(i)
		if !descends(f.Type) {
			continue
		}
		// The method set of the session itself is not important here: each
		// field of the session runs its hooks, embedded or not.
		err := collectHooks(f.Type, []int{i}, st.String()+"."+f.Name, true, &shape.hooks)
		if err != nil {
			return shape, err
		}
	}
	return shape, nil
}

// copy returns a shallow copy of the parent session for a sub-session or a worker.
func (sh sessionShape) copy(parent any) any {
	elem := reflect.ValueOf(parent).Elem()
	nv := reflect.New(elem.Type())
	nv.Elem().Set(elem)
	return nv.Interface()
}

// tie completes a session that a factory returned, or a copy of a session for
// a sub-session or a worker:
//   - It binds each SessionBase, each app, and each named *Core
//     field to the given Core.
//   - It sets each Self to the session.
//   - It runs the [Binder] hooks.
//
// tie always replaces the bound values, not only the nil values. Without this
// rule, a copy of the parent session keeps the child session on the test of the
// parent. If an interface field holds a helper or an app, tie fails the test,
// because the session type does not show such a value.
func (sh sessionShape) tie(t *testing.T, sess any, core *Core) {
	v := reflect.ValueOf(sess)
	if !v.IsValid() || v.IsNil() {
		return
	}
	elem := v.Elem()
	coreVal := reflect.ValueOf(core)
	for _, p := range sh.corePaths {
		writable(elem.FieldByIndex(p)).Set(coreVal)
	}
	for _, p := range sh.refPaths {
		ref := writable(elem.FieldByIndex(p)).Addr().Interface().(*coreRef) //nolint:errcheck // Recorded because it is a coreRef.
		engine.SetRef(ref, core)
	}
	for _, p := range sh.boundPaths {
		bound := writable(elem.FieldByIndex(p)).Addr().Interface().(sessionBound) //nolint:errcheck // Recorded because it is a sessionBound.
		bound.bindSession(core)
	}
	for _, p := range sh.selfPaths {
		writable(elem.FieldByIndex(p)).Field(0).Set(v)
	}
	for _, f := range sh.ifaceFields {
		fv := elem.FieldByIndex(f.path)
		if fv.IsNil() {
			continue
		}
		if dt := fv.Elem().Type(); sh.reachesBindTarget(dt) {
			t.Helper()
			t.Fatalf(
				"dokime: session type %s: %s holds a %s, which has a helper or an app; they cannot "+
					"be bound through an interface, so give it a field of its own type",
				v.Type(), f.name, dt,
			)
		}
	}
	for _, p := range sh.hooks.bind {
		b := helperAt(elem, p).(Binder) //nolint:errcheck // Recorded because it is a Binder.
		b.Bind(t, core.FactoryContext())
	}
}

// reachesBindTarget is the reachesBindTarget function with a cache per type.
func (sh sessionShape) reachesBindTarget(t reflect.Type) bool {
	if r, ok := sh.ifaceSeen.Load(t); ok {
		return r.(bool) //nolint:errcheck // The map holds only bool values.
	}
	r := reachesBindTarget(t, map[reflect.Type]bool{})
	sh.ifaceSeen.Store(t, r)
	return r
}

// sessionWalk records the fields of the session type owner that
// [sessionShape.tie] must set on each copy. For a session with a [WithRebind]
// function, w.lenient is true. That function sets the fields that
// [sessionShape.tie] cannot reach.
type sessionWalk struct {
	owner   reflect.Type
	lenient bool
	shape   *sessionShape
	hasBase bool
}

// walk records the fields of the struct type t. It returns an error for a
// field that can keep a copy bound to the parent session. If hooked is true, t
// is inside a value with a [Binder] hook, and the hook sets the session of the
// value.
func (w *sessionWalk) walk(t reflect.Type, prefix []int, path string, hooked bool) error {
	for i := range t.NumField() {
		f := t.Field(i)
		idx := append(slices.Clone(prefix), i)
		if err := w.field(t, f, idx, path+"."+f.Name, hooked, len(prefix) == 0); err != nil {
			return err
		}
	}
	return nil
}

// field records the field f of the struct type t. top is true for a field of
// the session itself.
func (w *sessionWalk) field(
	t reflect.Type, f reflect.StructField, idx []int, fieldPath string, hooked, top bool,
) error {
	ft := f.Type
	shape := w.shape
	switch {
	case ft == reflect.TypeFor[*Core]():
		return walkCoreField(t, f, w.owner, idx, fieldPath, w.lenient || hooked, shape)
	case ft == reflect.TypeFor[coreRef]():
		shape.refPaths = append(shape.refPaths, idx)
	case isSessionBaseType(ft):
		w.hasBase = true
		shape.boundPaths = append(shape.boundPaths, idx)
		return checkSessionBase(ft, w.owner, fieldPath, top)
	case isSelfType(ft):
		shape.selfPaths = append(shape.selfPaths, idx)
		return checkSelf(ft, w.owner, fieldPath)
	case isBoundType(ft):
		shape.boundPaths = append(shape.boundPaths, idx)
	case ft == reflect.TypeFor[Session]():
		if !hooked && !w.lenient {
			return unboundSessionField(w.owner, fieldPath, "dokime.Session")
		}
	case ft.Kind() == reflect.Interface:
		shape.ifaceFields = append(shape.ifaceFields, ifaceField{path: idx, name: fieldPath})
	case ft.Kind() == reflect.Struct:
		inner := hooked || reflect.PointerTo(ft).Implements(reflect.TypeFor[Binder]())
		return w.walk(ft, idx, fieldPath, inner)
	case w.lenient:
		// The WithRebind function must set this field.
	default:
		return rejectIndirect(ft, w.owner, fieldPath)
	}
	return nil
}

// walkCoreField records the *Core field f of the struct type t. An embedded
// *Core promotes the methods of the Core. Every copy shares it, so
// walkCoreField rejects it. [sessionShape.tie] sets the *Core fields of the
// types of this package, for example of an UpstreamHandle that the session
// holds. If maintained is true, a Binder hook or a WithRebind function sets
// the field. Any other *Core field gives an error.
func walkCoreField(
	t reflect.Type, f reflect.StructField, owner reflect.Type,
	idx []int, fieldPath string, maintained bool, shape *sessionShape,
) error {
	switch {
	case f.Anonymous:
		return fmt.Errorf(
			"dokime: session type %s embeds *dokime.Core; embed dokime.SessionBase[%s] instead",
			owner, owner,
		)
	case t.PkgPath() == reflect.TypeFor[Core]().PkgPath():
		shape.corePaths = append(shape.corePaths, idx)
	case !maintained:
		return unboundSessionField(owner, fieldPath, "*dokime.Core")
	}
	return nil
}

// checkSessionBase checks the SessionBase field of the session type owner.
// The field must be on the session itself. The type parameter of the field
// must be the session type.
func checkSessionBase(ft, owner reflect.Type, fieldPath string, top bool) error {
	if !top {
		return fmt.Errorf(
			"dokime: session type %s: %s is a SessionBase inside a field; SessionBase belongs "+
				"on the session itself, and a helper reaches its session through dokime.Self[%s]",
			owner, fieldPath, owner,
		)
	}
	base := reflect.Zero(ft).Interface().(sessionBaseMarker) //nolint:errcheck // isSessionBaseType checked the type.
	if got := base.sessionBaseType(); got != owner {
		return fmt.Errorf(
			"dokime: session type %s: %s is a SessionBase[%s]; its type parameter must be "+
				"the session type itself, SessionBase[%s]", owner, fieldPath, got, owner,
		)
	}
	return nil
}

// checkSelf checks that the Self field belongs to the session type owner.
func checkSelf(ft, owner reflect.Type, fieldPath string) error {
	self := reflect.Zero(ft).Interface().(selfMarker) //nolint:errcheck // isSelfType checked the type.
	if got := self.selfOwnerType(); got != owner {
		return fmt.Errorf(
			"dokime: session type %s: %s is a Self[%s], but it is reached from a %s; "+
				"use dokime.Self[%s]", owner, fieldPath, got, owner, owner,
		)
	}
	return nil
}

func isSessionBaseType(t reflect.Type) bool {
	return isDokimeGeneric(t, "SessionBase", reflect.TypeFor[sessionBaseMarker]())
}

func isSelfType(t reflect.Type) bool {
	return isDokimeGeneric(t, "Self", reflect.TypeFor[selfMarker]())
}

// isBoundType reports whether t is a type of this package that
// [sessionShape.tie] binds to a Core. A type from another package that embeds
// such a type is not a bound type, so the walk looks into its fields.
func isBoundType(t reflect.Type) bool {
	return t.Kind() == reflect.Struct &&
		t.PkgPath() == reflect.TypeFor[Core]().PkgPath() &&
		reflect.PointerTo(t).Implements(reflect.TypeFor[sessionBound]())
}

// isDokimeGeneric reports whether t is a type of the generic struct of this
// package with the given name. A struct that embeds the type also implements the marker, so
// the marker alone does not identify the type.
func isDokimeGeneric(t reflect.Type, name string, marker reflect.Type) bool {
	return t.Kind() == reflect.Struct &&
		t.PkgPath() == reflect.TypeFor[Core]().PkgPath() &&
		strings.HasPrefix(t.Name(), name+"[") &&
		t.Implements(marker)
}

// isBindTarget reports whether [sessionShape.tie] binds a value of type t on
// each copy of a session. These types are a [Self], a bound value of this
// package, and a struct with a [Binder] hook.
func isBindTarget(t reflect.Type) bool {
	return isSelfType(t) || isBoundType(t) ||
		(t.Kind() == reflect.Struct && reflect.PointerTo(t).Implements(reflect.TypeFor[Binder]()))
}

// descends reports whether the walk functions look inside t. A Core
// holds every app and helper of every test, so a walk inside it finds all
// values. The fields of a [Self] or of an app belong to that value.
func descends(t reflect.Type) bool {
	return t.Kind() == reflect.Struct && t != reflect.TypeFor[Core]() &&
		!isSelfType(t) && !isBoundType(t)
}

// reachesBindTarget reports whether a value of type t can hold a value that
// [sessionShape.tie] binds, at any level. It does not look into interfaces,
// because the type does not show their values. The seen map stops the
// recursion for a type that contains itself.
func reachesBindTarget(t reflect.Type, seen map[reflect.Type]bool) bool {
	if seen[t] {
		return false
	}
	seen[t] = true
	if isBindTarget(t) {
		return true
	}
	switch t.Kind() { //nolint:exhaustive // No other kind can hold a value that [sessionShape.tie] binds.
	case reflect.Struct:
		if !descends(t) {
			return false
		}
		for f := range t.Fields() {
			if reachesBindTarget(f.Type, seen) {
				return true
			}
		}
	case reflect.Pointer, reflect.Array, reflect.Slice, reflect.Chan:
		return reachesBindTarget(t.Elem(), seen)
	case reflect.Map:
		return reachesBindTarget(t.Key(), seen) || reachesBindTarget(t.Elem(), seen)
	}
	return false
}

// rejectIndirect returns an error if the field type ft can hold a value that
// [sessionShape.tie] binds behind a pointer or inside a container. Without the
// error, such a value silently keeps the session of the parent.
func rejectIndirect(ft, owner reflect.Type, fieldPath string) error {
	if !reachesBindTarget(ft, map[reflect.Type]bool{}) {
		return nil
	}
	if ft.Kind() == reflect.Pointer && ft.Elem().Kind() == reflect.Struct {
		return fmt.Errorf(
			"dokime: session type %s: %s is a pointer to %s, which holds a helper or an app; "+
				"use a value field, so each sub-session and worker gets its own copy bound to its "+
				"own session", owner, fieldPath, ft.Elem(),
		)
	}
	return fmt.Errorf(
		"dokime: session type %s: %s is a %s, which holds a helper or an app behind a pointer "+
			"or inside a collection; dokime binds them only through struct value fields, so give "+
			"each helper and app its own field", owner, fieldPath, ft,
	)
}

// writable returns v as a value that the reflect package can set. v must have
// an address. The reflect package does not let code set a field that the code
// reaches through an unexported field. Sessions and helpers are usually in test
// packages, where names often start with a small letter.
func writable(v reflect.Value) reflect.Value {
	return reflect.NewAt(v.Type(), v.Addr().UnsafePointer()).Elem()
}

// unboundSessionField returns the error for a field of type typ that holds
// the session outside a value with a [Binder] hook. Nothing sets such a field
// on a copy, so the copy of a sub-session or a worker keeps the session of the
// parent.
func unboundSessionField(owner reflect.Type, fieldPath, typ string) error {
	return fmt.Errorf(
		"dokime: session type %s: %s is a %s field, so each sub-session and worker keeps the "+
			"session of the parent; hold the session in an ext.SessionRef, or set the field in a "+
			"Bind method of a dokime.Binder", owner, fieldPath, typ,
	)
}

// helperHooks holds the index paths of the session fields that have hook
// methods. The paths are in the order of the fields. A field comes before the
// fields that it holds.
type helperHooks struct {
	beforeEach [][]int
	afterEach  [][]int
	bind       [][]int
}

// collectHooks records the hook methods of the value of the struct type t at
// the given path and of the structs that this value holds. own is false for an
// embedded field, because Go promotes its methods to the outer field. These
// methods must not run a second time.
func collectHooks(
	t reflect.Type,
	path []int,
	name string,
	own bool,
	hooks *helperHooks,
) error {
	kinds := hooks.kinds()
	for _, k := range kinds {
		if own && k.declares(t) {
			*k.paths = append(*k.paths, path)
		}
	}

	for i := range t.NumField() {
		f := t.Field(i)
		if !descends(f.Type) {
			continue
		}
		if f.Anonymous {
			for _, k := range kinds {
				if k.declares(f.Type) && !k.declares(t) {
					return fmt.Errorf(
						"dokime: %s embeds more than one field with a %s method, so none is promoted "+
							"and none would run; declare %s on %s and call each embedded field's",
						name, k.name, k.name, t,
					)
				}
			}
		}
		if err := collectHooks(
			f.Type, append(slices.Clone(path), i), name+"."+f.Name, !f.Anonymous, hooks,
		); err != nil {
			return err
		}
	}
	return nil
}

func (h *helperHooks) kinds() []hookKind {
	return []hookKind{
		{"BeforeEach", reflect.TypeFor[beforeEacher](), true, &h.beforeEach},
		{"AfterEach", reflect.TypeFor[afterEacher](), true, &h.afterEach},
		{"Bind", reflect.TypeFor[Binder](), false, &h.bind},
	}
}

func (h *helperHooks) runBefore(sess any) {
	if len(h.beforeEach) == 0 {
		return
	}
	elem := reflect.ValueOf(sess).Elem()
	for _, p := range h.beforeEach {
		helperAt(elem, p).(beforeEacher).BeforeEach() //nolint:errcheck // Recorded because it has BeforeEach.
	}
}

// afterEachers returns the helpers with an AfterEach method, in the reverse
// order of the fields. That is the order in which their AfterEach methods run.
func (h *helperHooks) afterEachers(sess any) []afterEacher {
	if len(h.afterEach) == 0 {
		return nil
	}
	elem := reflect.ValueOf(sess).Elem()
	helpers := make([]afterEacher, len(h.afterEach))
	for i, p := range h.afterEach {
		helpers[len(helpers)-1-i] = helperAt(elem, p).(afterEacher) //nolint:errcheck // Recorded because it has AfterEach.
	}
	return helpers
}

type (
	beforeEacher interface{ BeforeEach() }
	afterEacher  interface{ AfterEach() }
)

// hookKind is a hook method, with the types that it applies to.
type hookKind struct {
	name       string
	iface      reflect.Type
	helperOnly bool
	paths      *[][]int
}

// declares reports whether a field value of the struct type t runs this hook.
func (k hookKind) declares(t reflect.Type) bool {
	return (!k.helperOnly || isHelper(t)) && reflect.PointerTo(t).Implements(k.iface)
}

// isHelper reports whether t is a helper: a struct that holds a [Self], other
// than Self itself.
func isHelper(t reflect.Type) bool {
	return t.Kind() == reflect.Struct && !isSelfType(t) && containsSelf(t)
}

// containsSelf reports whether the struct type t holds a [Self] through value
// fields, because [sessionShape.tie] can set a Self only through value fields.
// A walk through value fields also ends for a type that contains itself.
func containsSelf(t reflect.Type) bool {
	for f := range t.Fields() {
		ft := f.Type
		if isSelfType(ft) || (descends(ft) && containsSelf(ft)) {
			return true
		}
	}
	return false
}

// helperAt returns a pointer to the value at the given path. The fields on the
// path can be unexported.
func helperAt(elem reflect.Value, path []int) any {
	return writable(elem.FieldByIndex(path)).Addr().Interface()
}

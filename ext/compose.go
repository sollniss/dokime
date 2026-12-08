package ext

import (
	"fmt"
	"reflect"
	"sync"

	"github.com/sollniss/dokime/assertion"
)

// MixinBase is the base of a mixin that works with every protocol, for
// example the JSON mixin of x/jsonq. A mixin embeds *MixinBase[Self] and adds
// its own methods. The HTTP response, the gRPC response, and the WebSocket
// message hold a MixinBase:
//
//	func (e *BodyExt[Self]) BodyEq(want string) Self {
//		e.Payload.T.Helper()
//		if e.Chain.Failed() {
//			return e.Owner
//		}
//		if got := string(e.Payload.Body); got != want {
//			e.Chain.Derive("BodyEq").
//				Failf("assert", "got %q", got)
//		}
//		return e.Owner
//	}
type MixinBase[Self any] struct {
	// Payload holds the data of the value: the body and the test handle.
	Payload *assertion.Payload
	// Owner is the composite value. The methods of a mixin return it.
	Owner Self
	// Chain is the failure chain that all assertions on the value share.
	Chain *assertion.Chain
}

// Compose creates a new value of the composite type R for a protocol
// package. R is a pointer to a struct that embeds Base as a value, next to
// the mixins of the test. bind gets a pointer to the Base field, sets the
// fields of the base, and returns the *M that the mixins point to. Then
// Compose sets the base pointer of each mixin that embeds *Base or *M:
//
//	resp := ext.Compose(func(b *ResponseBase[R], self R) *ext.MixinBase[R] {
//		b.bind(rec, chain, self)
//		return &b.mixin
//	})
//
// Compose panics if R is not a struct pointer, does not embed Base, or embeds
// a mixin through an unexported type. [CheckComposite] finds these problems
// before the first value.
func Compose[R any, Base any, M any](bind func(base *Base, self R) *M) R {
	rt := reflect.TypeFor[R]()
	if err := checkStructPointer(rt); err != nil {
		panic(err.Error())
	}
	// Take no address of a local R, so only the struct value needs an
	// allocation.
	ptr := reflect.New(rt.Elem())
	r := ptr.Interface().(R) //nolint:errcheck // The value has the type R.
	v := ptr.Elem()

	plan, err := compositePlanFor[R, Base, M](v.Type())
	if err != nil {
		panic(err.Error())
	}
	basePtr := v.Field(plan.baseIdx).Addr()
	base := basePtr.Interface().(*Base) //nolint:errcheck // compositePlanFor checks the type.
	mixin := reflect.ValueOf(bind(base, r))
	for _, e := range plan.exts {
		f := v.Field(e.idx)
		if e.isPtr {
			if f.IsNil() {
				f.Set(reflect.New(f.Type().Elem()))
			}
			f = f.Elem()
		}
		if e.mixin {
			f.FieldByIndex(e.innerIdx).Set(mixin)
		} else {
			f.FieldByIndex(e.innerIdx).Set(basePtr)
		}
	}
	return r
}

// CheckComposite checks the composite type R as [Compose] does, without a
// value. If R has a problem that makes Compose panic, it returns the error of
// the first problem that it finds. Call it in the function that creates an
// environment or an app with the type R. Then a wrong type fails before the
// first value.
func CheckComposite[R any, Base any, M any]() error {
	rt := reflect.TypeFor[R]()
	if err := checkStructPointer(rt); err != nil {
		return err
	}
	_, err := compositePlanFor[R, Base, M](rt.Elem())
	return err
}

// Embeds reports whether the composite type R has a mixin that embeds *M.
// R, Base, and M are the type arguments of [Compose]. A protocol package uses
// Embeds to skip the work for the payload of the [MixinBase] when no mixin
// reads it. If R is not a struct pointer, Embeds returns false. For the other
// problems of R, Embeds panics as Compose does.
func Embeds[R any, Base any, M any]() bool {
	rt := reflect.TypeFor[R]()
	if rt.Kind() != reflect.Pointer || rt.Elem().Kind() != reflect.Struct {
		return false
	}
	plan, err := compositePlanFor[R, Base, M](rt.Elem())
	if err != nil {
		panic(err.Error())
	}
	return plan.usesMixin
}

func checkStructPointer(rt reflect.Type) error {
	if rt.Kind() != reflect.Pointer || rt.Elem().Kind() != reflect.Struct {
		return fmt.Errorf("ext: composite type %s is not a struct pointer", rt)
	}
	return nil
}

// compositePlan holds the field indexes of a composite type.
type compositePlan struct {
	baseType, mixinPtrType reflect.Type

	baseIdx int
	exts    []compositeExt
	// usesMixin is true if a mixin embeds *M.
	usesMixin bool
}

// compositeExt gives the position of the base pointer field inside a mixin
// that a composite type embeds.
type compositeExt struct {
	idx      int   // index of the mixin field in the composite type
	innerIdx []int // index path of the base pointer field in the mixin
	isPtr    bool  // the composite type embeds the mixin as a pointer
	mixin    bool  // the base pointer field is *M, not *Base
}

// compositePlans holds the plan of each composite type. The struct type is the
// key, because a key with all 3 types allocates on each lookup. The cache does
// not keep a plan for another base or mixin type.
//
//nolint:gochecknoglobals // One cache per process, by type. A sync.Map is safe for parallel tests.
var compositePlans sync.Map // reflect.Type -> *compositePlan

func compositePlanFor[R any, Base any, M any](structType reflect.Type) (*compositePlan, error) {
	baseType, mixinPtrType := reflect.TypeFor[Base](), reflect.TypeFor[*M]()
	if p, ok := compositePlans.Load(structType); ok {
		plan := p.(*compositePlan) //nolint:errcheck // The map holds only *compositePlan values.
		if plan.baseType == baseType && plan.mixinPtrType == mixinPtrType {
			return plan, nil
		}
		return computeCompositePlan(structType, baseType, reflect.TypeFor[*Base](), mixinPtrType)
	}
	plan, err := computeCompositePlan(structType, baseType, reflect.TypeFor[*Base](), mixinPtrType)
	if err != nil {
		return nil, err
	}
	compositePlans.Store(structType, plan)
	return plan, nil
}

func computeCompositePlan(structType, baseType, basePtrType, mixinPtrType reflect.Type) (*compositePlan, error) {
	typeName := "*" + structType.String()
	plan := &compositePlan{baseType: baseType, mixinPtrType: mixinPtrType, baseIdx: -1}
	for i := range structType.NumField() {
		f := structType.Field(i)
		if !f.Anonymous {
			continue
		}
		if f.Type == baseType {
			plan.baseIdx = i
			continue
		}
		extStruct, isPtr := extStructOf(f.Type)
		if extStruct == nil {
			continue
		}
		inner, isMixin, ok := extBaseField(extStruct, basePtrType, mixinPtrType)
		if !ok {
			continue
		}
		if !f.IsExported() {
			return nil, fmt.Errorf(
				"ext: type %s: field %q is a mixin embedded via an "+
					"unexported type: mixin types must be exported so dokime can wire them",
				typeName, f.Name,
			)
		}
		plan.exts = append(plan.exts, compositeExt{idx: i, innerIdx: inner.Index, isPtr: isPtr, mixin: isMixin})
		plan.usesMixin = plan.usesMixin || isMixin
	}
	if plan.baseIdx < 0 {
		return nil, fmt.Errorf(
			"ext: type %s: no embedded field of type %s: every composite type of this kind must embed it",
			typeName, baseType,
		)
	}
	return plan, nil
}

// extBaseField finds the base pointer field of a mixin struct: a field of
// type *Base or *M that the mixin embeds. The second result is true for *M.
func extBaseField(extStruct, basePtrType, mixinPtrType reflect.Type) (reflect.StructField, bool, bool) {
	for f := range extStruct.Fields() {
		if !f.Anonymous {
			continue
		}
		switch f.Type {
		case basePtrType:
			return f, false, true
		case mixinPtrType:
			return f, true, true
		}
	}
	return reflect.StructField{}, false, false
}

// extStructOf returns the struct type of a field that can hold an extension:
// a struct or a pointer to a struct. The second result is true for a pointer.
func extStructOf(fieldType reflect.Type) (reflect.Type, bool) {
	switch {
	case fieldType.Kind() == reflect.Struct:
		return fieldType, false
	case fieldType.Kind() == reflect.Pointer && fieldType.Elem().Kind() == reflect.Struct:
		return fieldType.Elem(), true
	default:
		return nil, false
	}
}

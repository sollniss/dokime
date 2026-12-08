package dokime

import (
	"reflect"
	"testing"

	storea "github.com/sollniss/dokime/internal/collidetest/a/store"
	storeb "github.com/sollniss/dokime/internal/collidetest/b/store"
)

func TestComputeStoreOrder_IsStableForTypesWithSameName(t *testing.T) {
	ta := reflect.TypeFor[storea.T]()
	tb := reflect.TypeFor[storeb.T]()

	if ta.String() != tb.String() {
		t.Fatalf("test precondition failed: expected colliding String(), got %q vs %q",
			ta.String(), tb.String())
	}
	if ta == tb {
		t.Fatal("test precondition failed: types are not distinct")
	}

	stores := map[storeKey]registeredStore{
		{storeType: ta}: {key: storeKey{storeType: ta}},
		{storeType: tb}: {key: storeKey{storeType: tb}},
	}

	// The order is complete, so the order of the map does not change the
	// result.
	want := computeStoreOrder(stores)
	if len(want) != 2 {
		t.Fatalf("expected 2 keys, got %d", len(want))
	}
	if want[0].storeType == want[1].storeType {
		t.Fatal("expected the two colliding keys to be ordered distinctly")
	}
	for i := range 1000 {
		got := computeStoreOrder(stores)
		if got[0].storeType != want[0].storeType || got[1].storeType != want[1].storeType {
			t.Fatalf("store order is not deterministic: run %d gave [%s, %s], want [%s, %s]",
				i,
				typeIdentity(got[0].storeType), typeIdentity(got[1].storeType),
				typeIdentity(want[0].storeType), typeIdentity(want[1].storeType))
		}
	}
}

func TestTypeIdentity_DistinguishesCollidingTypes(t *testing.T) {
	ta := reflect.TypeFor[storea.T]()
	tb := reflect.TypeFor[storeb.T]()

	// For a type with a name, typeIdentity contains the full package path.
	// String() does not contain it.
	if got := typeIdentity(ta); got != "github.com/sollniss/dokime/internal/collidetest/a/store.T" {
		t.Errorf("typeIdentity(a.T) = %q", got)
	}
	if typeIdentity(ta) == typeIdentity(tb) {
		t.Errorf("typeIdentity must distinguish a.T from b.T, both gave %q", typeIdentity(ta))
	}

	// The 2 pointer types also have the same String(), *store.T.
	pa := reflect.TypeFor[*storea.T]()
	pb := reflect.TypeFor[*storeb.T]()
	if pa.String() != pb.String() {
		t.Fatalf("precondition: expected colliding pointer String(), got %q vs %q", pa.String(), pb.String())
	}
	if typeIdentity(pa) == typeIdentity(pb) {
		t.Errorf("typeIdentity must distinguish *a.T from *b.T, both gave %q", typeIdentity(pa))
	}
	if got := typeIdentity(pa); got != "*github.com/sollniss/dokime/internal/collidetest/a/store.T" {
		t.Errorf("typeIdentity(*a.T) = %q", got)
	}

	// A type that the Go language defines has no package path.
	if got := typeIdentity(reflect.TypeFor[int]()); got != "int" {
		t.Errorf("typeIdentity(int) = %q, want %q", got, "int")
	}
}

// linkChild is the child type of the links in
// TestLinkEdgesOf_IsStableForParentsWithSameName.
type linkChild struct{}

func TestLinkEdgesOf_IsStableForParentsWithSameName(t *testing.T) {
	ta := reflect.TypeFor[storea.T]()
	tb := reflect.TypeFor[storeb.T]()
	child := reflect.TypeFor[linkChild]()
	links := map[linkKey]registeredLink{
		{child: child, parent: ta}: {required: true},
		{child: child, parent: tb}: {required: true},
	}

	// The order is complete, so the order of the map does not change the
	// result.
	first := linkEdgesOf(links, child)[0].parent
	for range 200 {
		if got := linkEdgesOf(links, child)[0].parent; got != first {
			t.Fatalf("link edge order is not deterministic: first parent was %s, now %s",
				typeIdentity(first), typeIdentity(got))
		}
	}
}

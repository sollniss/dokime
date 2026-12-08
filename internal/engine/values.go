package engine

import (
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
)

// Values holds the values of protocol packages for a session tree or for 1
// session. The type of a value is its key. Reads take no lock: the list is
// copy-on-write, and a protocol package stores few values, so a linear scan
// is fast. The zero value is ready to use.
type Values struct {
	mu   sync.Mutex
	list atomic.Pointer[[]entry]
}

type entry struct {
	key reflect.Type
	v   any
}

// Lookup returns the value with the key.
func (vs *Values) Lookup(key reflect.Type) (any, bool) {
	if l := vs.list.Load(); l != nil {
		for _, e := range *l {
			if e.key == key {
				return e.v, true
			}
		}
	}
	return nil, false
}

// Store returns the value with the key. If there is no such value, Store
// stores the result of init. init runs with the lock, so it must not read or
// store values of the same Values.
func (vs *Values) Store(key reflect.Type, init func() any) any {
	vs.mu.Lock()
	defer vs.mu.Unlock()
	if v, ok := vs.Lookup(key); ok {
		return v
	}
	v := init()
	var cur []entry
	if l := vs.list.Load(); l != nil {
		cur = *l
	}
	next := append(slices.Clip(cur), entry{key: key, v: v})
	vs.list.Store(&next)
	return v
}

// Range calls fn for each value, in the order of the first Store of each
// key.
func (vs *Values) Range(fn func(v any)) {
	l := vs.list.Load()
	if l == nil {
		return
	}
	for _, e := range *l {
		fn(e.v)
	}
}

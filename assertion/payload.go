package assertion

import (
	"fmt"
	"reflect"
	"sync"
)

// Payload is the data that a message holds, with the test handle. Each
// protocol has its own value type that holds a Payload.
//
// Do not copy a Payload, because it holds the values of [Payload.Cached].
type Payload struct {
	// T is a test handle that also works in a worker.
	T TestingT
	// Body is the buffered body. Do not change the slice, because the failure
	// output reads from the same underlying array.
	Body []byte
	// Partial is true if Body is not complete.
	Partial bool

	// cache holds a *cachedValue for each key.
	cache sync.Map
}

// Cached returns the value that the content holds for the key. The first call
// for a key calls build and keeps its results. Each later call returns the
// same value and error. Use your own unexported key type, as for a context
// key. If 2 calls give the same key with different types T, Cached panics.
//
// Cached is safe for the workers of
// [github.com/sollniss/dokime.SessionBase.Concurrent], and all callers get the
// same value, so do not change it. Cached keeps nothing if the body is
// partial, or if build panics or stops its goroutine.
func (r *Payload) Cached[T any](key any, build func() (T, error)) (T, error) {
	if r.Partial {
		return build()
	}
	// Load before LoadOrStore, so a call for a known key does not create a
	// new cachedValue.
	e, ok := r.cache.Load(key)
	if !ok {
		e, _ = r.cache.LoadOrStore(key, &cachedValue{})
	}
	c := e.(*cachedValue) //nolint:errcheck // The map holds only *cachedValue values.
	val, err := c.get(func() (any, error) { return build() })
	v, ok := val.(T)
	if !ok && val != nil {
		panic(fmt.Sprintf(
			"dokime: Payload.Cached: the key %#v holds a %T, but this call asks for a %s",
			key, val, reflect.TypeFor[T](),
		))
	}
	return v, err
}

// PayloadCheck is an assertion on a [Payload]. It returns an error if the
// payload is incorrect. The Check method of the value type of each protocol
// takes it. So an extension package gives its assertions on a body as
// PayloadCheck values. These assertions work with every protocol.
type PayloadCheck = func(p *Payload) error

// cachedValue is a cached value of a content. The mutex guards the other
// fields.
type cachedValue struct {
	mu sync.Mutex
	// done is true after a build function returned. If the build function
	// panics or stops its goroutine, for example with t.FailNow, done stays
	// false, so the next call builds the value again.
	done bool
	val  any
	err  error
}

// get returns the cached value. If no build function returned yet, get calls
// build and keeps its results.
func (c *cachedValue) get(build func() (any, error)) (any, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.done {
		v, err := build()
		c.val, c.err, c.done = v, err, true
	}
	return c.val, c.err
}

package assertion_test

import (
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sollniss/dokime/assertion"
)

type cacheKeyA struct{}

type cacheKeyB struct{ name string }

func TestPayload_CachedBuildsOncePerKey(t *testing.T) {
	p := &assertion.Payload{T: t, Body: []byte("body")}
	builds := 0
	build := func() (*string, error) {
		builds++
		s := string(p.Body)
		return &s, nil
	}
	first, err := p.Cached(cacheKeyA{}, build)
	if err != nil || *first != "body" {
		t.Fatalf("first call: %v, %v", first, err)
	}
	second, _ := p.Cached(cacheKeyA{}, build)
	if second != first || builds != 1 {
		t.Errorf("second call made a new value: builds = %d", builds)
	}

	// Each key has its own value. A key can hold data.
	for _, name := range []string{"x", "y", "x"} {
		got, _ := p.Cached(cacheKeyB{name}, func() (string, error) { return "value-" + name, nil })
		if got != "value-"+name {
			t.Errorf("key %q: got %q", name, got)
		}
	}

	// A different payload has its own values.
	other := &assertion.Payload{T: t, Body: []byte("other")}
	if v, _ := other.Cached(cacheKeyA{}, func() (*string, error) { return new(string), nil }); v == first {
		t.Error("a different payload returned the value of the first payload")
	}
}

func TestPayload_CachedKeepsError(t *testing.T) {
	p := &assertion.Payload{T: t}
	builds := 0
	want := errors.New("boom")
	for range 2 {
		v, err := p.Cached(cacheKeyA{}, func() (int, error) {
			builds++
			return 0, want
		})
		if v != 0 || !errors.Is(err, want) {
			t.Errorf("got %v, %v", v, err)
		}
	}
	if builds != 1 {
		t.Errorf("builds = %d, want 1", builds)
	}
}

func TestPayload_CachedBuildsOnceForConcurrentCallers(t *testing.T) {
	p := &assertion.Payload{T: t}
	var builds atomic.Int32
	var wg sync.WaitGroup
	values := make([]*int, 32)
	for i := range values {
		wg.Go(func() {
			values[i], _ = p.Cached(cacheKeyA{}, func() (*int, error) {
				builds.Add(1)
				return new(int), nil
			})
		})
	}
	wg.Wait()
	if builds.Load() != 1 {
		t.Errorf("builds = %d, want 1", builds.Load())
	}
	for _, v := range values {
		if v != values[0] {
			t.Error("2 goroutines got different values")
		}
	}
}

func TestPayload_CachedPanicsOnDifferentType(t *testing.T) {
	p := &assertion.Payload{T: t}
	_, _ = p.Cached(cacheKeyA{}, func() (int, error) { return 1, nil })
	defer func() {
		msg, _ := recover().(string)
		if !strings.Contains(msg, "holds a int, but this call asks for a string") {
			t.Errorf("panic message: %q", msg)
		}
	}()
	_, _ = p.Cached(cacheKeyA{}, func() (string, error) { return "", nil })
	t.Error("Cached did not panic")
}

func TestPayload_CachedRebuildsAfterPanic(t *testing.T) {
	// If a build function panics, Cached keeps nothing. The next call for the key
	// calls its build function and returns its results.
	var p assertion.Payload
	type key struct{}
	func() {
		defer func() { _ = recover() }()
		_, _ = p.Cached[int](key{}, func() (int, error) { panic("decode failed") })
	}()
	errSecond := errors.New("second build")
	v, err := p.Cached[int](key{}, func() (int, error) { return 42, errSecond })
	if v != 42 || !errors.Is(err, errSecond) {
		t.Errorf("Cached = (%d, %v) after a panicking build, want (42, %v) of the second build",
			v, err, errSecond)
	}
}

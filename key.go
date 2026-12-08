// This file contains the typed values of a session: [Key] and its options.

package dokime

import (
	"fmt"
	"sync"

	"github.com/sollniss/dokime/internal/engine"
)

// NewKey creates a key for a value of type T in each session. Use a key to
// give each test its own value without a shared variable.
//
// The key is the identity of the value, so create it once:
//
//	var account = dokime.NewKey[Account](nil)
//
// A BeforeEach hook creates the account of each test and sets it:
//
//	account.Set(s, s.Fixture[Account]())
//
// The test body gets the account of its test:
//
//	id := account.Get(s).ID
//	s.App.GET("/accounts/" + id).Expect()
//
// [Key.Get] creates the value with init on its first use. It gives init the
// session that holds the value. Use init for a value that each test creates
// the same way. If init is nil, the value is the zero value of T until
// [Key.Set] sets it.
//
// Without options, a sub-session of [SessionBase.Run] uses the value of its
// parent session. [WithValuePerSession] and [WithForkPerSubSession] change how
// a sub-session gets the value. A [SessionBase.Concurrent] worker always uses the value of its
// session. Wrong options panic.
func NewKey[T any](init func(s Session) T, opts ...KeyOption) *Key[T] {
	var cfg keyConfig
	for _, opt := range opts {
		opt.applyKey(&cfg)
	}
	k := &Key[T]{init: init, mode: cfg.mode}
	if cfg.mode == keyFork {
		fork, ok := cfg.fork.(func(s Session, parent T) T)
		if !ok {
			panic(fmt.Sprintf("dokime: NewKey: the function of WithForkPerSubSession has the type %T, want %T",
				cfg.fork, k.fork))
		}
		if fork == nil {
			panic("dokime: NewKey: the function of WithForkPerSubSession must not be nil")
		}
		k.fork = fork
	}
	return k
}

// WithValuePerSession gives each session its own value of a [Key]: each
// session calls the init function of the key itself. A sub-session does not
// see the value of its parent session.
func WithValuePerSession() KeyOption {
	return keyOption(func(c *keyConfig) { c.setMode(keyPerSession, "WithValuePerSession") })
}

// WithForkPerSubSession gives each sub-session a copy of the value of its
// parent session. On the first [Key.Get] in a sub-session, fork receives the
// sub-session and the value of the parent session. Then fork returns the value
// of the sub-session. Later changes of the parent value do not reach the copy.
// The session of the top-level test calls the init function of the key.
func WithForkPerSubSession[T any](fork func(s Session, parent T) T) KeyOption {
	return keyOption(func(c *keyConfig) {
		c.setMode(keyFork, "WithForkPerSubSession")
		c.fork = fork
	})
}

// KeyOption changes how the sub-sessions get the value of a [Key]. Only the
// options of this package implement it.
type KeyOption interface {
	applyKey(c *keyConfig)
}

// The options of type [KeyOption].
func _() {
	_ = []KeyOption{
		WithValuePerSession(),
		WithForkPerSubSession[any](nil),
	}
}

type keyOption func(*keyConfig)

func (o keyOption) applyKey(c *keyConfig) { o(c) }

// keyMode is how a sub-session gets the value of a key.
type keyMode int

const (
	keyInherit keyMode = iota
	keyPerSession
	keyFork
)

type keyConfig struct {
	mode   keyMode
	option string
	// fork is the function of WithForkPerSubSession. It receives a session
	// and the value of the parent session and returns a value of type T.
	fork any
}

func (c *keyConfig) setMode(mode keyMode, option string) {
	if c.option != "" {
		panic(fmt.Sprintf("dokime: NewKey: %s and %s: give only 1 of the 2 options", c.option, option))
	}
	c.mode, c.option = mode, option
}

// Key is the identity of a typed value in each session. [NewKey] creates it
// and shows an example. Hooks, helpers, and tests share values through keys.
// A Key is safe for concurrent use.
type Key[T any] struct {
	init func(s Session) T
	mode keyMode
	fork func(s Session, parent T) T
}

// Get returns the value of the key in the session s. On its first use, Get
// creates the value as [NewKey] describes.
func (k *Key[T]) Get(s Session) T {
	v, _ := k.entry(keysOf(s, "Get")).get().(T) // nil gives the zero value of T.
	return v
}

// Set sets the value of the key in the session s. Without options of
// [NewKey], the sub-sessions of s that do not set a value of their own see
// the value. The parent session and the sibling sessions of s do not see it.
func (k *Key[T]) Set(s Session, v T) {
	keysOf(s, "Set").set(k, v)
}

// entry returns the entry of the value of k in the store ks.
func (k *Key[T]) entry(ks *keyStore) *keyEntry {
	if e := ks.lookup(k); e != nil {
		return e
	}
	switch {
	case k.mode == keyPerSession || ks.parent == nil:
		return ks.create(k, func() any { return k.initFor(ks) })
	case k.mode == keyFork:
		parent := ks.parent
		return ks.create(k, func() any {
			pv, _ := k.entry(parent).get().(T)
			return k.fork(sessionOf(ks.core), pv)
		})
	default:
		for p := ks.parent; p != nil; p = p.parent {
			if e := p.lookup(k); e != nil {
				return e
			}
		}
		root := ks.root()
		return root.create(k, func() any { return k.initFor(root) })
	}
}

// initFor creates the value of k for the session of ks.
func (k *Key[T]) initFor(ks *keyStore) any {
	if k.init == nil {
		var zero T
		return zero
	}
	return k.init(sessionOf(ks.core))
}

// keysOf returns the key store of the session s. A worker shares the store of
// its session.
func keysOf(s Session, method string) *keyStore {
	c := CoreOf(s)
	if c == nil || c.keys == nil {
		panic("dokime: Key." + method + ": the session has no values; give a session of an environment")
	}
	return c.keys
}

// sessionOf returns the session that the test body of core receives, or core
// before the factory returned it.
func sessionOf(core *Core) Session {
	if s, ok := engine.Typed(&core.coreState).(Session); ok {
		return s
	}
	return core
}

// keyStore holds the values of the keys of 1 session. [keyStore.parent] is the
// store of the parent session, or nil for a top-level test.
type keyStore struct {
	core   *Core
	parent *keyStore

	mu sync.Mutex
	m  map[any]*keyEntry
}

func (ks *keyStore) root() *keyStore {
	for ks.parent != nil {
		ks = ks.parent
	}
	return ks
}

func (ks *keyStore) lookup(k any) *keyEntry {
	ks.mu.Lock()
	defer ks.mu.Unlock()
	return ks.m[k]
}

// create returns the entry of k. If the store has no entry, create adds an
// entry that calls init on its first use.
func (ks *keyStore) create(k any, init func() any) *keyEntry {
	ks.mu.Lock()
	defer ks.mu.Unlock()
	if e := ks.m[k]; e != nil {
		return e
	}
	e := &keyEntry{init: init}
	if ks.m == nil {
		ks.m = make(map[any]*keyEntry)
	}
	ks.m[k] = e
	return e
}

func (ks *keyStore) set(k, v any) {
	e := &keyEntry{v: v}
	e.once.Do(func() {})
	ks.mu.Lock()
	defer ks.mu.Unlock()
	if ks.m == nil {
		ks.m = make(map[any]*keyEntry)
	}
	ks.m[k] = e
}

// keyEntry is 1 value. The entry calls the init function once, outside the
// lock of the store, so the init function can use other keys.
type keyEntry struct {
	once sync.Once
	init func() any
	v    any
}

func (e *keyEntry) get() any {
	e.once.Do(func() {
		e.v = e.init()
		e.init = nil
	})
	return e.v
}

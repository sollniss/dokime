package dokime

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sollniss/dokime/internal/engine"
)

// Store returns the store of type V as a [StoreHandle]. The name is only for
// a choice between 2 or more stores of type V. Without a name, Store returns
// the store without a [WithName] option, or else the only store of type V.
//
// If no store of type V has the name, Store panics. Without a name, Store
// also panics if 2 or more stores of type V have a name and none is without a
// name.
func (api sessionAPI) Store[V any](name ...string) StoreHandle[V] {
	s := api.c
	n := ""
	if len(name) > 0 {
		n = name[0]
	}
	key, registered := resolveStore[V](s, n)
	store, ok := registered.ref.(V)
	if !ok {
		panic(fmt.Sprintf(
			"dokime: Store: type mismatch: expected=%s got=%T",
			reflect.TypeFor[V](), registered.ref),
		)
	}
	// The handle keeps the name of the store that matched, because its
	// methods find the store again by the name.
	return StoreHandle[V]{s: s, name: key.name, Ref: store}
}

// StoreHandle is a typed handle to a registered store. [Core.Store]
// returns it. Use Ref to read the store, or to write data that does not come
// from a fixture. A handle does not select the store of a fixture.
type StoreHandle[S any] struct {
	s    *Core
	name string
	// Ref is the store value for the current test. Do not set Ref to another
	// value, because the environment and the isolation keep the old value.
	Ref S
}

// Calls returns the statements of this store that match the pattern. A
// sub-session sees only its own statements. For the pattern syntax, see
// [StoreCallSet]. The set has the statements of the application and of the
// test, but not the statements of fixtures. For only the statements of 1
// request, use [StoreHandle.SpanCalls]. If the store does not record
// statements, or if the pattern is invalid, Calls panics.
func (h StoreHandle[S]) Calls(pattern string) *StoreCallSet {
	h.s.t.Helper()
	key, label := h.tappedStore("Calls")
	m, err := parseStorePattern(key, pattern)
	if err != nil {
		panic(err.Error())
	}
	return h.calls(key, label, m)
}

// CallsMatching returns the statements of this store that m selects, as
// [StoreHandle.Calls] does for a pattern. m receives each statement as a
// [Call] whose exchange is a *[StoreCall], so it can select statements by
// their arguments or by their transaction. Read the exchange with
// [ExchangeOf]. If the store does not record statements, CallsMatching
// panics.
func (h StoreHandle[S]) CallsMatching(m CallMatcher) *StoreCallSet {
	h.s.t.Helper()
	key, label := h.tappedStore("CallsMatching")
	return h.calls(key, label, storeScope{key: key, m: m})
}

func (h StoreHandle[S]) calls(key storeKey, label string, m CallMatcher) *StoreCallSet {
	source := func() []*Call { return h.s.upstreams.callsSince(h.s.egressMark) }
	set := newCallSetOf(h.s, "Store("+label+")", label, m, source)
	set.store = key
	return newStoreCallSet(set)
}

// SpanCalls returns the statements of this store that match the pattern and
// that belong to the span. If the context of a statement comes from the
// context of the work of the span, the statement belongs to the span.
//
// If the store does not record statements, or if the pattern is invalid,
// SpanCalls panics.
func (h StoreHandle[S]) SpanCalls(sp SpanSource, pattern string) *StoreCallSet {
	h.s.t.Helper()
	key, _ := h.tappedStore("SpanCalls")
	m, err := parseStorePattern(key, pattern)
	if err != nil {
		panic(err.Error())
	}
	set := sp.CallsMatching(m)
	set.store = key
	return newStoreCallSet(set)
}

// SpanCallsMatching returns the statements of this store that match m and
// belong to the span, as [StoreHandle.SpanCalls] does for a pattern. For
// m, see [StoreHandle.CallsMatching]. If the store does not record
// statements, SpanCallsMatching panics.
func (h StoreHandle[S]) SpanCallsMatching(sp SpanSource, m CallMatcher) *StoreCallSet {
	h.s.t.Helper()
	key, _ := h.tappedStore("SpanCallsMatching")
	set := sp.CallsMatching(storeScope{key: key, m: m})
	set.store = key
	return newStoreCallSet(set)
}

// On adds a rule for the statements of this store that match the pattern. For
// the pattern syntax, see [StoreCallSet]. For the actions of a rule, see
// [StoreRule]. The rule ends with the test or the sub-session that added it.
// If the store does not record statements, or if the pattern is invalid, On
// panics.
func (h StoreHandle[S]) On(pattern string) *StoreRule {
	h.s.t.Helper()
	key, _ := h.tappedStore("On")
	m, err := parseStorePattern(key, pattern)
	if err != nil {
		panic(err.Error())
	}
	r := &StoreRule{store: key, m: m, owner: h.s.ID()}
	h.s.upstreams.addStoreRule(r)
	return r
}

// OnMatching adds a rule for the statements of this store that m selects, as
// [StoreHandle.On] does for a pattern. m receives the statement before it
// runs, so the exchange has no rows and no error yet. For m, see
// [StoreHandle.CallsMatching]. If the store does not record statements,
// OnMatching panics.
func (h StoreHandle[S]) OnMatching(m CallMatcher) *StoreRule {
	h.s.t.Helper()
	key, _ := h.tappedStore("OnMatching")
	r := &StoreRule{store: key, custom: m, owner: h.s.ID()}
	h.s.upstreams.addStoreRule(r)
	return r
}

// tappedStore returns the key and the label of the store of the handle. If the store does
// not record statements, tappedStore panics.
func (h StoreHandle[S]) tappedStore(method string) (storeKey, string) {
	key := storeKeyOf[S](h.name)
	label := storeLabel(key)
	if rs, ok := h.s.stores[key]; !ok || rs.tap == nil {
		panic(fmt.Sprintf(
			"dokime: Store[%s].%s: this store records no statements; "+
				"the stores of the packages sqlstore, x/pgxstore, and x/redisstore record statements",
			label, method,
		))
	}
	return key, label
}

var errNoTap = errors.New("the store does not record statements")

// WithStore registers a store with the environment. The store argument is the
// initial value. Without [WithOpen], all tests use it. Without [WithFork] or
// [WithSnapshotFork], a sub-session uses the store value of its parent session
// without isolation. Give 2 stores of the same type different names with
// [WithName].
func WithStore[S any](store S, opts ...StoreOption) EnvironmentOption {
	return EnvironmentOptionFunc(func(c *EnvironmentConfig) error {
		sc := NewStoreConfig[S]()
		for _, opt := range opts {
			if err := opt.ApplyStore(sc); err != nil {
				return err
			}
		}

		reg, err := newRegisteredStore(store, sc)
		if err != nil {
			return err
		}

		if _, ok := c.base.stores[reg.key]; ok {
			return fmt.Errorf(
				"dokime: WithStore: duplicate store registration: storeType=%s name=%s",
				reg.key.storeType, reg.key.name,
			)
		}
		if c.base.stores == nil {
			c.base.stores = make(map[storeKey]registeredStore)
		}
		c.base.stores[reg.key] = reg
		return nil
	})
}

// WithOpen registers a function that opens the store value of each top-level
// test from the store argument of [WithStore]. The functions of
// [StoreOpenContext.Cleanup] run when the test ends. If the open function
// returns an error, the test fails and stops. WithOpen gives no isolation to
// sub-sessions. For that, add [WithFork] or [WithSnapshotFork], or call
// [StoreOpenContext.SetFork].
func WithOpen[S any](fn func(t *testing.T, c *StoreOpenContext[S], store S) (newStore S, err error)) StoreOption {
	return StoreOptionFunc(func(sc *StoreConfig) error {
		tc, err := typedConfig[S](sc, "WithOpen")
		if err != nil {
			return err
		}
		if err = sc.claim(engine.SettingOpen, "WithOpen"); err != nil {
			return err
		}
		tc.openFn = fn
		return nil
	})
}

// WithFork registers a fork function for the isolation of sub-sessions. On
// each [SessionBase.Run] call, the function receives the store value of the
// parent session and returns the store value of the sub-session. The
// functions of [StoreForkContext.Rollback] run when the sub-session ends. If
// the fork function returns an error, the sub-test fails and stops.
//
// The application can keep the store value from the factory. Then the fork
// function must give isolation in that store value and return it. Such a
// fork works only for sequential sub-sessions: if a sub-session calls
// t.Parallel, the parent test fails. A fork that returns a new value on the
// state of the parent calls [StoreForkContext.IsolatesInPlace]. The store of
// package sqlstore does not accept WithFork.
func WithFork[S any](fn func(t *testing.T, c *StoreForkContext, store S) (childStore S, err error)) StoreOption {
	return withFork("WithFork", fn)
}

// WithSnapshotFork registers a fork for a store that can copy and restore its
// state. The snapshot function runs at the start of each sub-session. At the
// end of the sub-session, the restore function puts the snapshot back into the
// same store value. If either function returns an error, the sub-test fails.
// The sub-session uses the store value of its parent session, so the
// sub-sessions cannot call t.Parallel.
//
// The restore function runs after the fork, so it must not call [StoreForkContext.Rollback].
func WithSnapshotFork[S any](
	snapshot func(t *testing.T, c *StoreForkContext, store S) (snapshot S, err error),
	restore func(t *testing.T, c *StoreForkContext, current S, snapshot S) error,
) StoreOption {
	return withFork("WithSnapshotFork", func(t *testing.T, c *StoreForkContext, store S) (S, error) {
		snap, err := snapshot(t, c, store)
		if err != nil {
			return store, err
		}
		c.Rollback(func() error { return restore(t, c, store, snap) })
		return store, nil
	})
}

// StoreOption is an option of a store that [WithStore] registers. [WithName]
// works for every store. The other options of this package check the store
// type when [WithStore] applies them.
//
// A store has only 1 of each of these values:
//
//   - a name
//   - an open function
//   - a fork function
//   - a dialect
//   - a statement recorder
//
// If 2 options of a store set the same value, the function
// that creates the environment returns an error. An example is [WithFork]
// together with [WithSnapshotFork].
type StoreOption interface {
	ApplyStore(*StoreConfig) error
}

// The options of type [StoreOption].
func _() {
	_ = []StoreOption{
		WithName(""),
		WithOpen[any](nil),
		WithFork[any](nil),
		WithSnapshotFork[any](nil, nil),
		WithFixture[any, any](nil),
		WithWriter[any, any](nil),
		WithUpdate[any, any](nil),
		WithDialect(StoreDialect{}),
		WithStatementRecorder[any](StoreDialect{}, nil),
	}
}

// StoreOptionFunc is a function that implements [StoreOption].
type StoreOptionFunc func(*StoreConfig) error

// ApplyStore calls the function with the configuration.
func (fn StoreOptionFunc) ApplyStore(cfg *StoreConfig) error {
	return fn(cfg)
}

// StoreConfig is the value that [StoreOption.ApplyStore] receives. Other
// packages can change a StoreConfig only with the options of this package.
//
// StoreConfig has no type parameter. An option that depends on the store type
// checks the type when [WithStore] applies the option. If the type is wrong, the
// function that creates the environment returns an error.
type StoreConfig struct {
	// storeSettingsState holds the option that set each setting of the
	// store. Package ext reads it with engine.StoreSettingsOf.
	storeSettingsState

	storeType reflect.Type
	cfg       storeConfig
	typed     any // *typedStoreConfig[S], where S is storeType.
}

// NewStoreConfig creates an empty configuration of a store of type S. A store
// adapter in another package applies its options to the configuration. Then
// the adapter reads the configuration to find the options that it does not
// support, and the name of the store. The adapter gives the options to
// [WithStore] as it received them. Usually an adapter uses
// [github.com/sollniss/dokime/ext.SplitStoreOptions] for this work.
func NewStoreConfig[S any]() *StoreConfig {
	return &StoreConfig{storeType: reflect.TypeFor[S](), typed: &typedStoreConfig[S]{}}
}

// Dialect returns the dialect of the [WithDialect] option. All fields of d
// are non-nil. For a nil field of the dialect of the option, d holds a
// function with the default behavior. If the configuration has no WithDialect
// option, ok is false.
func (c *StoreConfig) Dialect() (d StoreDialect, ok bool) {
	if c.cfg.dialect == nil {
		return StoreDialect{}, false
	}
	return *c.cfg.dialect, true
}

// Name returns the name of the [WithName] option, or "".
func (c *StoreConfig) Name() string {
	return c.cfg.name
}

type storeKey struct {
	storeType reflect.Type
	name      string
}

func storeKeyOf[S any](name string) storeKey {
	return storeKey{storeType: reflect.TypeFor[S](), name: name}
}

// resolveStore returns the store of type S with the name, and its key. Without
// a name, resolveStore returns the store without a name, or else the only
// store of type S. If no store matches, or if 2 or more stores of type S have
// a name and the name is empty, resolveStore panics.
func resolveStore[S any](s *Core, name string) (storeKey, registeredStore) {
	key := storeKeyOf[S](name)
	if store, ok := s.stores[key]; ok {
		return key, store
	}
	if name == "" {
		var only storeKey
		n := 0
		for k := range s.stores {
			if k.storeType == key.storeType {
				only = k
				n++
			}
		}
		if n == 1 {
			return only, s.stores[only]
		}
		if n > 1 {
			panic(fmt.Sprintf("dokime: Store: %d stores have the type %s, so give the name; registered: %s",
				n, key.storeType, registeredStores(s)))
		}
	}
	panic(fmt.Sprintf("dokime: Store: no store %s; registered: %s", describeStoreKey(key), registeredStores(s)))
}

// describeStoreKey returns the type of a store, for example "*sql.DB". If the
// store has a name, the result also has the word name and the quoted name, in
// parentheses after the type.
func describeStoreKey(key storeKey) string {
	if key.name == "" {
		return key.storeType.String()
	}
	return fmt.Sprintf("%s (name %q)", key.storeType, key.name)
}

// registeredStores returns the stores of the session for a failure message,
// or "none".
func registeredStores(s *Core) string {
	if len(s.stores) == 0 {
		return "none"
	}
	out := make([]string, 0, len(s.stores))
	for key := range s.stores {
		out = append(out, describeStoreKey(key))
	}
	slices.Sort(out)
	return strings.Join(out, ", ")
}

// storeLabel returns the name of a store in patterns and failure messages:
// the name from [WithName], or the store type.
func storeLabel(key storeKey) string {
	if key.name != "" {
		return key.name
	}
	return key.storeType.String()
}

// storeConfig holds the options of a WithStore call that do not depend on the
// store type.
type storeConfig struct {
	name     string
	fixtures []registeredFixture
	updates  []registeredUpdate
	writers  []registeredWriter

	// dialect is the dialect of [WithDialect], with the defaults of
	// [StoreDialect.withDefaults], so every field is non-nil.
	dialect *StoreDialect
	tap     *storeTapConfig
}

// claim records that the option sets the setting. A second option for the
// same setting does not replace the first value: claim returns an error that
// names the 2 options.
func (c *StoreConfig) claim(setting engine.StoreSetting, option string) error {
	prev, ok := engine.ClaimStoreSetting(&c.storeSettingsState, setting, option)
	switch {
	case ok:
		return nil
	case prev == option:
		return fmt.Errorf("dokime: %s: the store has 2 %s options; give only 1", option, option)
	default:
		return fmt.Errorf(
			"dokime: %s: %s already sets the %s of the store; give only 1 of the 2 options",
			option, prev, setting,
		)
	}
}

// typedStoreConfig holds the options of a WithStore call that depend on the
// store type S.
type typedStoreConfig[S any] struct {
	openFn typedOpenFunc[S]
	forkFn typedForkFunc[S]
}

// typedConfig returns the typed part of the configuration. If the store does
// not have type S, typedConfig returns an error that names the option.
func typedConfig[S any](sc *StoreConfig, option string) (*typedStoreConfig[S], error) {
	tc, ok := sc.typed.(*typedStoreConfig[S])
	if !ok {
		return nil, fmt.Errorf(
			"dokime: %s: the option is for a store of type %s, but the store has type %s",
			option, reflect.TypeFor[S](), sc.storeType,
		)
	}
	return tc, nil
}

// withFork is [WithFork] with the option name for the error messages.
func withFork[S any](option string, fn typedForkFunc[S]) StoreOption {
	return StoreOptionFunc(func(sc *StoreConfig) error {
		tc, err := typedConfig[S](sc, option)
		if err != nil {
			return err
		}
		if err = sc.claim(engine.SettingFork, option); err != nil {
			return err
		}
		tc.forkFn = fn
		return nil
	})
}

type registeredStore struct {
	key storeKey
	ref any
	// openFn is nil if all tests use the shared store value.
	openFn   storeOpenFunc
	forkFn   storeForkFunc
	fixtures map[reflect.Type]registeredFixture
	// writers holds the functions that this store runs for an entity that
	// another store creates.
	writers map[reflect.Type]registeredWriter
	// tap is nil if the store records no statements.
	tap *storeTapConfig
}

func newRegisteredStore[S any](store S, sc *StoreConfig) (registeredStore, error) {
	tc, err := typedConfig[S](sc, "WithStore")
	if err != nil {
		return registeredStore{}, err
	}
	cfg := sc.cfg
	key := storeKey{
		storeType: reflect.TypeFor[S](),
		name:      cfg.name,
	}

	fixtures, err := buildFixtures(key, cfg.fixtures, cfg.updates)
	if err != nil {
		return registeredStore{}, err
	}
	writers, err := buildWriters(key, fixtures, cfg.writers)
	if err != nil {
		return registeredStore{}, err
	}

	reg := registeredStore{
		key:      key,
		ref:      store,
		fixtures: fixtures,
		writers:  writers,
	}
	if tc.openFn != nil {
		reg.openFn = typeEraseOpenFn(tc.openFn)
	}
	switch {
	case cfg.tap != nil:
		tap := *cfg.tap
		tap.dialect = cfg.dialect
		reg.tap = &tap
	case cfg.dialect != nil:
		return registeredStore{}, fmt.Errorf(
			"dokime: WithDialect: storeType=%s name=%s: %w", key.storeType, key.name, errNoTap,
		)
	}
	if tc.forkFn != nil {
		reg.forkFn = typeEraseForkFn(tc.forkFn)
	}
	return reg, nil
}

type storeOpenFunc func(t *testing.T, name string, ref any, bubble bool) (newRef any, forkFn storeForkFunc, err error)

// storeForkFunc returns the store value of the sub-session. inPlace is true
// if the fork called [StoreForkContext.IsolatesInPlace].
type storeForkFunc func(t *testing.T, ctx context.Context, name string, ref any) (newRef any, inPlace bool, err error)

// typedOpenFunc is an alias for the same reason as typedForkFunc.
type typedOpenFunc[S any] = func(t *testing.T, c *StoreOpenContext[S], ref S) (S, error)

// typedForkFunc is an alias, not a defined type, so a function literal with
// this signature has exactly this type.
type typedForkFunc[S any] = func(t *testing.T, c *StoreForkContext, ref S) (S, error)

func typeEraseOpenFn[S any](fn typedOpenFunc[S]) storeOpenFunc {
	return func(t *testing.T, name string, ref any, bubble bool) (any, storeForkFunc, error) {
		// If S is an interface type and the store argument of WithStore is nil,
		// ref is a nil any value. A type assertion with 1 result panics on a nil
		// any value.
		typedRef, _ := ref.(S)
		c := &StoreOpenContext[S]{t: t, name: name, bubble: bubble}
		newRef, err := fn(t, c, typedRef)
		c.done.Store(true)
		if c.fork == nil {
			return newRef, nil, err
		}
		return newRef, typeEraseForkFn(c.fork), err
	}
}

func typeEraseForkFn[S any](fn typedForkFunc[S]) storeForkFunc {
	return func(t *testing.T, ctx context.Context, name string, ref any) (any, bool, error) {
		typedRef, _ := ref.(S) // The form with 2 results is for a nil ref, see typeEraseOpenFn.
		c := &StoreForkContext{t: t, ctx: ctx, name: name, label: storeLabel(storeKeyOf[S](name))}
		child, err := fn(t, c, typedRef)
		c.done.Store(true)
		inPlace := c.inPlace.Load()
		// A nil fork means that the child session keeps the store value of the
		// parent session. The sub-session code cannot recognize a typed nil as nil.
		if isNilRef(child) {
			return nil, inPlace, err
		}
		return child, inPlace, err
	}
}

// isNilRef reports whether v is nil or a nil value of a kind that can be nil.
func isNilRef(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() { //nolint:exhaustive // A value of a different kind cannot be nil.
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Chan, reflect.Func,
		reflect.Interface, reflect.UnsafePointer:
		return rv.IsNil()
	default:
		return false
	}
}

package dokime

import (
	"cmp"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/sollniss/dokime/internal/engine"
)

// EnvironmentOf holds the configuration that [EnvironmentOf.Run] needs. S is
// the session type that the test bodies receive. For an HTTP server, use
// [github.com/sollniss/dokime/httpenv.New]. For a custom session
// type, use [NewCustomEnvironment]. All tests can share 1 environment.
type EnvironmentOf[S any] struct {
	environmentBase

	sessionFactory func(t *testing.T, s *Core) S
	hooks          envHooks[S]
	// opts are the options of the environment. [EnvironmentOf.With] applies
	// them again with its own options to create the new environment.
	opts []EnvironmentOption
	// rebuild creates an environment with the same factory and the options.
	rebuild func(opts []EnvironmentOption) (*EnvironmentOf[S], error)
}

// NewCustomEnvironment creates an [EnvironmentOf] with the custom session type
// S, a pointer to a struct that embeds [SessionBase]. The factory receives the
// test and a [FactoryContext] with open stores. It returns the session that
// the test bodies receive.
//
// Each sub-session and each [SessionBase.Concurrent] worker gets a shallow
// copy of the session. The environment binds these values of the copy to the
// child session:
//
//   - the [SessionBase]
//   - the apps
//   - the [Self] helpers
//   - each [github.com/sollniss/dokime/ext.SessionRef]
//
// Then it runs each [Binder] hook. The copy keeps the other fields unchanged.
//
// NewCustomEnvironment returns an error for an app or a helper behind a
// pointer or in a collection. The environment cannot bind such a field to each
// copy. It also returns an error for a field of type *Core or [Session]. To
// hold the session, use an ext.SessionRef or the option [WithRebind].
func NewCustomEnvironment[S SessionPointer[T], T any](
	factory func(t *testing.T, c *FactoryContext) S,
	opts ...EnvironmentOption,
) (*EnvironmentOf[S], error) {
	cfg := &EnvironmentConfig{}
	for _, opt := range opts {
		if err := opt.Apply(cfg); err != nil {
			return nil, err
		}
	}

	// A new session for each sub-session needs no bind of the fields of a copy.
	shape, shapeErr := inspectSessionShape[S](cfg.rebind != nil || cfg.factoryPerSubSession)
	if shapeErr != nil {
		return nil, shapeErr
	}
	hooks, err := buildHooks[S](cfg.hooks)
	if err != nil {
		return nil, err
	}
	hooks.helpers = shape.hooks

	var fresh func(t *testing.T, child *Core) S
	if cfg.factoryPerSubSession {
		fresh = func(t *testing.T, child *Core) S { return factory(t, child.factoryContext()) }
	}
	rebind, err := buildRebind[S](cfg.rebind, shape, fresh)
	if err != nil {
		return nil, err
	}
	if err = engine.ResolveFaults(&cfg.configState); err != nil {
		return nil, err
	}
	if err = validateParts(cfg, reflect.TypeFor[S]()); err != nil {
		return nil, err
	}

	// The session factory binds each session before any other code receives it.
	sessionFactory := func(t *testing.T, s *Core) S {
		sess := factory(t, s.factoryContext())
		shape.tie(t, sess, s)
		setMakeChild(s, sess, rebind)
		return sess
	}
	if err = validateLinks(&cfg.base); err != nil {
		return nil, err
	}
	cfg.base.envValues = engine.ConfigValues(&cfg.configState)
	cfg.base.parts = engine.Parts(&cfg.configState)
	cfg.base.registry = engine.ConfigUpstreams(&cfg.configState)
	env := newEnvironmentFromBase(cfg.base, sessionFactory)
	env.hooks = hooks
	env.opts = opts
	env.rebuild = func(opts []EnvironmentOption) (*EnvironmentOf[S], error) {
		return NewCustomEnvironment(factory, opts...)
	}
	return env, nil
}

func newEnvironmentFromBase[S any](
	base environmentBase,
	sessionFactory func(t *testing.T, s *Core) S,
) *EnvironmentOf[S] {
	base.storeOrder = computeStoreOrder(base.stores)
	base.linkEdges = indexLinkEdges(base.links)
	return &EnvironmentOf[S]{
		environmentBase: base,
		sessionFactory:  sessionFactory,
	}
}

// Run runs a test. Run opens the stores and creates a new session with the
// factory. Then it calls fn with the session between the BeforeEach hooks and
// the AfterEach hooks. If fn calls t.FailNow or panics, the AfterEach hooks
// also run.
//
// If fn starts a parallel sub-session, the session stays open until a cleanup
// of t. Then a second call of Run with the same t fails the test and stops it.
// In such a test, call each Run in its own t.Run. If the test runner did not
// create the [testing.T], Run panics.
func (e *EnvironmentOf[S]) Run(t *testing.T, fn func(s S)) {
	t.Helper()
	rejectOpenSession(t)
	e.seedCrypto(t)
	// The tracker starts after the seed, so its cleanup runs before the
	// cleanup of the seed.
	e.run(t, false, engine.StartConnTracker(t), fn)
}

// RunInBubble runs a test as [EnvironmentOf.Run] does, but inside a
// [testing/synctest] bubble. The test controls time with [Core.Advance]. Go
// does not allow t.Run inside a bubble, so [SessionBase.Run] panics there. For
// parallel work inside a bubble, use [SessionBase.Concurrent].
func (e *EnvironmentOf[S]) RunInBubble(t *testing.T, fn func(s S)) {
	t.Helper()
	// Seed crypto/rand outside the bubble, so the cleanup of the seed runs
	// after the bubble ends. The tracker starts inside the bubble, so its
	// cleanup runs on the fake clock.
	rejectOpenSession(t)
	e.seedCrypto(t)
	synctest.Test(t, func(t *testing.T) {
		e.run(t, true, engine.StartConnTracker(t), fn)
	})
}

// With creates a new environment with the factory and the options of e, and
// with more options. The hooks of [WithBeforeEach] and [WithAfterEach] are
// options, so the new environment runs the hooks of e first. The options of
// With come after the options of e. So an option that replaces an earlier
// value, for example [WithEnvValue], changes the value for the new
// environment:
//
//	type limits struct{ perMinute int }
//
//	strict, err := env.With(dokime.WithEnvValue(limits{perMinute: 1}))
//
// The factory reads the value with [EnvValue]. With applies the options of e
// again, so the 2 environments share only the values that the options hold,
// for example the *[database/sql.DB] of sqlstore.WithDB. An option of With
// cannot register a store of e again. Then With returns an error.
func (e *EnvironmentOf[S]) With(opts ...EnvironmentOption) (*EnvironmentOf[S], error) {
	if e.rebuild == nil {
		return nil, errors.New("dokime: With: the environment was not created by NewCustomEnvironment")
	}
	return e.rebuild(append(slices.Clip(e.opts), opts...))
}

func (e *EnvironmentOf[S]) run(t *testing.T, bubble bool, dialed *engine.ConnTracker, fn func(s S)) {
	t.Helper()
	// The gate comes before the cleanups of the session, so it closes after
	// them. See [testGate].
	gate := newTestGate(t, nil)
	tree := &sessionTree{dialed: dialed}
	stores := openStores(t, bubble, e.stores, e.storeOrder)
	upstreams := newUpstreamState(e.upstreams, e.registry)
	upstreams.observers = e.observers
	s := newCore(t, stores, e.storeOrder, e.links, sessionConfig{
		bubble:              bubble,
		sessionType:         reflect.TypeFor[S](),
		deterministicCrypto: e.deterministicCrypto,
		upstreams:           upstreams,
		envValues:           e.envValues,
		linkEdges:           e.linkEdges,
		tree:                tree,
		gate:                gate,
		parts:               e.parts,
		observers:           e.observers,
	})
	// after runs the AfterEach hooks after the body and all sub-sessions, also
	// the parallel sub-sessions. See Core.endSession.
	var after func()
	defer func() { s.endSessionAfterBody(recover(), after) }()
	s.subSessionHooks = e.hooks.subSession
	attachStoreTaps(s)
	if len(e.logOutputs) > 0 {
		installLogOutputs(t, s, e.logOutputs)
	}
	startParts(s)
	s.globals = e.globals
	sess := e.sessionFactory(t, s)
	// If a BeforeEach hook or the body fails, the AfterEach hooks also run.
	after = func() {
		defer s.observeEnd(sess)
		e.hooks.runAfter(s.t, sess)
	}
	s.observeStart(sess)
	installGlobals(t, any(sess), s.globals)
	e.hooks.runBefore(sess)
	fn(sess)
}

func (e *EnvironmentOf[S]) seedCrypto(t *testing.T) {
	if e.deterministicCrypto {
		seedGlobalCrypto(t, seedFor(t.Name()))
	}
}

// WithRebind changes the session that [NewCustomEnvironment] binds for each
// sub-session. Use it for a field that the automatic bind cannot create. The
// function receives the sub-test, the [FactoryContext] of the child session,
// the parent session, and the copy from the automatic bind. It returns the
// child session, usually the copy with some changed fields. If it returns
// another session, [NewCustomEnvironment] binds that session in the same way.
//
// With WithRebind, [NewCustomEnvironment] accepts the fields that it cannot
// bind. The function must set these fields, because the parent session and
// the child session share them.
func WithRebind[S SessionPointer[T], T any](
	rebind func(t *testing.T, c *FactoryContext, parent, rebound S) S,
) EnvironmentOption {
	return EnvironmentOptionFunc(func(c *EnvironmentConfig) error {
		c.rebind = rebind
		return nil
	})
}

// WithFactoryPerSubSession runs the session factory again for each
// sub-session of [SessionBase.Run], with the [FactoryContext] of the
// sub-session. So each sub-session gets a new application on the stores of
// the sub-session. Use it for an application that keeps state in memory.
// Without the option, all sub-sessions share the application of the test.
// Then a sub-session sees the state in memory of a sibling, also after the
// rollback of the stores of the sibling.
//
// The cleanups of the factory run when the sub-session ends, before the
// stores of the sub-session roll back. The factory runs once more for each
// sub-session, so the option takes time. A [SessionBase.Concurrent] worker
// shares the application of its session. With [WithRebind], the function
// receives the new session as the session to bind.
func WithFactoryPerSubSession() EnvironmentOption {
	return EnvironmentOptionFunc(func(c *EnvironmentConfig) error {
		c.factoryPerSubSession = true
		return nil
	})
}

// WithEnvValue adds a value of an adapter to the environment. The type of the
// value is the key, so use a type of your own package. A later WithEnvValue
// with the same type replaces the earlier value. Read the value with
// [EnvValue].
func WithEnvValue[T any](v T) EnvironmentOption {
	return EnvironmentOptionFunc(func(c *EnvironmentConfig) error {
		engine.SetConfigValue(&c.configState, reflect.TypeFor[T](), any(v))
		return nil
	})
}

// EnvValue returns the value of type T that [WithEnvValue] added to the
// environment of the session. If the environment has no such value, EnvValue
// returns the zero value and false.
func EnvValue[T any](s Session) (T, bool) {
	core := CoreOf(s)
	v, ok := core.envValues[reflect.TypeFor[T]()]
	if !ok {
		var zero T
		return zero, false
	}
	// WithEnvValue stores the value under its own type. For an interface type,
	// the value can be nil. The assertion with 2 results then gives the zero
	// value of T.
	typed, _ := v.(T)
	return typed, true
}

// EnvironmentOption changes the configuration of a [EnvironmentOf]. Every
// function that creates an environment accepts it. To implement this
// interface, an external package defines a type with an Apply method, or uses
// [EnvironmentOptionFunc].
type EnvironmentOption interface {
	Apply(*EnvironmentConfig) error
}

// The options of type [EnvironmentOption].
func _() {
	_ = []EnvironmentOption{
		// EnvironmentOptionFunc
		WithStore[any](nil),
		WithLink[any, any](nil),
		WithLinks(),
		WithUpstream[any]("", nil),
		WithSlogDefault(),
		WithLogOutput(nil),
		WithGlobal(nil),
		WithDeterministicCrypto(),
		WithEnvValue[any](nil),
		WithFactoryPerSubSession(),
	}
}

// EnvironmentOptionFunc is a function that implements [EnvironmentOption]. A
// package can use it for an option that registers a store or another external
// system. Return [EnvironmentOption], not EnvironmentOptionFunc, so that the
// option can implement more option interfaces later.
type EnvironmentOptionFunc func(*EnvironmentConfig) error

// Apply calls the function with the configuration.
func (fn EnvironmentOptionFunc) Apply(c *EnvironmentConfig) error {
	return fn(c)
}

// EnvironmentConfig is the value that an option changes in
// [EnvironmentOption.Apply]. Other packages cannot read or set the fields of
// EnvironmentConfig.
type EnvironmentConfig struct {
	// configState holds the values of the options and the parts of the
	// protocol packages. Package ext reads it with engine.ConfigOf.
	configState

	base environmentBase
	// rebind has the type any because the function of [WithRebind] is generic
	// over the session type.
	rebind any
	// factoryPerSubSession is true with [WithFactoryPerSubSession].
	factoryPerSubSession bool
	// hooks holds the hooks of [WithBeforeEach] and [WithAfterEach], in the
	// order of the options.
	hooks []hookSpec
}

// environmentBase holds the state of an environment that is the same for all
// transports.
type environmentBase struct {
	stores map[storeKey]registeredStore
	// storeOrder never changes after the creation of the environment.
	storeOrder []storeKey
	links      map[linkKey]registeredLink
	linkEdges  map[reflect.Type][]fixtureEdge
	// deterministicCrypto is true if the environment has the option
	// [WithDeterministicCrypto].
	deterministicCrypto bool
	// logOutputs holds the process-global loggers of the options, in the order
	// of the options.
	logOutputs []logOutputSet
	// globals holds the set functions of [WithGlobal], in the order of the
	// options.
	globals []func(Session) func()

	// upstreams has a key for the name and a key for each alias of an
	// upstream. All tests share the registered upstreams, so they are
	// immutable after the creation of the environment.
	upstreams map[string]registeredUpstream
	// registry maps the names and the aliases of the upstreams to the
	// registered names of the upstreams.
	registry  *engine.Upstreams
	envValues map[reflect.Type]any
	// parts is in the order of the options.
	parts []part
	// observers holds the observers of [WithObserver], in the order of the
	// options.
	observers []*Observer
}

// buildRebind returns the function that creates the session of a sub-session for a
// custom session type.
//
// fresh is nil, or the session factory for each sub-session of
// [WithFactoryPerSubSession]. Then fresh replaces the copy of the parent for a
// sub-session. A [SessionBase.Concurrent] worker always gets the copy, so it
// shares the application of its session.
func buildRebind[S SessionPointer[T], T any](
	custom any, shape sessionShape, fresh func(t *testing.T, child *Core) S,
) (func(t *testing.T, child *Core, parent S) S, error) {
	copyParent := func(t *testing.T, child *Core, parent S) S {
		sess := shape.copy(parent).(S) //nolint:errcheck // S is always the type of the value.
		shape.tie(t, sess, child)
		return sess
	}
	auto := copyParent
	if fresh != nil {
		auto = func(t *testing.T, child *Core, parent S) S {
			if child.t.worker {
				return copyParent(t, child, parent)
			}
			sess := fresh(t, child)
			shape.tie(t, sess, child)
			return sess
		}
	}
	if custom == nil {
		return auto, nil
	}
	fn, ok := custom.(func(t *testing.T, c *FactoryContext, parent, rebound S) S)
	if !ok {
		return nil, fmt.Errorf(
			"dokime: WithRebind function has type %T, which does not match the "+
				"session type produced by the factory", custom,
		)
	}
	// A nil function of the correct type is not a nil interface, so the nil
	// comparison above does not find it.
	if fn == nil {
		return nil, errors.New("dokime: WithRebind: rebind function must not be nil")
	}
	return func(t *testing.T, child *Core, parent S) S {
		rebound := auto(t, child, parent)
		sess := fn(t, child.factoryContext(), parent, rebound)
		// Do not bind the copy again, so the hooks of the copy run only once.
		if sess != rebound {
			shape.tie(t, sess, child)
		}
		return sess
	}, nil
}

// setMakeChild sets core.makeChild so that each sub-session receives its own parent
// session, not the root session.
//
// A [SessionBase.Concurrent] worker copies the context of its parent session, so
// [SessionFromContextAs] resolves a worker to the parent session.
func setMakeChild[S any](core *Core, parent S, rebind func(*testing.T, *Core, S) S) {
	engine.SetTyped(&core.coreState, any(parent))
	core.makeChild = func(t *testing.T, child *Core) any {
		childSess := rebind(t, child, parent)
		setMakeChild(child, childSess, rebind)
		return childSess
	}
}

// computeStoreOrder returns the keys of the stores in a deterministic order.
// [reflect.Type.String] is not unique, for example for a/store.T and b/store.T,
// so the last comparison uses [typeIdentity].
func computeStoreOrder(stores map[storeKey]registeredStore) []storeKey {
	keys := make([]storeKey, 0, len(stores))
	for k := range stores {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b storeKey) int {
		if c := cmp.Compare(a.storeType.String(), b.storeType.String()); c != 0 {
			return c
		}
		if c := cmp.Compare(a.name, b.name); c != 0 {
			return c
		}
		return cmp.Compare(typeIdentity(a.storeType), typeIdentity(b.storeType))
	})
	return keys
}

// typeIdentity renders the type t as a string that is unique for each
// [reflect.Type]. A type with a name renders as "<pkgpath>.<name>".
func typeIdentity(t reflect.Type) string {
	if t == nil {
		return "<nil>"
	}
	if t.Name() != "" {
		if pp := t.PkgPath(); pp != "" {
			return pp + "." + t.Name()
		}
		return t.Name() // A type that the Go language defines, for example int, string, or error.
	}
	switch t.Kind() { //nolint:exhaustive // The default is for all other kinds.
	case reflect.Pointer:
		return "*" + typeIdentity(t.Elem())
	case reflect.Slice:
		return "[]" + typeIdentity(t.Elem())
	case reflect.Array:
		return fmt.Sprintf("[%d]%s", t.Len(), typeIdentity(t.Elem()))
	case reflect.Map:
		return "map[" + typeIdentity(t.Key()) + "]" + typeIdentity(t.Elem())
	case reflect.Chan:
		return t.ChanDir().String() + " " + typeIdentity(t.Elem())
	default:
		// For a struct, an interface, or a function without a name, String
		// already contains the full names of the elements.
		return t.String()
	}
}

// compareTypes orders 2 types by their String result and then by
// [typeIdentity]. 2 types from different packages can have the same String
// result, for example a/store.T and b/store.T. Without the second key, the
// order of such types comes from the iteration order of a map, which changes
// on each run. The second key decides only between types with the same
// String result.
func compareTypes(a, b reflect.Type) int {
	if c := strings.Compare(a.String(), b.String()); c != 0 {
		return c
	}
	return strings.Compare(typeIdentity(a), typeIdentity(b))
}

// openStores opens the stores for 1 test and returns a per-test copy of the
// store map. It uses storeOrder, not the map, so the stores open and close in a
// deterministic order.
func openStores(
	t *testing.T,
	bubble bool,
	envStores map[storeKey]registeredStore,
	storeOrder []storeKey,
) map[storeKey]registeredStore {
	t.Helper()
	stores := make(map[storeKey]registeredStore, len(envStores))
	for _, key := range storeOrder {
		rs := envStores[key]
		if rs.openFn != nil {
			ref, perTestForkFn, err := rs.openFn(t, key.name, rs.ref, bubble)
			if err != nil {
				t.Fatalf("dokime: failed to open store storeType=%s name=%s: %v", key.storeType, key.name, err)
			}
			rs.ref = ref
			if perTestForkFn != nil {
				rs.forkFn = perTestForkFn
			}
		}
		stores[key] = rs
	}
	return stores
}

// sessionConfig holds the per-run values that a top-level function such as Run
// copies into the session that it creates.
type sessionConfig struct {
	bubble              bool
	deterministicCrypto bool
	sessionType         reflect.Type
	upstreams           *upstreamState
	envValues           map[reflect.Type]any
	linkEdges           map[reflect.Type][]fixtureEdge
	tree                *sessionTree
	gate                *testGate
	parts               []part
	observers           []*Observer
}

// newCore creates the session core of a top-level test.
func newCore(
	t *testing.T,
	stores map[storeKey]registeredStore,
	storeOrder []storeKey,
	links map[linkKey]registeredLink,
	cfg sessionConfig,
) *Core {
	// Only the test runner sets the context of a T and runs its cleanups. For
	// a &testing.T{}, no t.Cleanup of this session runs.
	if t.Context() == nil { //nolint:forbidigo // Only checks that the test runner created t.
		panic("dokime: t.Context() is nil: the *testing.T was not created by the test " +
			"runner. To test an intentionally-failing test body, run it with " +
			"dokimetest.Failed instead of a hand-constructed testing.T.")
	}
	rng := newRNGFromSeed(seedFor(t.Name()))
	logSeedOnFailure(t, "RNG", rng)
	core := &Core{
		stores:              stores,
		storeOrder:          storeOrder,
		links:               links,
		bubble:              cfg.bubble,
		deterministicCrypto: cfg.deterministicCrypto,
		upstreams:           cfg.upstreams,
		envValues:           cfg.envValues,
		edges:               cfg.linkEdges,
		rng:                 rng,
		tree:                cfg.tree,
		gate:                cfg.gate,
		parts:               cfg.parts,
		observers:           cfg.observers,
	}
	core.t = sessionT{T: t, core: core}
	core.sessionAPI = sessionAPI{c: core}
	core.keys = &keyStore{core: core}
	core.reporter = core.t
	engine.InitRoot(&core.coreState, core, engine.RootConfig[Core]{
		SessionType: cfg.sessionType,
		Upstreams:   cfg.upstreams.registry,
		NewNetwork:  newNetwork,
	})
	core.fc = &FactoryContext{s: core}
	if cfg.bubble {
		// newCore creates the channel here, inside the bubble, so the bubble
		// counts a goroutine that waits on the channel as blocked.
		core.bubbleGate = make(chan struct{}, 1)
	}
	core.bindContext()
	engine.SetActive(&core.coreState, core)
	// The checks at the end of the test run after the cleanups of the session
	// factory, so the application stopped. The stores are still open.
	t.Cleanup(func() { engine.RunEnd(&core.coreState) })
	// The upstreams open with the top-level session, so their cleanup runs
	// after the end of the sub-session that first caused them to open.
	core.upstreams.bindRoot(core)
	return core
}

// logSeedOnFailure registers a cleanup. If the test fails and the test used
// the random generator, the cleanup logs the seed.
func logSeedOnFailure(t testing.TB, source string, rng *Rand) {
	t.Cleanup(func() {
		if t.Failed() && (rng.Used() || rng.derived.Load()) {
			t.Log(seedMessage(source, rng.seed, t.Name(), testPackage(), envSeed, envSeedSet))
		}
	})
}

// seedMessage renders the message that shows how to get the failure again. If
// fromEnv is true, base is the DOKIME_SEED value of the run.
func seedMessage(source string, seed uint64, name, pkg string, base uint64, fromEnv bool) string {
	from := "test name " + strconv.Quote(name)
	if pkg != "" {
		from += " in " + pkg
	}
	if fromEnv {
		value := strconv.FormatUint(base, 10)
		return "dokime: " + source + " seed was " + strconv.FormatUint(seed, 10) +
			" (from DOKIME_SEED=" + value + " and " + from + "). " +
			"To get it again, run with DOKIME_SEED=" + value + "."
	}
	return "dokime: " + source + " seed was " + strconv.FormatUint(seed, 10) + " (from " + from + "). " +
		"A new run of the test gets the same seed."
}

package dokime_test

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/fixture"
	"github.com/sollniss/dokime/httpenv"
)

type mapStore struct {
	data map[string]string
}

func newMapStore() *mapStore {
	return &mapStore{data: make(map[string]string)}
}

func (m *mapStore) Set(k, v string) { m.data[k] = v }
func (m *mapStore) Get(k string) (string, bool) {
	v, ok := m.data[k]
	return v, ok
}

// forkMapStore gives isolation in the same store value, so sub-tests must run
// one after the other.
func forkMapStore(_ *testing.T, c *dokime.StoreForkContext, s *mapStore) (*mapStore, error) {
	snapshot := make(map[string]string, len(s.data))
	maps.Copy(snapshot, s.data)
	c.Rollback(func() error {
		s.data = snapshot
		return nil
	})
	return s, nil
}

// copyForkMapStore copies all data into a new store value, so sub-tests can
// call t.Parallel.
func copyForkMapStore(_ *testing.T, _ *dokime.StoreForkContext, s *mapStore) (*mapStore, error) {
	cp := newMapStore()
	maps.Copy(cp.data, s.data)
	return cp, nil
}

type counterStore struct{ count int }

// kvMap is a store whose type is a map. An == operation on 2 map values
// panics.
type kvMap map[string]string

func (m kvMap) Set(k, v string) { m[k] = v }
func (m kvMap) Get(k string) (string, bool) {
	v, ok := m[k]
	return v, ok
}

// forkProbe is the view of a store that TestWithFork_IsolatesSubTest needs.
type forkProbe interface {
	Set(k, v string)
	Get(k string) (string, bool)
}

func TestWithFork_IsolatesSubTest(t *testing.T) {
	mapStoreOf := func(s *httpenv.Session) forkProbe { return s.Store[*mapStore]().Ref }
	kvMapOf := func(s *httpenv.Session) forkProbe { return s.Store[kvMap]().Ref }
	withBase := func() *mapStore {
		m := newMapStore()
		m.Set("base", "yes")
		return m
	}
	snapshotMapStore := dokime.WithSnapshotFork(
		func(_ *testing.T, _ *dokime.StoreForkContext, s *mapStore) (*mapStore, error) {
			return &mapStore{data: maps.Clone(s.data)}, nil
		},
		func(_ *testing.T, _ *dokime.StoreForkContext, current, snap *mapStore) error {
			current.data = snap.data
			return nil
		},
	)
	// For a map store, an == check panics, so the check of dokime for an
	// in-place fork must not use ==.
	snapshotKVMap := dokime.WithSnapshotFork(
		func(_ *testing.T, _ *dokime.StoreForkContext, s kvMap) (kvMap, error) { return maps.Clone(s), nil },
		func(_ *testing.T, _ *dokime.StoreForkContext, current, snap kvMap) error {
			clear(current)
			maps.Copy(current, snap)
			return nil
		},
	)
	nilFork := dokime.WithFork(func(_ *testing.T, c *dokime.StoreForkContext, s *mapStore) (*mapStore, error) {
		snapshot := maps.Clone(s.data)
		c.Rollback(func() error {
			s.data = snapshot
			return nil
		})
		return nil, nil //nolint:nilnil // A nil child keeps the store value of the parent.
	})

	for _, tc := range []struct {
		name   string
		opts   []dokime.EnvironmentOption
		stores []func(*httpenv.Session) forkProbe
		// For an in-place fork, the parent session sees the writes of the
		// child session until the rollback.
		inPlace bool
	}{
		{
			name:    "in place with rollback",
			opts:    []dokime.EnvironmentOption{dokime.WithStore(withBase(), dokime.WithFork(forkMapStore))},
			stores:  []func(*httpenv.Session) forkProbe{mapStoreOf},
			inPlace: true,
		},
		{
			name:   "new value",
			opts:   []dokime.EnvironmentOption{dokime.WithStore(withBase(), dokime.WithFork(copyForkMapStore))},
			stores: []func(*httpenv.Session) forkProbe{mapStoreOf},
		},
		{
			// A nil child keeps the store value of the parent session.
			name:    "nil child",
			opts:    []dokime.EnvironmentOption{dokime.WithStore(withBase(), nilFork)},
			stores:  []func(*httpenv.Session) forkProbe{mapStoreOf},
			inPlace: true,
		},
		{
			name:    "snapshot of pointer store",
			opts:    []dokime.EnvironmentOption{dokime.WithStore(withBase(), snapshotMapStore)},
			stores:  []func(*httpenv.Session) forkProbe{mapStoreOf},
			inPlace: true,
		},
		{
			name:    "snapshot of map store",
			opts:    []dokime.EnvironmentOption{dokime.WithStore(kvMap{"base": "yes"}, snapshotKVMap)},
			stores:  []func(*httpenv.Session) forkProbe{kvMapOf},
			inPlace: true,
		},
		{
			name: "2 stores",
			opts: []dokime.EnvironmentOption{
				dokime.WithStore(withBase(), dokime.WithFork(forkMapStore)),
				dokime.WithStore(kvMap{"base": "yes"}, snapshotKVMap),
			},
			stores:  []func(*httpenv.Session) forkProbe{mapStoreOf, kvMapOf},
			inPlace: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, err := httpenv.New(
				func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
				tc.opts...,
			)
			if err != nil {
				t.Fatal(err)
			}

			env.Run(t, func(s *httpenv.Session) {
				for i, storeOf := range tc.stores {
					checkForkIsolation(t, s, i, storeOf, tc.inPlace)
				}
			})
		})
	}
}

// checkForkIsolation checks store i of s in a sub-test. The child session sees
// the writes of the parent session. After the rollback, the parent session
// does not see the writes of the child session.
func checkForkIsolation(
	t *testing.T,
	s *httpenv.Session,
	i int,
	storeOf func(*httpenv.Session) forkProbe,
	inPlace bool,
) {
	t.Helper()
	parent := storeOf(s)
	parent.Set("parent", "yes")

	s.Run("child", func(t *testing.T, child *httpenv.Session) {
		cs := storeOf(child)
		for _, k := range []string{"base", "parent"} {
			if _, ok := cs.Get(k); !ok {
				t.Errorf("store %d: child does not see %q", i, k)
			}
		}
		cs.Set("child", "yes")
		if _, ok := parent.Get("child"); ok != inPlace {
			t.Errorf("store %d: parent sees the write of the child before the rollback: %v, want %v",
				i, ok, inPlace)
		}
	})

	if _, ok := parent.Get("child"); ok {
		t.Errorf("store %d: parent sees the write of the child", i)
	}
	if _, ok := parent.Get("parent"); !ok {
		t.Errorf("store %d: parent lost its own write", i)
	}
}

func TestWithFixture_WritesEntityToStore(t *testing.T) {
	store := newMapStore()

	type CachedItem struct {
		Key   string
		Value string
	}

	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
		dokime.WithStore(
			store,
			dokime.WithFork(forkMapStore),
			dokime.WithFixture(func(_ context.Context, ms *mapStore, modFn func(*CachedItem)) (CachedItem, error) {
				item := CachedItem{Key: "default", Value: "default-val"}
				modFn(&item)
				ms.Set(item.Key, item.Value)
				return item, nil
			}),
		),
	)
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		item := s.Fixture[CachedItem](fixture.Set(func(f *CachedItem) {
			f.Key = "mykey"
			f.Value = "myval"
		}))
		if item.Key != "mykey" || item.Value != "myval" {
			t.Errorf("unexpected item: %+v", item)
		}
		ms := s.Store[*mapStore]().Ref
		if v, ok := ms.Get("mykey"); !ok || v != "myval" {
			t.Errorf("store should contain fixture: got %q %v", v, ok)
		}
	})
}

func TestFixture_ParentSessionWritesToParentStoreInSubTest(t *testing.T) {
	type Item struct{ Name string }

	type ptrStore struct{ items []Item }
	forkPtrStore := func(_ *testing.T, _ *dokime.StoreForkContext, s *ptrStore) (*ptrStore, error) {
		child := &ptrStore{items: append([]Item(nil), s.items...)}
		return child, nil
	}

	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return nil },
		dokime.WithStore(
			&ptrStore{},
			dokime.WithFork(forkPtrStore),
			dokime.WithFixture(func(_ context.Context, s *ptrStore, _ func(*Item)) (Item, error) {
				item := Item{Name: "fixture"}
				s.items = append(s.items, item)
				return item, nil
			}),
		),
	)
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		parentHandle := s.Store[*ptrStore]("")

		s.Run("child", func(t *testing.T, child *httpenv.Session) {
			childRef := child.Store[*ptrStore]().Ref

			// The call uses the parent session in the sub-test.
			if _, fixErr := s.TryFixture[Item](); fixErr != nil {
				t.Fatalf("unexpected error: %v", fixErr)
			}

			if len(childRef.items) != 0 {
				t.Fatalf("child ref should not see write via parent handle, got %d items", len(childRef.items))
			}
			if len(parentHandle.Ref.items) != 1 {
				t.Fatalf("parent handle ref should see the write, got %d items", len(parentHandle.Ref.items))
			}
		})
	})
}

func TestFixture_FailsForTypeWithoutFactory(t *testing.T) {
	type Ghost struct{}

	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return nil },
		dokime.WithStore(newMapStore()),
	)
	if err != nil {
		t.Fatal(err)
	}

	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		env.Run(t, func(s *httpenv.Session) {
			_ = s.Fixture[Ghost]()
		})
	})
	if !failed || !strings.Contains(out, "no fixture factory registered") {
		t.Fatalf("expected the test to fail for a type without a factory:\n%s", out)
	}
}

func TestWithOpen_OpensInstancePerTestAndClosesIt(t *testing.T) {
	type sessionStore struct {
		id    string
		items []string
	}

	shared := &sessionStore{id: "shared", items: []string{"base"}}
	var (
		opened    []*sessionStore
		cleanups  int
		instances []*sessionStore
	)

	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
		dokime.WithStore(shared, dokime.WithOpen(
			func(_ *testing.T, c *dokime.StoreOpenContext[*sessionStore], s *sessionStore) (*sessionStore, error) {
				instance := &sessionStore{id: "per-test", items: append([]string(nil), s.items...)}
				opened = append(opened, instance)
				c.Cleanup(func() { cleanups++ })
				return instance, nil
			},
		)),
	)
	if err != nil {
		t.Fatal(err)
	}

	// The tests run in t.Run, so their cleanups run before the checks below.
	for range 2 {
		t.Run("run", func(t *testing.T) {
			env.Run(t, func(s *httpenv.Session) {
				st := s.Store[*sessionStore]().Ref
				instances = append(instances, st)
				if st.id != "per-test" {
					t.Errorf("expected per-test, got %s", st.id)
				}
				if !slices.Equal(st.items, []string{"base"}) {
					t.Errorf("expected a copy of the base data [base], got %v", st.items)
				}
				// A change to this store value must not change the shared
				// store.
				st.items = append(st.items, "test-write")
			})
		})
	}

	if len(opened) != 2 || cleanups != 2 {
		t.Errorf("expected 2 opens and 2 cleanups, got %d and %d", len(opened), cleanups)
	}
	if len(instances) != 2 || instances[0] == instances[1] {
		t.Errorf("expected a new store value for each test, got %v", instances)
	}
	if !slices.Equal(shared.items, []string{"base"}) {
		t.Errorf("shared should be unmodified, got %v", shared.items)
	}
}

func TestWithOpen_SubTestsShareInstanceWithoutFork(t *testing.T) {
	type sessionStore struct {
		id string
	}

	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
		dokime.WithStore(
			&sessionStore{id: "shared"},
			dokime.WithOpen(
				func(_ *testing.T, _ *dokime.StoreOpenContext[*sessionStore], _ *sessionStore) (*sessionStore, error) {
					return &sessionStore{id: "per-test"}, nil
				},
			),
		),
	)
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		st := s.Store[*sessionStore]().Ref
		if st.id != "per-test" {
			t.Errorf("expected per-test, got %s", st.id)
		}

		// If a store has WithOpen and no WithFork, sub-tests share the store
		// of the parent session with no isolation.
		s.Run("sub", func(t *testing.T, child *httpenv.Session) {
			if childSt := child.Store[*sessionStore]().Ref; childSt != st {
				t.Errorf("expected the store value of the parent in the sub-test, got %+v", childSt)
			}
		})
	})
}

func TestWithStore_RunsHooksInNameOrder(t *testing.T) {
	type orderProbeStore struct{ name string }

	for range 10 {
		var log []string
		record := func(s string) { log = append(log, s) }

		probeOpts := func(name string) dokime.EnvironmentOption {
			return dokime.WithStore(
				&orderProbeStore{name: name},
				dokime.WithName(name),
				dokime.WithOpen(
					func(_ *testing.T, c *dokime.StoreOpenContext[*orderProbeStore], s *orderProbeStore) (*orderProbeStore, error) {
						record("open:" + name)
						c.Cleanup(func() { record("close:" + name) })
						return s, nil
					},
				),
				dokime.WithFork(
					func(_ *testing.T, c *dokime.StoreForkContext, s *orderProbeStore) (*orderProbeStore, error) {
						record("fork:" + name)
						c.Rollback(func() error {
							record("rollback:" + name)
							return nil
						})
						return s, nil
					},
				),
			)
		}

		env, err := httpenv.New(
			func(*testing.T, *dokime.FactoryContext) http.Handler { return nil },
			probeOpts("beta"),
			probeOpts("alpha"),
		)
		if err != nil {
			t.Fatal(err)
		}

		// The t.Run inside the test lets the per-test cleanups run before the
		// test reads the log.
		t.Run("inner", func(t *testing.T) {
			env.Run(t, func(s *httpenv.Session) {
				s.Run("sub", func(*testing.T, *httpenv.Session) {})
			})
		})

		want := []string{
			"open:alpha", "open:beta",
			"fork:alpha", "fork:beta",
			// t.Cleanup runs the last function first.
			"rollback:beta", "rollback:alpha",
			"close:beta", "close:alpha",
		}
		if !slices.Equal(log, want) {
			t.Fatalf("store lifecycle order is not deterministic:\n got: %v\nwant: %v", log, want)
		}
	}
}

func TestWithStore_RejectsInvalidConfiguration(t *testing.T) {
	type item struct{ Name string }
	newItem := func(_ context.Context, _ *mapStore, _ func(*item)) (item, error) { return item{}, nil }
	writeItem := func(context.Context, *mapStore, *item) error { return nil }
	var (
		nilCtor   func(context.Context, *mapStore, func(*item)) (item, error)
		nilUpdate func(context.Context, *mapStore, *item) error
		nilWrite  func(context.Context, *mapStore, *item) error
	)

	openMap := dokime.WithOpen(
		func(_ *testing.T, _ *dokime.StoreOpenContext[*mapStore], s *mapStore) (*mapStore, error) {
			return s, nil
		},
	)
	snapshotMap := dokime.WithSnapshotFork(
		func(_ *testing.T, _ *dokime.StoreForkContext, s *mapStore) (*mapStore, error) {
			return &mapStore{data: maps.Clone(s.data)}, nil
		},
		func(_ *testing.T, _ *dokime.StoreForkContext, current, snap *mapStore) error {
			current.data = snap.data
			return nil
		},
	)
	recordMap := dokime.WithStatementRecorder(abortingDialect(),
		func(*testing.T, *dokime.StoreRecorderContext, *mapStore) error { return nil },
	)
	for _, tc := range []struct {
		name string
		opts []dokime.EnvironmentOption
		want string
	}{
		{
			name: "duplicate store",
			opts: []dokime.EnvironmentOption{dokime.WithStore(newMapStore()), dokime.WithStore(newMapStore())},
			want: "duplicate store registration",
		},
		{
			name: "duplicate fixture",
			opts: []dokime.EnvironmentOption{
				dokime.WithStore(newMapStore(), dokime.WithFixture(newItem), dokime.WithFixture(newItem)),
			},
			want: "duplicate fixture registration",
		},
		{
			name: "nil fixture constructor",
			opts: []dokime.EnvironmentOption{dokime.WithStore(newMapStore(), dokime.WithFixture(nilCtor))},
			want: "constructor must not be nil",
		},
		{
			name: "update without fixture",
			opts: []dokime.EnvironmentOption{dokime.WithStore(newMapStore(), dokime.WithUpdate(writeItem))},
			want: "update registered without a fixture",
		},
		{
			name: "duplicate update",
			opts: []dokime.EnvironmentOption{
				dokime.WithStore(newMapStore(),
					dokime.WithFixture(newItem),
					dokime.WithUpdate(writeItem),
					dokime.WithUpdate(writeItem),
				),
			},
			want: "duplicate update registration",
		},
		{
			name: "nil update",
			opts: []dokime.EnvironmentOption{dokime.WithStore(newMapStore(), dokime.WithUpdate(nilUpdate))},
			want: "update must not be nil",
		},
		{
			name: "nil writer",
			opts: []dokime.EnvironmentOption{dokime.WithStore(newMapStore(), dokime.WithWriter(nilWrite))},
			want: "write must not be nil",
		},
		{
			name: "duplicate writer",
			opts: []dokime.EnvironmentOption{
				dokime.WithStore(newMapStore(), dokime.WithWriter(writeItem), dokime.WithWriter(writeItem)),
			},
			want: "duplicate writer registration",
		},
		{
			name: "writer without fixture factory",
			opts: []dokime.EnvironmentOption{dokime.WithStore(newMapStore(), dokime.WithWriter(writeItem))},
			want: "no store creates it",
		},
		{
			name: "writer and fixture factory on one store",
			opts: []dokime.EnvironmentOption{
				dokime.WithStore(newMapStore(), dokime.WithFixture(newItem), dokime.WithWriter(writeItem)),
			},
			want: "both a fixture factory and a writer",
		},
		{
			name: "Primary on 2 stores",
			opts: []dokime.EnvironmentOption{
				dokime.WithStore(newMapStore(), dokime.WithFixture(newItem, dokime.Primary())),
				dokime.WithStore(newMapStore(), dokime.WithName("secondary"), dokime.WithFixture(newItem, dokime.Primary())),
			},
			want: "marked dokime.Primary() on two stores",
		},
		{
			name: "WithDialect without Classify",
			opts: []dokime.EnvironmentOption{
				dokime.WithStore(newMapStore(), recordMap, dokime.WithDialect(dokime.StoreDialect{})),
			},
			want: "the Classify function of the dialect must not be nil",
		},
		{
			// WithDialect needs a store that records statements.
			name: "WithDialect on store without statements",
			opts: []dokime.EnvironmentOption{dokime.WithStore(&struct{}{}, dokime.WithDialect(abortingDialect()))},
			want: "does not record statements",
		},
		{
			name: "2 WithOpen options",
			opts: []dokime.EnvironmentOption{dokime.WithStore(newMapStore(), openMap, openMap)},
			want: "WithOpen: the store has 2 WithOpen options",
		},
		{
			name: "WithFork and WithSnapshotFork",
			opts: []dokime.EnvironmentOption{
				dokime.WithStore(newMapStore(), dokime.WithFork(forkMapStore), snapshotMap),
			},
			want: "WithSnapshotFork: WithFork already sets the fork function of the store",
		},
		{
			name: "2 WithName options",
			opts: []dokime.EnvironmentOption{
				dokime.WithStore(newMapStore(), dokime.WithName("a"), dokime.WithName("b")),
			},
			want: "WithName: the store has 2 WithName options",
		},
		{
			name: "2 WithDialect options",
			opts: []dokime.EnvironmentOption{
				dokime.WithStore(newMapStore(), recordMap, dokime.WithDialect(abortingDialect()),
					dokime.WithDialect(abortingDialect())),
			},
			want: "WithDialect: the store has 2 WithDialect options",
		},
		{
			name: "2 WithStatementRecorder options",
			opts: []dokime.EnvironmentOption{dokime.WithStore(newMapStore(), recordMap, recordMap)},
			want: "WithStatementRecorder: the store has 2 WithStatementRecorder options",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := httpenv.New(
				func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
				tc.opts...,
			)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected an error with %q, got %v", tc.want, err)
			}
		})
	}
}

func TestWithStore_RejectsOptionForAnotherStoreType(t *testing.T) {
	// StoreOption has no type parameter, so the compiler cannot reject an
	// option for another store type.
	newEnv := func(opts ...dokime.StoreOption) error {
		_, err := httpenv.New(
			func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
			dokime.WithStore(&counterStore{}, opts...),
		)
		return err
	}

	if err := newEnv(dokime.WithName("a"), dokime.WithOpen(
		func(_ *testing.T, _ *dokime.StoreOpenContext[*counterStore], s *counterStore) (*counterStore, error) {
			return s, nil
		},
	)); err != nil {
		t.Fatalf("options for the store type must apply: %v", err)
	}

	for name, opt := range map[string]dokime.StoreOption{
		"WithOpen": dokime.WithOpen(func(_ *testing.T, _ *dokime.StoreOpenContext[*mapStore], s *mapStore) (*mapStore, error) {
			return s, nil
		}),
		"WithFork": dokime.WithFork(func(_ *testing.T, _ *dokime.StoreForkContext, s *mapStore) (*mapStore, error) {
			return s, nil
		}),

		"WithFixture": dokime.WithFixture(func(_ context.Context, _ *mapStore, _ func(*int)) (int, error) {
			return 0, nil
		}),
		"WithWriter": dokime.WithWriter(func(context.Context, *mapStore, *int) error { return nil }),
		"WithUpdate": dokime.WithUpdate(func(context.Context, *mapStore, *int) error { return nil }),
	} {
		t.Run(name, func(t *testing.T) {
			err := newEnv(opt)
			if err == nil {
				t.Fatal("expected an error for an option of another store type")
			}
			for _, want := range []string{name, "*dokime_test.counterStore", "the option is for a store of type"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not name %q", err, want)
				}
			}
		})
	}
}

func TestStore_Lookup(t *testing.T) {
	for _, tc := range []struct {
		name      string
		lookup    []string
		opts      []dokime.EnvironmentOption
		want      string
		wantPanic string
	}{
		{
			name: "only store of the type, lookup without a name",
			opts: []dokime.EnvironmentOption{dokime.WithStore(kvMap{"k": "cache"}, dokime.WithName("cache"))},
			want: "cache",
		},
		{
			name: "named and unnamed store, lookup without a name",
			opts: []dokime.EnvironmentOption{
				dokime.WithStore(kvMap{"k": "named"}, dokime.WithName("cache")),
				dokime.WithStore(kvMap{"k": "unnamed"}),
			},
			want: "unnamed",
		},
		{
			name:      "unknown name lookup",
			lookup:    []string{"other"},
			opts:      []dokime.EnvironmentOption{dokime.WithStore(kvMap{}, dokime.WithName("cache"))},
			wantPanic: `dokime: Store: no store dokime_test.kvMap (name "other"); registered: dokime_test.kvMap (name "cache")`,
		},
		{
			name: "2 named stores, lookup without a name",
			opts: []dokime.EnvironmentOption{
				dokime.WithStore(kvMap{}, dokime.WithName("a")),
				dokime.WithStore(kvMap{}, dokime.WithName("b")),
			},
			wantPanic: `dokime: Store: 2 stores have the type dokime_test.kvMap, so give the name; ` +
				`registered: dokime_test.kvMap (name "a"), dokime_test.kvMap (name "b")`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got, msg string
			httpenv.Run(t, http.NewServeMux(), func(s *httpenv.Session) {
				defer func() { msg, _ = recover().(string) }()
				got, _ = s.Store[kvMap](tc.lookup...).Ref.Get("k")
			}, tc.opts...)
			if got != tc.want || msg != tc.wantPanic {
				t.Errorf("got %q and panic %q, want %q and panic %q", got, msg, tc.want, tc.wantPanic)
			}
		})
	}
}

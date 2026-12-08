package pgxstore

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
)

// fakeAdmin records the statements on the maintenance database. It writes the
// database of the test as T, so the tests can compare the statements.
type fakeAdmin struct {
	base string
	ops  []string
	// templates holds the databases of the server with the template mark.
	templates map[string]bool
	dropErr   error
}

func (a *fakeAdmin) short(name string) string {
	if a.base == "" && strings.HasPrefix(name, copyPrefix) {
		a.base = name
	}
	if a.base != "" {
		return strings.Replace(name, a.base, "T", 1)
	}
	return name
}

func (a *fakeAdmin) createDatabase(_ context.Context, name, template string) error {
	if template == "" {
		a.ops = append(a.ops, "create "+a.short(name))
		if a.templates == nil {
			a.templates = map[string]bool{}
		}
		a.templates[name] = false
		return nil
	}
	a.ops = append(a.ops, "create "+a.short(name)+" from "+a.short(template))
	return nil
}

func (a *fakeAdmin) dropDatabase(_ context.Context, name string) error {
	if a.dropErr != nil {
		return a.dropErr
	}
	a.ops = append(a.ops, "drop "+a.short(name))
	delete(a.templates, name)
	return nil
}

func (a *fakeAdmin) templateState(_ context.Context, name string) (bool, bool, error) {
	isTemplate, exists := a.templates[name]
	return exists, isTemplate, nil
}

func (a *fakeAdmin) markTemplate(_ context.Context, name string) error {
	a.ops = append(a.ops, "mark "+name)
	a.templates[name] = true
	return nil
}

func (a *fakeAdmin) lock(_ context.Context, key string) error {
	a.ops = append(a.ops, "lock "+key)
	return nil
}

func (a *fakeAdmin) unlock(_ context.Context, key string) error {
	a.ops = append(a.ops, "unlock "+key)
	return nil
}

func (a *fakeAdmin) close(context.Context) error {
	a.ops = append(a.ops, "close")
	return nil
}

// fakeDSN names a port without a server. The tests run no statements on the
// pool of a session.
const fakeDSN = "postgres://u:p@127.0.0.1:1/app?sslmode=disable"

type fakeMigrator struct {
	hash  string
	calls int
	err   error
}

func (m *fakeMigrator) Hash() (string, error) { return m.hash, nil }

func (m *fakeMigrator) Migrate(context.Context, *pgxpool.Pool) error {
	m.calls++
	return m.err
}

func newFakeStore(t *testing.T, admin *fakeAdmin, opts ...dokime.StoreOption) dokime.EnvironmentOption {
	t.Helper()
	return newFakeStoreWith(t, admin, nil, opts...)
}

func newFakeStoreWith(
	t *testing.T, admin *fakeAdmin, migrator Migrator, opts ...dokime.StoreOption,
) dokime.EnvironmentOption {
	t.Helper()
	storeOpts, tc, err := splitTemplateOpts(opts)
	if err != nil {
		t.Fatal(err)
	}
	template := "tmpl"
	if migrator != nil {
		hash, _ := migrator.Hash()
		template = templateName(hash)
	}
	ts, err := newTemplateStore(fakeDSN, template, tc)
	if err != nil {
		t.Fatal(err)
	}
	ts.migrator = migrator
	ts.connectAdmin = func(context.Context) (dbAdmin, error) { return admin, nil }
	return withTemplateStore(ts, storeOpts)
}

func newFakeEnv(t *testing.T, opts ...dokime.EnvironmentOption) *httpenv.Environment {
	t.Helper()
	env, err := httpenv.New(
		func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() },
		opts...,
	)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestWithTemplate_CopiesDatabasePerSubTest(t *testing.T) {
	admin := &fakeAdmin{}
	env := newFakeEnv(t, newFakeStore(t, admin))

	// The t.Run lets the cleanup of the test run before the test reads the
	// statements.
	t.Run("inner", func(t *testing.T) {
		env.Run(t, func(s *httpenv.Session) {
			pool := Pool(s)
			if pool != s.Store[*pgxpool.Pool]().Ref {
				t.Error("Pool must return the Ref of the store handle")
			}
			if got := pool.Config().ConnConfig.Database; !strings.HasPrefix(got, copyPrefix) {
				t.Errorf("the pool must connect to the database of the test, got %q", got)
			}
			s.Run("level-1", func(t *testing.T, l1 *httpenv.Session) {
				if Pool(l1) == pool {
					t.Error("a sub-test must get its own pool")
				}
				l1.Run("level-2", func(*testing.T, *httpenv.Session) {})
			})
			s.Run("sibling", func(*testing.T, *httpenv.Session) {})
		})
	})

	want := []string{
		"create T from tmpl",
		"create T_s1 from T",    // level-1 starts.
		"create T_s2 from T_s1", // level-2 starts.
		"drop T_s2",             // level-2 ends.
		"drop T_s1",             // level-1 ends.
		"create T_s3 from T",    // sibling starts.
		"drop T_s3",             // sibling ends.
		"drop T", "close",       // The test ends.
	}
	if !slices.Equal(admin.ops, want) {
		t.Fatalf("statements:\n got: %q\nwant: %q", admin.ops, want)
	}
}

func TestWithTemplate_ParallelSubTestsGetOwnDatabases(t *testing.T) {
	admin := &fakeAdmin{}
	env := newFakeEnv(t, newFakeStore(t, admin))

	t.Run("inner", func(t *testing.T) {
		env.Run(t, func(s *httpenv.Session) {
			for range 3 {
				s.Run("parallel", func(t *testing.T, c *httpenv.Session) {
					t.Parallel()
					if got := Pool(c).Config().ConnConfig.Database; !strings.Contains(got, "_s") {
						t.Errorf("expected the database of a sub-test, got %q", got)
					}
				})
			}
		})
	})

	creates := 0
	for _, op := range admin.ops {
		if strings.HasPrefix(op, "create T_s") {
			creates++
		}
	}
	if creates != 3 {
		t.Fatalf("expected 3 copies for 3 parallel sub-tests, statements: %q", admin.ops)
	}
}

func TestWithoutSubSessionCopies_SharesPoolWithSubSessions(t *testing.T) {
	admin := &fakeAdmin{}
	env := newFakeEnv(t, newFakeStore(t, admin, WithoutSubSessionCopies()))

	t.Run("inner", func(t *testing.T) {
		env.Run(t, func(s *httpenv.Session) {
			pool := Pool(s)
			s.Run("sub", func(t *testing.T, c *httpenv.Session) {
				if Pool(c) != pool {
					t.Error("without copies, a sub-test must share the pool of the test")
				}
			})
		})
	})

	want := []string{"create T from tmpl", "drop T", "close"}
	if !slices.Equal(admin.ops, want) {
		t.Fatalf("statements:\n got: %q\nwant: %q", admin.ops, want)
	}
}

func TestWithTemplate_CleanupRetriesFailedDrop(t *testing.T) {
	admin := &fakeAdmin{dropErr: errors.New("simulated drop failure")}
	env := newFakeEnv(t, newFakeStore(t, admin))

	t.Run("inner", func(t *testing.T) {
		env.Run(t, func(s *httpenv.Session) {
			s.Run("sub", func(*testing.T, *httpenv.Session) {})
			// The removal of the database of the sub-test failed. The cleanup
			// of the test tries again.
			admin.dropErr = nil
		})
	})

	want := []string{"create T from tmpl", "create T_s1 from T", "drop T_s1", "drop T", "close"}
	if !slices.Equal(admin.ops, want) {
		t.Fatalf("statements:\n got: %q\nwant: %q", admin.ops, want)
	}
}

func TestWithMigrator_CreatesTemplate(t *testing.T) {
	migrator := &fakeMigrator{hash: "v1"}
	tmpl := templateName("v1")

	t.Run("creates the template once", func(t *testing.T) {
		admin := &fakeAdmin{}
		env := newFakeEnv(t, newFakeStoreWith(t, admin, migrator))
		for range 2 {
			env.Run(t, func(*httpenv.Session) {})
		}
		if migrator.calls != 1 {
			t.Fatalf("expected 1 Migrate call, got %d", migrator.calls)
		}
		want := []string{"lock " + tmpl, "create " + tmpl, "mark " + tmpl, "unlock " + tmpl}
		if got := admin.ops[:4]; !slices.Equal(got, want) {
			t.Fatalf("template statements:\n got: %q\nwant: %q", got, want)
		}
		if !strings.HasPrefix(admin.ops[4], "create T from "+tmpl) {
			t.Fatalf("expected the test database from the template, got %q", admin.ops[4])
		}
	})

	t.Run("reuses an existing template", func(t *testing.T) {
		admin := &fakeAdmin{templates: map[string]bool{tmpl: true}}
		m := &fakeMigrator{hash: "v1"}
		env := newFakeEnv(t, newFakeStoreWith(t, admin, m))
		env.Run(t, func(*httpenv.Session) {})
		if m.calls != 0 {
			t.Fatal("an existing template must not be migrated again")
		}
		if slices.Contains(admin.ops, "create "+tmpl) {
			t.Fatalf("an existing template must not be created again: %q", admin.ops)
		}
	})

	t.Run("replaces a failed earlier attempt", func(t *testing.T) {
		admin := &fakeAdmin{templates: map[string]bool{tmpl: false}}
		env := newFakeEnv(t, newFakeStoreWith(t, admin, &fakeMigrator{hash: "v1"}))
		env.Run(t, func(*httpenv.Session) {})
		want := []string{"lock " + tmpl, "drop " + tmpl, "create " + tmpl, "mark " + tmpl, "unlock " + tmpl}
		if got := admin.ops[:5]; !slices.Equal(got, want) {
			t.Fatalf("template statements:\n got: %q\nwant: %q", got, want)
		}
	})

	t.Run("migration failure removes the template and fails the test", func(t *testing.T) {
		admin := &fakeAdmin{}
		failed, out := dokimetest.FailedOutput(func(t *testing.T) {
			httpenv.Run(t, nil, func(*httpenv.Session) {},
				newFakeStoreWith(t, admin, &fakeMigrator{hash: "v2", err: errors.New("bad migration")}))
		})
		if !failed || !strings.Contains(out, "bad migration") {
			t.Fatalf("expected the migration error to fail the test, failed=%v output:\n%s", failed, out)
		}
		if !slices.Contains(admin.ops, "drop "+templateName("v2")) {
			t.Fatalf("expected the template of the failed migration to be removed: %q", admin.ops)
		}
	})
}

func TestNewTemplateStore_ConfiguresPools(t *testing.T) {
	tests := []struct {
		name      string
		dsn       string
		wantAdmin string
	}{
		{name: "other database", dsn: "postgres://u@h/app", wantAdmin: "app"},
		{name: "template database", dsn: "postgres://u@h/tmpl", wantAdmin: maintenanceDatabase},
		{name: "no database", dsn: "postgres://u@h/", wantAdmin: maintenanceDatabase},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ts, err := newTemplateStore(tc.dsn, "tmpl", templateConfig{})
			if err != nil {
				t.Fatal(err)
			}
			if ts.adminCfg.Database != tc.wantAdmin {
				t.Errorf("maintenance database: got %q, want %q", ts.adminCfg.Database, tc.wantAdmin)
			}
			if got := ts.poolConfig("clone_x", true, nil).ConnConfig.Database; got != "clone_x" {
				t.Errorf("pool database: got %q, want clone_x", got)
			}
		})
	}

	setMin := func(c *pgxpool.Config) { c.MinConns = 3 }
	ts, _ := newTemplateStore("postgres://u@h/app", "tmpl", templateConfig{poolConfig: setMin})
	cfg := ts.poolConfig("x", true, nil)
	if cfg.MinConns != 0 || cfg.BeforeConnect == nil || cfg.PrepareConn == nil {
		t.Errorf("with copies, the pool needs MinConns 0 and the hooks, got MinConns %d", cfg.MinConns)
	}
	if ts.poolConfig("x", false, nil).BeforeConnect != nil {
		t.Error("a pool outside a session must not have the routing hooks")
	}
	ts, _ = newTemplateStore("postgres://u@h/app", "tmpl", templateConfig{poolConfig: setMin, noSubSessionCopies: true})
	cfg = ts.poolConfig("x", true, nil)
	if cfg.MinConns != 3 || cfg.BeforeConnect != nil {
		t.Errorf("without copies, MinConns must stay 3 and no hooks, got MinConns %d", cfg.MinConns)
	}
}

func TestWithTemplate_RejectsInvalidOptions(t *testing.T) {
	handler := func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NewServeMux() }
	tests := []struct {
		name string
		opt  dokime.EnvironmentOption
		want string
	}{
		{
			name: "WithFork",
			opt: WithTemplate(fakeDSN, "tmpl", dokime.WithFork(
				func(_ *testing.T, _ *dokime.StoreForkContext, p *pgxpool.Pool) (*pgxpool.Pool, error) { return p, nil },
			)),
			want: "WithFork is not supported",
		},
		{
			name: "WithOpen",
			opt: WithTemplate(fakeDSN, "tmpl", dokime.WithOpen(
				func(_ *testing.T, _ *dokime.StoreOpenContext[*pgxpool.Pool], p *pgxpool.Pool) (*pgxpool.Pool, error) {
					return p, nil
				},
			)),
			want: "WithOpen is not supported",
		},
		{name: "empty template", opt: WithTemplate(fakeDSN, ""), want: "template name must not be empty"},
		{name: "invalid dsn", opt: WithTemplate("://nope", "tmpl"), want: "parse dsn"},
		{name: "nil migrator", opt: WithMigrator(fakeDSN, nil), want: "migrator must not be nil"},
		{
			name: "option on another store",
			opt:  dokime.WithStore[*pgxpool.Pool](nil, WithWarmCopies(1)),
			want: "pgxstore: WithWarmCopies: the option is for a pgx store",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := httpenv.New(handler, tc.opt)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected an error with %q, got %v", tc.want, err)
			}
		})
	}
}

func TestDatabaseFor_FindsStoreOfSession(t *testing.T) {
	// The connection hooks of the pools call databaseFor.
	t.Run("named store", func(t *testing.T) {
		env := newFakeEnv(t, newFakeStore(t, &fakeAdmin{}, dokime.WithName("replica")))
		env.Run(t, func(s *httpenv.Session) {
			pool := Pool(s, "replica")
			ts := &templateStore{cfg: templateConfig{name: "replica"}}
			ts.setDatabase(pool, "db-of-replica")
			got, err := ts.databaseFor(s.Context(), "own")
			if err != nil || got != "db-of-replica" {
				t.Fatalf("databaseFor = %q, %v, want db-of-replica", got, err)
			}
		})
	})

	t.Run("no session", func(t *testing.T) {
		ts := &templateStore{}
		got, err := ts.databaseFor(t.Context(), "own")
		if err != nil || got != "own" {
			t.Fatalf("databaseFor = %q, %v, want the database of the pool", got, err)
		}
	})

	t.Run("no session with a copy", func(t *testing.T) {
		ts := &templateStore{}
		ts.addCopy("own")
		ts.addCopy("own")
		ts.removeCopy("own")
		ctx := t.Context()
		_, err := ts.databaseFor(ctx, "own")
		if err == nil || !strings.Contains(err.Error(), "no dokime session") {
			t.Fatalf("error = %v, want an error while a copy exists", err)
		}
		if got, otherErr := ts.databaseFor(ctx, "other"); otherErr != nil || got != "other" {
			t.Fatalf("databaseFor of another pool = %q, %v, want that database", got, otherErr)
		}
		ts.removeCopy("own")
		if got, ownErr := ts.databaseFor(ctx, "own"); ownErr != nil || got != "own" {
			t.Fatalf("databaseFor after the last copy = %q, %v, want the database of the pool", got, ownErr)
		}
	})

	t.Run("session without the store", func(t *testing.T) {
		env := newFakeEnv(t)
		env.Run(t, func(s *httpenv.Session) {
			ts := &templateStore{cfg: templateConfig{name: "missing"}}
			_, err := ts.databaseFor(s.Context(), "own")
			if err == nil || !strings.Contains(err.Error(), `no pgx store "missing"`) {
				t.Fatalf("error = %v, want an error for a session without the store", err)
			}
		})
	})
}

func TestSQLMigrator_HashDependsOnStatements(t *testing.T) {
	a, _ := SQLMigrator("CREATE TABLE a (id int)").Hash()
	b, _ := SQLMigrator("CREATE TABLE b (id int)").Hash()
	a2, _ := SQLMigrator("CREATE TABLE a (id int)").Hash()
	if a == b || a != a2 {
		t.Fatalf("the hash must depend on the statements only: a=%s b=%s a2=%s", a, b, a2)
	}
	if n := templateName(a); !strings.HasPrefix(n, templatePrefix) || len(n) != len(templatePrefix)+16 {
		t.Fatalf("unexpected template name %q", n)
	}
}

func TestNewTemplateStore_MarksAdminConnection(t *testing.T) {
	// DropLeftoverCopies finds the databases of a test process that still
	// runs by the application_name of its connections.
	ts, err := newTemplateStore("postgres://u@h/app?application_name=app", "tmpl", templateConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if got := ts.adminCfg.RuntimeParams["application_name"]; got != runName() {
		t.Errorf("application_name of the maintenance connection: got %q, want %q", got, runName())
	}
	if got := ts.poolCfg.ConnConfig.RuntimeParams["application_name"]; got != "app" {
		t.Errorf("the pools of the sessions must keep application_name of the dsn, got %q", got)
	}
	if name := copyName(); !strings.HasPrefix(name, runName()+"_") {
		t.Errorf("the name of a database must start with the run name, got %q", name)
	}
}

func TestWithWarmCopies_TestTakesReadyCopy(t *testing.T) {
	admin := &lockedAdmin{}
	tc := templateConfig{warmCopies: 2}
	ts, err := newTemplateStore(fakeDSN, "warm_"+strings.ReplaceAll(t.Name(), "/", "_"), tc)
	if err != nil {
		t.Fatal(err)
	}
	ts.connectAdmin = func(context.Context) (dbAdmin, error) { return admin, nil }
	ts.warm.connect = ts.connectAdmin
	env := newFakeEnv(t, withTemplateStore(ts, nil))

	run := func(name string) {
		t.Run(name, func(t *testing.T) { env.Run(t, func(*httpenv.Session) {}) })
		ts.warm.wait()
	}

	// The first test creates its copy, because the pool is empty.
	run("first")
	if got := admin.count("create"); got != 3 {
		t.Fatalf("after the first test: %d copies, want the copy of the test and 2 ready copies", got)
	}
	ready := slices.Clone(ts.warm.ready)

	// The second test takes the oldest ready copy. The pool then fills again.
	run("second")
	if got := admin.count("create"); got != 4 {
		t.Fatalf("after the second test: %d copies, want 1 more ready copy", got)
	}
	if !slices.Contains(admin.dropped(), ready[0]) {
		t.Fatalf("the test must take and remove the ready copy %s, removed: %v", ready[0], admin.dropped())
	}
	if len(ts.warm.ready) != 2 || slices.Contains(ts.warm.ready, ready[0]) {
		t.Fatalf("ready copies: %v", ts.warm.ready)
	}
}

func TestWithWarmCopies_FailedCopyLeavesTestWithOwnCopy(t *testing.T) {
	admin := &lockedAdmin{}
	ts, err := newTemplateStore(fakeDSN, "warm_"+t.Name(), templateConfig{warmCopies: 1})
	if err != nil {
		t.Fatal(err)
	}
	ts.connectAdmin = func(context.Context) (dbAdmin, error) { return admin, nil }
	failing := &lockedAdmin{createErr: errors.New("no disk")}
	ts.warm.connect = func(context.Context) (dbAdmin, error) { return failing, nil }
	env := newFakeEnv(t, withTemplateStore(ts, nil))

	for _, name := range []string{"first", "second"} {
		t.Run(name, func(t *testing.T) { env.Run(t, func(*httpenv.Session) {}) })
		ts.warm.wait()
	}
	if len(ts.warm.ready) != 0 {
		t.Fatalf("ready copies: %v", ts.warm.ready)
	}
	if got := admin.count("create"); got != 2 {
		t.Fatalf("%d copies, want the own copy of each test", got)
	}
}

func TestWarmPoolFor_SharesPoolOfTemplate(t *testing.T) {
	key := warmKey("host", 5432, t.Name())
	first := warmPoolFor(key, t.Name(), 2, nil)
	if warmPoolFor(key, t.Name(), 9, nil) != first {
		t.Fatal("2 stores of a template must share 1 pool")
	}
	if warmPoolFor(warmKey("other", 5432, t.Name()), t.Name(), 2, nil) == first {
		t.Fatal("stores of 2 servers must not share a pool")
	}
}

func TestWithWarmCopies_NoCopiesWithoutOption(t *testing.T) {
	ts, err := newTemplateStore(fakeDSN, "tmpl", templateConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if ts.warm != nil {
		t.Fatal("a store without the option must have no pool")
	}
}

// lockedAdmin is a [dbAdmin] for the tests of the ready copies. The goroutine
// of the pool uses it together with the test.
type lockedAdmin struct {
	mu        sync.Mutex
	creates   []string
	drops     []string
	createErr error
}

func (a *lockedAdmin) createDatabase(_ context.Context, name, _ string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.createErr != nil {
		return a.createErr
	}
	a.creates = append(a.creates, name)
	return nil
}

func (a *lockedAdmin) dropDatabase(_ context.Context, name string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.drops = append(a.drops, name)
	return nil
}

func (a *lockedAdmin) count(string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.creates)
}

func (a *lockedAdmin) dropped() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.drops)
}

func (*lockedAdmin) templateState(context.Context, string) (bool, bool, error) {
	return true, true, nil
}
func (*lockedAdmin) markTemplate(context.Context, string) error { return nil }
func (*lockedAdmin) lock(context.Context, string) error         { return nil }
func (*lockedAdmin) unlock(context.Context, string) error       { return nil }
func (*lockedAdmin) close(context.Context) error                { return nil }

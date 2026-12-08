// This file contains Begin and Isolate, the SQL store for a test without a
// session.

package sqlstore

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/internal/txwrap"
)

// begun holds the state of each database from [Begin]. The cleanup of the
// test of Begin removes its entry.
//
//nolint:gochecknoglobals // Isolate finds the state of a *sql.DB from Begin.
var begun sync.Map // *sql.DB -> *begunDB

// begunDB is the state of a database from [Begin].
type begunDB struct {
	sp           txwrap.SavepointSQL
	noSavepoints bool

	mu sync.Mutex
	// tests holds the test of Begin and then the test of each open savepoint
	// of [Isolate]. The last test gets the failures of the statements.
	tests []testing.TB
}

// target returns the test that gets the failures of a statement with the
// given context.
func (b *begunDB) target(ctx context.Context) dokime.TestingT {
	if s, ok := dokime.SessionFromContext(ctx); ok {
		return dokime.CoreOf(s).Reporter()
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.tests[len(b.tests)-1]
}

// Begin opens a transaction on db and returns a *[sql.DB] that runs each
// statement in this transaction. When the test ends, Begin rolls back the
// transaction. The *[sql.DB] has the same limits as the database of a session
// of [WithDB]. A failure goes to t, or to the sub-test of the last [Isolate].
//
// Begin takes only the options of this package. Another option fails the
// test.
func Begin(t testing.TB, db *sql.DB, opts ...dokime.StoreOption) *sql.DB {
	t.Helper()
	if db == nil {
		t.Fatal("sqlstore: Begin: the database must not be nil")
	}
	cfg, err := beginConfig(opts)
	if err != nil {
		t.Fatal(err.Error())
	}
	b := &begunDB{noSavepoints: cfg.noSavepoints, tests: []testing.TB{t}}
	// Begin cannot tell a bubble, which must end without a timer, so it
	// closes the database at once.
	testDB, sp, err := wrapRoot(t, t.Cleanup, db, cfg, b.target, 0)
	if err != nil {
		t.Fatal(err.Error())
	}
	b.sp = sp
	begun.Store(testDB, b)
	t.Cleanup(func() { begun.Delete(testDB) })
	return testDB
}

// beginConfig returns the configuration of the options of [Begin]. Only the
// options of this package configure the transaction, so beginConfig rejects
// every other option.
func beginConfig(opts []dokime.StoreOption) (config, error) {
	var cfg config
	for _, opt := range opts {
		o, ok := opt.(option)
		if !ok {
			return cfg, fmt.Errorf("sqlstore: Begin: %T is not an option of package sqlstore", opt)
		}
		o.apply(&cfg)
	}
	return cfg, cfg.validate()
}

// Isolate opens a savepoint on a database from [Begin] for the sub-test t.
// When t ends, Isolate rolls back to the savepoint, so the next sub-test does
// not see the data of t. Call Isolate at the start of the sub-test. A sub-test
// without Isolate writes into the transaction of its parent.
//
// All savepoints are in 1 transaction, so the sub-tests that call Isolate must
// not run in parallel. If the savepoint of another sub-test is still open,
// Isolate fails the test and stops it.
func Isolate(t testing.TB, db *sql.DB) {
	t.Helper()
	v, ok := begun.Load(db)
	if !ok {
		t.Fatal("sqlstore: Isolate: the database is not from Begin, or the test of Begin ended")
	}
	b := v.(*begunDB) //nolint:errcheck // The map holds only *begunDB values.
	if b.noSavepoints {
		t.Fatal("sqlstore: Isolate: Begin got WithoutSavepoints, so the database has no savepoints")
	}
	if err := b.push(t); err != nil {
		t.Fatal(err.Error())
	}
	rollback, err := txwrap.Savepoint(context.Background(), db, b.sp)
	if err != nil {
		b.pop(t)
		t.Fatalf("sqlstore: Isolate: %s", err.Error())
	}
	t.Cleanup(func() {
		defer b.pop(t)
		// If the rollback fails, the later sub-tests can see the data of t.
		if rbErr := rollback(); rbErr != nil {
			t.Errorf("sqlstore: Isolate: savepoint rollback: %s", rbErr.Error())
		}
	})
}

// push adds the test of a new savepoint. The test must be a sub-test of the
// last test.
func (b *begunDB) push(t testing.TB) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	last := b.tests[len(b.tests)-1]
	if strings.HasPrefix(t.Name(), last.Name()+"/") {
		b.tests = append(b.tests, t)
		return nil
	}
	if len(b.tests) == 1 {
		return fmt.Errorf("sqlstore: Isolate: %s is not a sub-test of %s, the test of Begin", t.Name(), last.Name())
	}
	return fmt.Errorf("sqlstore: Isolate: the savepoint of %s is still open. "+
		"All savepoints are in 1 transaction, so the sub-tests that call Isolate must not run in parallel",
		last.Name())
}

// pop removes the test of a savepoint.
func (b *begunDB) pop(t testing.TB) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if i := slices.Index(b.tests, t); i > 0 {
		b.tests = slices.Delete(b.tests, i, i+1)
	}
}

package sqlstore_test

import (
	"database/sql"
	"slices"
	"strings"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/sqlstore"
)

func execDB(t *testing.T, db *sql.DB, query string) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), query); err != nil {
		t.Errorf("%s: %v", query, err)
	}
}

func TestIsolate_RollsBackSubTestToSavepoint(t *testing.T) {
	shared, log := openRecordingDB(t, "")
	t.Run("run", func(t *testing.T) {
		db := sqlstore.Begin(t, shared)
		execDB(t, db, "INSERT parent")
		t.Run("sub", func(t *testing.T) {
			sqlstore.Isolate(t, db)
			execDB(t, db, "INSERT child")
		})
		execDB(t, db, "INSERT parent2")
	})

	got := log.all()
	prev := -1
	for _, w := range []string{
		"BEGIN",
		"INSERT parent",
		"SAVEPOINT dokime_",
		"INSERT child",
		"ROLLBACK TO SAVEPOINT dokime_",
		"INSERT parent2",
	} {
		i := indexOf(got, w)
		if i <= prev {
			t.Fatalf("expected %q after position %d, got index %d in log: %v", w, prev, i, got)
		}
		prev = i
	}
	if last := got[len(got)-1]; last != "ROLLBACK" {
		t.Errorf("expected root transaction ROLLBACK last, got %q in %v", last, got)
	}
}

func TestBegin_OverlapFailsSubTestOfIsolate(t *testing.T) {
	var subFailed bool
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		shared, _ := openRecordingDB(t, "")
		db := sqlstore.Begin(t, shared)
		var sub *testing.T
		t.Run("sub", func(t *testing.T) {
			sub = t
			sqlstore.Isolate(t, db)
			ctx := t.Context()
			tx1, err := db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx1.Rollback()
			// The code ignores the error. The sub-test must still fail.
			_, _ = db.BeginTx(ctx, nil)
		})
		subFailed = sub.Failed()
	})

	if !failed || !subFailed {
		t.Fatalf("the overlap must fail the sub-test, failed=%v subFailed=%v", failed, subFailed)
	}
	if !strings.Contains(out, "cannot begin while another transaction is open") {
		t.Errorf("output must report the overlap, got:\n%s", out)
	}
}

func TestIsolate_FailsWhileSavepointOfSiblingIsOpen(t *testing.T) {
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		shared, _ := openRecordingDB(t, "")
		db := sqlstore.Begin(t, shared)
		opened, tried := make(chan struct{}), make(chan struct{})
		t.Run("group", func(t *testing.T) {
			t.Run("a", func(t *testing.T) {
				t.Parallel()
				sqlstore.Isolate(t, db)
				close(opened)
				<-tried
			})
			t.Run("b", func(t *testing.T) {
				t.Parallel()
				defer close(tried)
				<-opened
				sqlstore.Isolate(t, db)
			})
		})
	})

	if !failed {
		t.Fatal("parallel sub-tests with Isolate must fail")
	}
	if !strings.Contains(out, "the savepoint of dokimetest/group/a is still open") {
		t.Errorf("output must name the open savepoint, got:\n%s", out)
	}
}

func TestIsolate_RejectsInvalidUse(t *testing.T) {
	for _, tc := range []struct {
		name string
		fn   func(t *testing.T, shared *sql.DB)
		want string
	}{
		{"test of Begin", func(t *testing.T, shared *sql.DB) {
			sqlstore.Isolate(t, sqlstore.Begin(t, shared))
		}, "is not a sub-test of dokimetest, the test of Begin"},
		{"database without Begin", func(t *testing.T, shared *sql.DB) {
			sqlstore.Isolate(t, shared)
		}, "the database is not from Begin"},
		{"no savepoints", func(t *testing.T, shared *sql.DB) {
			db := sqlstore.Begin(t, shared, sqlstore.WithoutSavepoints())
			t.Run("sub", func(t *testing.T) { sqlstore.Isolate(t, db) })
		}, "the database has no savepoints"},
		{"option of another package", func(t *testing.T, shared *sql.DB) {
			sqlstore.Begin(t, shared, dokime.WithName("orders"))
		}, "is not an option of package sqlstore"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failed, out := dokimetest.FailedOutput(func(t *testing.T) {
				shared, _ := openRecordingDB(t, "")
				tc.fn(t, shared)
			})
			if !failed || !strings.Contains(out, tc.want) {
				t.Errorf("failed=%v, want a failure with %q, got:\n%s", failed, tc.want, out)
			}
		})
	}
}

func TestBegin_FailsWhenRootTransactionEndedEarly(t *testing.T) {
	// The driver rejects the rollback to the mark of the root transaction, as
	// a database does after the transaction ended. Other statements work.
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		shared, _ := openRecordingDB(t, "ROLLBACK TO SAVEPOINT sqlstore_root")
		execDB(t, sqlstore.Begin(t, shared), "INSERT a")
	})
	if !failed {
		t.Fatalf("expected the test to fail:\n%s", out)
	}
	if want := "the transaction of the test ended before the end of the test"; !strings.Contains(out, want) {
		t.Errorf("output does not contain %q:\n%s", want, out)
	}
}

func TestBegin_EndedRootTransactionNamesStatementsWithHiddenEffect(t *testing.T) {
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		shared, _ := openRecordingDB(t, "ROLLBACK TO SAVEPOINT sqlstore_root")
		db := sqlstore.Begin(t, shared)
		execDB(t, db, "INSERT a")
		execDB(t, db, "CALL archive_orders(1)")
		execDB(t, db, "/*!50001 CREATE TABLE hidden_ddl (id INT) */")
	})
	if !failed {
		t.Fatalf("expected the test to fail:\n%s", out)
	}
	for _, want := range []string{"CALL archive_orders(1)", "/*!50001 CREATE TABLE hidden_ddl (id INT) */"} {
		if !strings.Contains(out, want) {
			t.Errorf("output does not name %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "INSERT a") {
		t.Errorf("output names a statement without a hidden effect:\n%s", out)
	}
}

func TestBegin_EndedRootTransactionWithoutSuspectsSaysSo(t *testing.T) {
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		shared, _ := openRecordingDB(t, "ROLLBACK TO SAVEPOINT sqlstore_root")
		execDB(t, sqlstore.Begin(t, shared), "INSERT a")
	})
	if want := "The test called no procedure"; !failed || !strings.Contains(out, want) {
		t.Errorf("failed = %v, want a failure with %q:\n%s", failed, want, out)
	}
}

func TestBegin_PassesWhenDatabaseRejectsRootMark(t *testing.T) {
	shared, log := openRecordingDB(t, "sqlstore_root")
	t.Run("sub", func(t *testing.T) {
		execDB(t, sqlstore.Begin(t, shared), "INSERT a")
	})
	if got := log.all(); slices.Contains(got, "SELECT 1") {
		t.Errorf("the store checked a mark that the database rejected: %v", got)
	}
}

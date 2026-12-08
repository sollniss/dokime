package sqlstore_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/sqlstore"
)

// sqlServerSavepoint has the savepoint SQL of SQL Server, which rolls
// back to a savepoint with ROLLBACK TRANSACTION and has no release.
type sqlServerSavepoint struct{}

func (sqlServerSavepoint) Create(id string) string   { return "SAVE TRANSACTION " + id }
func (sqlServerSavepoint) Release(id string) string  { return "SELECT 1 /* release " + id + " */" }
func (sqlServerSavepoint) Rollback(id string) string { return "ROLLBACK TRANSACTION " + id }

// TestSQLSavepointDialectRollbackReachesTheDatabase checks that the store
// sends the rollback statement of a WithSavepointDialect to the database at the
// end of a sub-session.
func TestSQLSavepointDialectRollbackReachesTheDatabase(t *testing.T) {
	db, log := openRecordingDB(t, "")
	runInSubTest(t, func(s *httpenv.Session) {
		s.Run("sub", func(t *testing.T, child *httpenv.Session) {
			exec(t, child, "INSERT child")
		})
	}, sqlstore.WithDB(db, sqlstore.WithSavepointDialect(sqlServerSavepoint{})))

	joined := strings.Join(log.all(), " | ")
	if !strings.Contains(joined, "SAVE TRANSACTION dokime_") {
		t.Fatalf("the savepoint of the sub-session is missing, log: %s", joined)
	}
	if !strings.Contains(joined, "ROLLBACK TRANSACTION dokime_") {
		t.Errorf("the rollback of the sub-session never reached the database, so the "+
			"data of the sub-session stays, log: %s", joined)
	}
}

// TestSQLTransactionStatementAfterAnotherStatementFailsTest checks a string
// with a statement and then a COMMIT. The string fails the test and does not
// reach the database, as a string with a COMMIT and then another statement
// does.
func TestSQLTransactionStatementAfterAnotherStatementFailsTest(t *testing.T) {
	var log *recLog
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		var db *sql.DB
		db, log = openRecordingDB(t, "")
		httpenv.Run(t, nil, func(s *httpenv.Session) {
			_, _ = sqlstore.DB(s).ExecContext(t.Context(), "INSERT INTO t VALUES (1); COMMIT")
		}, sqlstore.WithDB(db))
	})
	if !failed {
		t.Errorf("a COMMIT after another statement must fail the test, output:\n%s", out)
	}
	for _, q := range log.all() {
		if strings.Contains(q, "COMMIT") && q != "COMMIT" {
			t.Errorf("the string with the COMMIT reached the database and ended the "+
				"transaction of the test: %q", q)
		}
	}
}

func TestSQLIsolationFailureAfterSubSessionEndFailsParent(t *testing.T) {
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		db, _ := openRecordingDB(t, "")
		httpenv.Run(t, nil, func(s *httpenv.Session) {
			var ended *httpenv.Session
			s.Run("a", func(_ *testing.T, c *httpenv.Session) { ended = c })
			late := context.WithoutCancel(ended.Context())
			_, _ = sqlstore.DB(s).ExecContext(late, "INSERT INTO t VALUES (1); COMMIT")
		}, sqlstore.WithDB(db))
	})
	if !failed || !strings.Contains(out, "COMMIT") {
		t.Errorf("the failure of the ended sub-session did not fail the parent, output:\n%s", out)
	}
}

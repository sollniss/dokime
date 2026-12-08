package sqlstore_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/sqlstore"
)

func TestDB_CloseInSubSessionKeepsSiblingsWorking(t *testing.T) {
	db, log := openRecordingDB(t, "")
	runInSubTest(t, func(s *httpenv.Session) {
		s.Run("closes", func(t *testing.T, s *httpenv.Session) {
			exec(t, s, "INSERT first")
			// An application closes its database when it stops.
			if err := sqlstore.DB(s).Close(); err != nil {
				t.Fatal(err)
			}
		})
		s.Run("sibling", func(t *testing.T, s *httpenv.Session) {
			exec(t, s, "INSERT second")
		})
		exec(t, s, "INSERT parent")
	}, sqlstore.WithDB(db))

	assertOrder(t, log.all(), "INSERT first", "ROLLBACK TO SAVEPOINT dokime_",
		"INSERT second", "ROLLBACK TO SAVEPOINT dokime_", "INSERT parent", "ROLLBACK")
}

func TestDB_CloseInTestDoesNotEndTheTransaction(t *testing.T) {
	db, log := openRecordingDB(t, "")
	runInSubTest(t, func(s *httpenv.Session) {
		exec(t, s, "INSERT first")
		if err := sqlstore.DB(s).Close(); err != nil {
			t.Fatal(err)
		}
	}, sqlstore.WithDB(db))

	assertOrder(t, log.all(), "BEGIN", "INSERT first", "ROLLBACK")
}

func TestDB_CloseOfRootKeepsSubSessionsWorking(t *testing.T) {
	db, log := openRecordingDB(t, "")
	runInSubTest(t, func(s *httpenv.Session) {
		if err := sqlstore.DB(s).Close(); err != nil {
			t.Fatal(err)
		}
		s.Run("sub", func(t *testing.T, s *httpenv.Session) {
			exec(t, s, "INSERT in-sub")
		})
	}, sqlstore.WithDB(db))

	assertOrder(t, log.all(), "SAVEPOINT dokime_", "INSERT in-sub", "ROLLBACK TO SAVEPOINT dokime_", "ROLLBACK")
}

func TestDB_StatementAfterTestNamesTheTest(t *testing.T) {
	db, _ := openRecordingDB(t, "")
	var leaked *sql.DB
	t.Run("owner", func(t *testing.T) {
		httpenv.Run(t, nil, func(s *httpenv.Session) {
			leaked = sqlstore.DB(s)
		}, sqlstore.WithDB(db))
	})

	// A goroutine of the application runs a statement after the test.
	_, err := leaked.ExecContext(
		context.Background(), //nolint:usetesting // The application runs it after the test.
		"INSERT late",
	)
	if err == nil || !strings.Contains(err.Error(), "the test "+t.Name()+"/owner ended") {
		t.Errorf("statement after the test: %v, want an error that names the test", err)
	}
}

func TestDB_StatementAfterSubSessionNamesTheSubSession(t *testing.T) {
	db, _ := openRecordingDB(t, "")
	runInSubTest(t, func(s *httpenv.Session) {
		var leaked *sql.DB
		s.Run("sub", func(_ *testing.T, s *httpenv.Session) {
			leaked = sqlstore.DB(s)
		})
		_, err := leaked.ExecContext(
			context.Background(), //nolint:usetesting // The application runs it after the sub-session.
			"INSERT late",
		)
		if err == nil || !strings.Contains(err.Error(), "/run/sub ended") {
			t.Errorf("statement after the sub-session: %v, want an error that names the sub-session", err)
		}
		exec(t, s, "INSERT parent") // The database of the test still works.
	}, sqlstore.WithDB(db))
}

func TestDB_BubbleClosesAtOnce(t *testing.T) {
	db, _ := openRecordingDB(t, "")
	env, err := httpenv.New(nil, sqlstore.WithDB(db))
	if err != nil {
		t.Fatal(err)
	}
	var leaked *sql.DB
	t.Run("bubble", func(t *testing.T) {
		env.RunInBubble(t, func(s *httpenv.Session) {
			leaked = sqlstore.DB(s)
		})
	})
	// The bubble ended without a timer, so the database already closed.
	err = leaked.PingContext(t.Context())
	if err == nil || !strings.Contains(err.Error(), "database is closed") {
		t.Errorf("ping after the bubble: %v, want sql: database is closed", err)
	}
}

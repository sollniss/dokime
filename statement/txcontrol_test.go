package statement_test

import (
	"slices"
	"testing"

	"github.com/sollniss/dokime/statement"
	"github.com/sollniss/dokime/statement/sqlscan"
)

func TestSQLDialect_TxControl(t *testing.T) {
	for _, tc := range []struct {
		sql     string
		dialect *statement.SQLDialect
		want    statement.TxControl
	}{
		{sql: "BEGIN", want: statement.TxControl{Effect: statement.TxBegin}},
		{sql: "  begin isolation level serializable", want: statement.TxControl{Effect: statement.TxBegin}},
		{sql: "START TRANSACTION READ ONLY", want: statement.TxControl{Effect: statement.TxBegin}},
		{sql: "BEGIN IMMEDIATE TRANSACTION", dialect: statement.SQLite, want: statement.TxControl{Effect: statement.TxBegin}},
		{sql: "BEGIN DEFERRED", dialect: statement.SQLite, want: statement.TxControl{Effect: statement.TxBegin}},
		{sql: "BEGIN TRAN t1", dialect: statement.GenericSQL, want: statement.TxControl{Effect: statement.TxBegin}},
		{sql: "BEGIN WORK", dialect: statement.MySQL, want: statement.TxControl{Effect: statement.TxBegin}},
		{sql: "BEGIN READ ONLY", want: statement.TxControl{Effect: statement.TxBegin}},
		{sql: "BEGIN NOT DEFERRABLE", want: statement.TxControl{Effect: statement.TxBegin}},
		{sql: "BEGIN; SELECT 1", want: statement.TxControl{Effect: statement.TxBegin, More: true}},
		{sql: "BEGIN TRY SELECT 1 END TRY", dialect: statement.GenericSQL, want: statement.TxControl{}},
		{sql: "BEGIN NOT ATOMIC SELECT 1; END", dialect: statement.MySQL, want: statement.TxControl{}},
		{sql: "-- comment\n/* block /* nested */ */ COMMIT", want: statement.TxControl{Effect: statement.TxCommit}},
		{sql: "commit work", want: statement.TxControl{Effect: statement.TxCommit}},
		{sql: "END", want: statement.TxControl{Effect: statement.TxCommit}},
		{sql: "COMMIT AND CHAIN", want: statement.TxControl{Effect: statement.TxCommit, Chain: true}},
		{sql: "COMMIT AND NO CHAIN", want: statement.TxControl{Effect: statement.TxCommit}},
		{sql: "COMMIT AND CHAIN NO RELEASE", dialect: statement.MySQL, want: statement.TxControl{Effect: statement.TxCommit, Chain: true}},
		{sql: "COMMIT WORK AND CHAIN NO RELEASE", dialect: statement.MySQL, want: statement.TxControl{Effect: statement.TxCommit, Chain: true}},
		{sql: "ROLLBACK AND CHAIN NO RELEASE", dialect: statement.MySQL, want: statement.TxControl{Effect: statement.TxRollback, Chain: true}},
		{sql: "ROLLBACK", want: statement.TxControl{Effect: statement.TxRollback}},
		{sql: "ABORT", want: statement.TxControl{Effect: statement.TxRollback}},
		{sql: "ROLLBACK AND CHAIN", want: statement.TxControl{Effect: statement.TxRollback, Chain: true}},
		{sql: "ROLLBACK TO SAVEPOINT sp", want: statement.TxControl{Effect: statement.TxRollbackTo}},
		{sql: "ROLLBACK TRANSACTION TO sp", want: statement.TxControl{Effect: statement.TxRollbackTo}},
		{sql: "SAVEPOINT sp", want: statement.TxControl{Effect: statement.TxSavepoint}},
		{sql: "RELEASE SAVEPOINT sp", want: statement.TxControl{Effect: statement.TxRelease}},
		{sql: "COMMIT PREPARED 'x'", want: statement.TxControl{}},
		{sql: "PREPARE TRANSACTION 'x'", want: statement.TxControl{Effect: statement.TxImplicitCommit}},
		{sql: "PREPARE stmt FROM 'SELECT 1'", dialect: statement.MySQL, want: statement.TxControl{}},
		{sql: "COMMIT;", want: statement.TxControl{Effect: statement.TxCommit}},
		{sql: "COMMIT; -- done", want: statement.TxControl{Effect: statement.TxCommit}},
		{sql: "COMMIT; INSERT INTO t VALUES (1)", want: statement.TxControl{Effect: statement.TxCommit, More: true}},
		{sql: "SELECT 'BEGIN'", want: statement.TxControl{}},
		{sql: "ſtart transaction", want: statement.TxControl{}},
		{sql: " COMMIT", want: statement.TxControl{}},
		{sql: "START REPLICA", want: statement.TxControl{}},
		{sql: "START REPLICA", dialect: statement.MySQL, want: statement.TxControl{Effect: statement.TxImplicitCommit}},
		{sql: "CREATE TABLE t (n int)", want: statement.TxControl{}},
		{sql: "CREATE TABLE t (n int)", dialect: statement.MySQL, want: statement.TxControl{Effect: statement.TxImplicitCommit}},
		{sql: "CREATE TEMPORARY TABLE t (n int)", dialect: statement.MySQL, want: statement.TxControl{}},
		{sql: "DROP TEMPORARY TABLE t", dialect: statement.MySQL, want: statement.TxControl{}},
		{sql: "# note\nTRUNCATE t", dialect: statement.MySQL, want: statement.TxControl{Effect: statement.TxImplicitCommit}},
		{sql: "LOCK TABLES t WRITE", dialect: statement.MySQL, want: statement.TxControl{Effect: statement.TxImplicitCommit}},
		{sql: "SET autocommit=1", dialect: statement.MySQL, want: statement.TxControl{Effect: statement.TxImplicitCommit}},
		{sql: "SET SESSION autocommit = ON", dialect: statement.MySQL, want: statement.TxControl{Effect: statement.TxImplicitCommit}},
		{sql: "SET @@session.autocommit := true", dialect: statement.MySQL, want: statement.TxControl{Effect: statement.TxImplicitCommit}},
		{sql: "SET autocommit = 0", dialect: statement.MySQL, want: statement.TxControl{}},
		{sql: "SET search_path = app", dialect: statement.MySQL, want: statement.TxControl{}},
		{sql: "INSERT INTO t VALUES (1)", dialect: statement.MySQL, want: statement.TxControl{}},
	} {
		d := tc.dialect
		if d == nil {
			d = statement.Postgres
		}
		if got := d.TxControl(tc.sql); got != tc.want {
			t.Errorf("%s.TxControl(%q) = %+v, want %+v", d.Name, tc.sql, got, tc.want)
		}
	}
}

func TestSQLDialect_ClassifySetsTxEffect(t *testing.T) {
	st := statement.Postgres.Classify(statement.Input{Text: "COMMIT AND CHAIN"})
	if st.TxEffect != statement.TxCommit || !st.TxChain || st.Kind != statement.Tx {
		t.Errorf("COMMIT AND CHAIN: %+v", st)
	}
	st = statement.MySQL.Classify(statement.Input{Text: "CREATE TABLE t (n int)"})
	if st.TxEffect != statement.TxImplicitCommit || st.Kind != statement.DDL {
		t.Errorf("CREATE TABLE on statement.MySQL: %+v", st)
	}
	st = statement.Postgres.Classify(statement.Input{Text: "CREATE TABLE t (n int)"})
	if st.TxEffect != statement.TxNone {
		t.Errorf("CREATE TABLE on statement.Postgres: %+v", st)
	}
}

func TestSQLDialect_ImplicitCommitReadsHead(t *testing.T) {
	var first string
	var words []string
	d := &statement.SQLDialect{
		Name:   "custom",
		Syntax: sqlscan.Generic,
		ImplicitCommit: func(h *statement.SQLHead) bool {
			first, words = h.First(), h.Words()
			return sqlscan.WordIs(h.First(), "VACUUM")
		},
	}
	if got := d.TxControl("-- note\nvacuum full t; SELECT 1"); got.Effect != statement.TxImplicitCommit || !got.More {
		t.Errorf("TxControl = %+v, want an implicit commit with more statements", got)
	}
	if first != "vacuum" {
		t.Errorf("First() = %q, want the word as it is in the text", first)
	}
	if want := []string{"VACUUM", "FULL", "T"}; !slices.Equal(words, want) {
		t.Errorf("Words() = %q, want %q", words, want)
	}
	if got := d.TxControl("SELECT 1"); got.Effect != statement.TxNone {
		t.Errorf("TxControl(SELECT 1) = %+v, want no effect", got)
	}
}

func TestSQLDialect_TxControlDoesNotAllocate(t *testing.T) {
	for _, d := range []*statement.SQLDialect{statement.Postgres, statement.SQLite, statement.GenericSQL} {
		if n := testing.AllocsPerRun(100, func() { d.TxControl("SELECT id FROM users WHERE id = $1") }); n != 0 {
			t.Errorf("%s: %v allocations for a statement without transaction control", d.Name, n)
		}
	}
}

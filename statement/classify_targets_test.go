package statement_test

import (
	"slices"
	"testing"

	"github.com/sollniss/dokime/statement"
)

// TestSQLDialect_SelectIntoTempTableTargetsTheNewTable checks that the words
// TEMP, TEMPORARY, UNLOGGED, and TABLE after the INTO of a SELECT are not the
// name of the new table. A table with the name "temp" stays a table.
func TestSQLDialect_SelectIntoTempTableTargetsTheNewTable(t *testing.T) {
	for _, tc := range []struct {
		sql     string
		targets []string
	}{
		{"SELECT * INTO TEMP t2 FROM t", []string{"t2", "t"}},
		{"SELECT * INTO TEMPORARY TABLE t2 FROM t", []string{"t2", "t"}},
		{"SELECT * INTO UNLOGGED t2 FROM t", []string{"t2", "t"}},
		{"INSERT INTO temp VALUES (1)", []string{"temp"}},
		{"INSERT INTO temp (a) VALUES (1)", []string{"temp"}},
		{"SELECT * FROM temp", []string{"temp"}},
	} {
		if st := statement.Postgres.Classify(statement.Input{Text: tc.sql}); !slices.Equal(st.Targets, tc.targets) {
			t.Errorf("%q: targets = %q, want %q", tc.sql, st.Targets, tc.targets)
		}
	}
	st := statement.Postgres.Classify(statement.Input{Text: "SELECT a INTO TEMP t2 FROM t"})
	if st.Kind != statement.DDL {
		t.Errorf("SELECT INTO: kind = %s, want %s", st.Kind, statement.DDL)
	}
}

// TestSQLDialect_MySQLAutocommitAfterOtherAssignmentsCommits checks that a SET
// that turns on the autocommit mode after other assignments commits
// implicitly, as in MySQL.
func TestSQLDialect_MySQLAutocommitAfterOtherAssignmentsCommits(t *testing.T) {
	sql := "SET @a = 1, @b = 2, @c = 3, autocommit = 1"
	if got := statement.MySQL.TxControl(sql); got.Effect != statement.TxImplicitCommit {
		t.Errorf("%q: effect = %s, want %s", sql, got.Effect, statement.TxImplicitCommit)
	}
}

// TestSQLDialect_WithClauseOfInsertQueryIsNoTable checks that the names of a
// WITH clause in the query of an INSERT are not tables. Other uses of WITH
// define no names.
func TestSQLDialect_WithClauseOfInsertQueryIsNoTable(t *testing.T) {
	for _, tc := range []struct {
		sql     string
		targets []string
	}{
		{"INSERT INTO t (a) WITH x AS (SELECT a FROM src) SELECT a FROM x", []string{"t", "src"}},
		{"INSERT INTO t WITH RECURSIVE x (n) AS (SELECT 1) SELECT n FROM x", []string{"t"}},
		{"SELECT CAST(a AS timestamp with time zone) FROM zone", []string{"zone"}},
	} {
		if st := statement.Postgres.Classify(statement.Input{Text: tc.sql}); !slices.Equal(st.Targets, tc.targets) {
			t.Errorf("%q: targets = %q, want %q", tc.sql, st.Targets, tc.targets)
		}
	}
}

package sqlstore

import (
	"errors"
	"strings"
	"testing"

	"github.com/sollniss/dokime/statement/sqlscan"
)

func TestRootSuspects_NamesFailedStatementsWithTheirErrors(t *testing.T) {
	r := &rootSuspects{syn: sqlscan.MySQL}
	r.observe("INSERT INTO t VALUES (1)", nil)
	r.observe("UPDATE t SET n = 1", errors.New("Deadlock found when trying to get lock"))
	got := r.describe()
	if !strings.Contains(got, "UPDATE t SET n = 1\n    error: Deadlock found") {
		t.Errorf("describe() does not name the failed statement with its error:\n%s", got)
	}
	if strings.Contains(got, "INSERT") {
		t.Errorf("describe() names a statement that ran without an error:\n%s", got)
	}
}

func TestRootSuspects_KeepsFirstStatementsAndCountsTheRest(t *testing.T) {
	r := &rootSuspects{syn: sqlscan.MySQL}
	for _, q := range []string{"CALL p1()", "call p2()", "EXEC p3", "EXECUTE s", "CALL p5()", "CALL p6()", "CALL p7()"} {
		r.observe(q, nil)
	}
	got := r.describe()
	if !strings.Contains(got, "CALL p5()") || strings.Contains(got, "CALL p6()") {
		t.Errorf("describe() must name the first %d statements only:\n%s", maxSuspects, got)
	}
	if !strings.Contains(got, "and 2 more") {
		t.Errorf("describe() must count the other statements:\n%s", got)
	}
}

func TestShortStatement_PutsTextOnOneLineAndCutsAtRune(t *testing.T) {
	if got := shortStatement("SELECT 1\n\t FROM t"); got != "SELECT 1 FROM t" {
		t.Errorf("shortStatement = %q, want the text on 1 line", got)
	}
	long := "SELECT '" + strings.Repeat("ä", maxSuspectText) + "'"
	got := shortStatement(long)
	if !strings.HasSuffix(got, "…") || len(got) > maxSuspectText+len("…") {
		t.Errorf("shortStatement of %d bytes = %d bytes, want at most %d and an ellipsis",
			len(long), len(got), maxSuspectText)
	}
	if !strings.HasSuffix(strings.TrimSuffix(got, "…"), "ä") {
		t.Errorf("shortStatement cut inside a rune: %q", got[len(got)-8:])
	}
}

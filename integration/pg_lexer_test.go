package integration_test

import (
	"slices"
	"strings"
	"testing"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"

	"github.com/sollniss/dokime/statement"
	"github.com/sollniss/dokime/statement/sqlscan"
)

// The tests in this file compare the SQL reading of dokime with the scanner
// and the parser of Postgres itself, from go-pgquery. go-pgquery runs the
// parser of Postgres in WebAssembly, so the comparison needs no cgo. Only this
// test module depends on it.

// pgSemicolons returns the positions of the semicolons that end statements,
// from the scanner of Postgres. It returns false for text that the scanner
// rejects.
func pgSemicolons(sql string) ([]int, bool) {
	res, err := pgquery.Scan(sql)
	if err != nil {
		return nil, false
	}
	var out []int
	for _, tok := range res.GetTokens() {
		if tok.GetToken() == pg_query.Token_ASCII_59 {
			out = append(out, int(tok.GetStart()))
		}
	}
	return out, true
}

// dokimeSemicolons returns the same positions from [sqlscan].
func dokimeSemicolons(sql string) ([]int, bool) {
	var out []int
	for i := 0; i < len(sql); {
		tok, ok := sqlscan.Next(sql, i, sqlscan.Postgres)
		if !ok {
			return nil, false
		}
		if tok.Kind == sqlscan.Punct && sql[i] == ';' {
			out = append(out, i)
		}
		i = tok.End
	}
	return out, true
}

// checkSemicolons compares the semicolons for text that both scanners accept.
func checkSemicolons(t *testing.T, sql string) {
	t.Helper()
	// libpg_query reads the text as a C string, which ends at a NUL byte.
	// Postgres never gets a NUL byte in SQL text, so such text is no case.
	if strings.ContainsRune(sql, 0) {
		return
	}
	want, ok := pgSemicolons(sql)
	if !ok {
		return
	}
	got, ok := dokimeSemicolons(sql)
	if !ok {
		t.Errorf("sqlscan rejects %q, which Postgres scans", sql)
		return
	}
	if !slices.Equal(got, want) {
		t.Errorf("semicolons of %q: sqlscan %v, Postgres %v", sql, got, want)
	}
}

//nolint:gochecknoglobals // A read-only table.
var pgLexerSeeds = []string{
	"SELECT 1; SELECT 2", "SELECT 'a;b'; SELECT 2", "SELECT 'a''b;'; SELECT 2",
	"SELECT $$a;b$$; SELECT $t$;$t$", "SELECT $a$ $b$ ; $a$;", "SELECT E'it\\'s;'; SELECT 2",
	"SELECT 'it\\'; SELECT 2", "SELECT U&'a;b'; SELECT 2", `SELECT "a;""b"; SELECT 2`,
	"/* a /* b; */ c; */ SELECT 1; SELECT 2", "-- x;y\nSELECT 1;", "SELECT a$b; SELECT $1;",
	"SELECT 1$$x$$;", "SELECT x::text; SELECT 2", "SELECT b'101'; SELECT x'1f';",
	"CREATE FUNCTION f() RETURNS int LANGUAGE sql BEGIN ATOMIC SELECT 1; SELECT 2; END; SELECT 3",
	"SELECT ARRAY[';']; SELECT 2", "SELECT 'a' 'b'; SELECT 2", "SELECT ſtart; SELECT 2",
	"SELECT  x; SELECT 2", "SELECT 1e10; SELECT .5;", "SELECT 1/*;*/; SELECT 2",
	// A case from the fuzz test: a $ after a number starts a dollar-quoted string.
	"0$$ $$", "SELECT 0$$;$$;",
	// A case from the fuzz test: a carriage return character ends a line comment.
	"--\r;", "SELECT 1 -- x\r; SELECT 2",
}

func TestSQLScan_SemicolonsMatchPostgres(t *testing.T) {
	t.Parallel()
	for _, sql := range pgLexerSeeds {
		checkSemicolons(t, sql)
	}
}

// FuzzSQLScan_SemicolonsMatchPostgres compares the semicolons for any text.
// go test runs the seeds. Run it with -fuzz to search for differences.
func FuzzSQLScan_SemicolonsMatchPostgres(f *testing.F) {
	for _, sql := range pgLexerSeeds {
		f.Add(sql)
	}
	f.Fuzz(checkSemicolons)
}

// pgTxEffect returns the effect of the text from the parse tree of
// Postgres. If the first statement has no effect, Later is the effect of the
// first later statement that begins or ends a transaction.
func pgTxEffect(t *testing.T, sql string) (statement.TxControl, bool) {
	t.Helper()
	tree, err := pgquery.Parse(sql)
	if err != nil || len(tree.GetStmts()) == 0 {
		return statement.TxControl{}, false
	}
	stmts := tree.GetStmts()
	var ctl statement.TxControl
	ctl.Effect, ctl.Chain = pgStmtEffect(stmts[0].GetStmt().GetTransactionStmt())
	if ctl.Effect != statement.TxNone {
		ctl.More = len(stmts) > 1
		return ctl, true
	}
	for _, stmt := range stmts[1:] {
		if e, _ := pgStmtEffect(stmt.GetStmt().GetTransactionStmt()); e == statement.TxBegin || e.Ends() {
			ctl.Later = e
			break
		}
	}
	return ctl, true
}

// pgStmtEffect returns the effect of 1 statement of the parse tree. ts is nil
// for a statement that is not a transaction statement.
func pgStmtEffect(ts *pg_query.TransactionStmt) (effect statement.TxEffect, chain bool) {
	switch ts.GetKind() {
	case pg_query.TransactionStmtKind_TRANS_STMT_BEGIN, pg_query.TransactionStmtKind_TRANS_STMT_START:
		return statement.TxBegin, false
	case pg_query.TransactionStmtKind_TRANS_STMT_COMMIT:
		return statement.TxCommit, ts.GetChain()
	case pg_query.TransactionStmtKind_TRANS_STMT_ROLLBACK:
		return statement.TxRollback, ts.GetChain()
	case pg_query.TransactionStmtKind_TRANS_STMT_SAVEPOINT:
		return statement.TxSavepoint, false
	case pg_query.TransactionStmtKind_TRANS_STMT_RELEASE:
		return statement.TxRelease, false
	case pg_query.TransactionStmtKind_TRANS_STMT_ROLLBACK_TO:
		return statement.TxRollbackTo, false
	case pg_query.TransactionStmtKind_TRANS_STMT_PREPARE:
		return statement.TxImplicitCommit, false
	case pg_query.TransactionStmtKind_TRANS_STMT_COMMIT_PREPARED,
		pg_query.TransactionStmtKind_TRANS_STMT_ROLLBACK_PREPARED,
		pg_query.TransactionStmtKind_TRANSACTION_STMT_KIND_UNDEFINED:
		// The prepared transactions are of another session. Without a
		// TransactionStmt, the kind is undefined.
		return statement.TxNone, false
	default:
		return statement.TxNone, false
	}
}

func TestStatement_TxControlMatchesPostgres(t *testing.T) {
	t.Parallel()
	for _, sql := range pgTxSeeds {
		want, ok := pgTxEffect(t, sql)
		if !ok {
			t.Errorf("Postgres does not parse %q", sql)
			continue
		}
		if got := statement.Postgres.TxControl(sql); got != want {
			t.Errorf("TxControl(%q) = %+v, Postgres %+v", sql, got, want)
		}
	}
}

// FuzzStatement_TxControlMatchesPostgres compares the effect for any text
// that Postgres parses. go test runs the seeds. Run it with -fuzz to search for
// differences.
func FuzzStatement_TxControlMatchesPostgres(f *testing.F) {
	for _, sql := range pgTxSeeds {
		f.Add(sql)
	}
	f.Fuzz(func(t *testing.T, sql string) {
		if strings.ContainsRune(sql, 0) {
			return
		}
		want, ok := pgTxEffect(t, sql)
		if !ok {
			return
		}
		if got := statement.Postgres.TxControl(sql); got != want {
			t.Errorf("TxControl(%q) = %+v, Postgres %+v", sql, got, want)
		}
	})
}

//nolint:gochecknoglobals // A read-only table.
var pgTxSeeds = []string{
	"BEGIN", "begin work", "BEGIN TRANSACTION ISOLATION LEVEL READ COMMITTED",
	"START TRANSACTION READ ONLY", "start transaction isolation level serializable, read only",
	"COMMIT", "COMMIT WORK", "commit transaction", "END", "END TRANSACTION", "ABORT",
	"ROLLBACK", "ROLLBACK WORK AND CHAIN", "COMMIT AND CHAIN", "COMMIT AND NO CHAIN",
	"ABORT AND CHAIN", "END AND CHAIN", "COMMIT/*x*/AND/*y*/CHAIN",
	"ROLLBACK TO SAVEPOINT a", "ROLLBACK TO a", "ROLLBACK TRANSACTION TO SAVEPOINT a",
	"RELEASE a", "RELEASE SAVEPOINT a", "SAVEPOINT a", "PREPARE TRANSACTION 'x'",
	"COMMIT PREPARED 'x'", "ROLLBACK PREPARED 'x'", "/* c */ BEGIN", "-- c\nCOMMIT",
	"SELECT 1", "WITH x AS (SELECT 1) SELECT * FROM x", "BEGIN; SELECT 1", "COMMIT; SELECT 1",
	"COMMIT;", "SELECT 'BEGIN'", "begin -- note\n", "PREPARE p AS SELECT 1",
	// A case from the fuzz test: the vertical tab character is a space.
	"\vRELEASE A",
	// A case from the fuzz test: Postgres ignores an empty statement.
	"BEGIN;;", "COMMIT; ; -- x\n;", ";BEGIN", " ; -- x\n;COMMIT AND CHAIN; SELECT 1",
	// A transaction statement after another statement.
	"SELECT 1; COMMIT", "SELECT 1; SELECT 2; BEGIN; COMMIT", "INSERT INTO t VALUES (1); ROLLBACK AND CHAIN",
	"SELECT 1; SAVEPOINT a", "SELECT 'a; COMMIT'; SELECT 2", "SELECT 1; PREPARE TRANSACTION 'x'",
	"CREATE FUNCTION f() RETURNS int LANGUAGE sql BEGIN ATOMIC SELECT 1; SELECT 2; END",
}

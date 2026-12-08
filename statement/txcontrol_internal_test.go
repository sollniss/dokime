package statement

import (
	"strings"
	"testing"

	"github.com/sollniss/dokime/statement/sqlscan"
)

// txControlReference is the direct implementation of TxControl. It has no
// cache, and it calls FirstStatement for each text. FuzzTxControl compares TxControl
// with it.
func txControlReference(d *SQLDialect, text string) TxControl {
	ctl := firstControlReference(d, text)
	if ctl.Effect == TxNone {
		ctl.Later = laterEffectReference(d, text)
	}
	return ctl
}

// laterEffectReference is the direct implementation of laterEffect. It reads
// the words of the text from each token.
func laterEffectReference(d *SQLDialect, text string) TxEffect {
	var s laterScanReference
	for i := 0; i < len(text); {
		tok, ok := sqlscan.Next(text, i, d.Syntax)
		if !ok {
			return TxNone
		}
		i = tok.End
		if tok.Blank() {
			continue
		}
		atStart, afterDot := s.start, s.dot
		s.start = tok.Text(text) == ";"
		s.dot = tok.Text(text) == "."
		if tok.Kind == sqlscan.Word && !afterDot {
			if e := s.word(d, text[tok.Start:], atStart); e != TxNone {
				return e
			}
		}
	}
	return TxNone
}

// laterScanReference is the state of laterEffectReference.
type laterScanReference struct{ start, dot, block, blockEnd bool }

// word is the direct implementation of wordEffect. rest starts with the word.
func (s *laterScanReference) word(d *SQLDialect, rest string, atStart bool) TxEffect {
	words := sqlscan.Words(rest, d.Syntax, len(rest))
	head := words[:min(len(words), txControlWordLimit)]
	switch {
	case atStart && (words[0] != "END" || !s.blockEnd):
		if e := firstControlReference(d, rest).Effect; e == TxBegin || e.Ends() {
			return e
		}
	case s.block && words[0] != "END":
		if e, _ := baseTxEffect(head, true); e == TxBegin || e.Ends() {
			return e
		}
	}
	s.block = s.block || (words[0] == "BEGIN" && beginsBlock(words))
	s.blockEnd = s.blockEnd || s.block || words[0] == "CASE"
	return TxNone
}

// firstControlReference is txControlReference without Later.
func firstControlReference(d *SQLDialect, text string) TxControl {
	syn := d.Syntax
	first := sqlscan.FirstWord(text, syn)
	if first == "" || (!isTxWord(first) && d.ImplicitCommit == nil) {
		return TxControl{}
	}
	stmt, rest, ok := sqlscan.FirstStatement(text, syn)
	words := sqlscan.Words(stmt, syn, txControlWordLimit)
	var ctl TxControl
	if isTxWord(first) {
		ctl.Effect, ctl.Chain = baseTxEffect(words, syn.BlockBodies)
	}
	// The head has all its values, so it reads nothing from the text.
	head := &SQLHead{
		text: text, syn: syn, first: first,
		stmt: stmt, rest: rest, found: ok, split: true, words: words,
	}
	if ctl.Effect == TxNone && d.ImplicitCommit != nil && d.ImplicitCommit(head) {
		ctl.Effect = TxImplicitCommit
	}
	if ctl.Effect != TxNone {
		ctl.More = ok && sqlscan.HasStatement(rest, syn)
	}
	return ctl
}

// txControlSeeds returns the seed inputs of FuzzTxControl. go test runs
// these seeds also without -fuzz.
func txControlSeeds() []string {
	return []string{
		"",
		"SELECT 1",
		"BEGIN",
		"begin; SELECT 1",
		"COMMIT AND CHAIN",
		"ROLLBACK AND NO CHAIN; ",
		"START TRANSACTION READ ONLY",
		"SAVEPOINT a; RELEASE a",
		"ROLLBACK TO SAVEPOINT a",
		"CREATE TABLE t (id int)",
		"CREATE TEMPORARY TABLE t (id int); SELECT 1",
		"SET autocommit = 1",
		"SET AUTOCOMMIT=ON; SELECT 1",
		"set names utf8",
		"PREPARE TRANSACTION 'x'",
		"/* c */ COMMIT -- c\n",
		"END; END",
		"'BEGIN'",
		"\"COMMIT\"",
		"DROP TABLE x;\n-- only a comment",
		"ALTER TABLE t ADD c int; COMMIT",
		"INSERT INTO t VALUES (1); COMMIT",
		"SELECT 'a;b'; BEGIN",
		"SELECT 1; SAVEPOINT a",
		"0;END",
		"CREATE FUNCTION f() RETURNS int BEGIN ATOMIC SELECT 1; END",
		"TRUNCATE t",
		"CREATE TRIGGER tr AFTER INSERT ON t BEGIN UPDATE u SET n = 1; END",
		"BEGIN TRY INSERT INTO t VALUES (1); END TRY",
		"BEGIN TRANSACTION; SELECT 1",
		"SELECT 1; BEGIN x; END",
		"!BEGIN 0;END",
		"CREATE FUNCTION A(); END",
		"CREATE PROCEDURE p() SELECT 1; END",
		"CREATE TRIGGER tr AFTER INSERT ON t BEGIN DELETE FROM u; END; COMMIT",
		"BEGIN IF x THEN SELECT 1; END IF; END; ROLLBACK",
		"BEGIN SELECT CASE WHEN 1 THEN 2 END; CASE x WHEN 1 THEN SELECT 1; END CASE; END; COMMIT",
		"BEGIN TRY BEGIN TRANSACTION; SELECT 1; END TRY BEGIN CATCH ROLLBACK; END CATCH",
		"IF x BEGIN COMMIT; END; END",
		"BEGIN NOT ATOMIC SELECT 1; END",
		"BEGIN TRY BEGIN TRAN INSERT INTO t VALUES (1) COMMIT END TRY",
		"BEGIN BEGIN",
		"BEGIN 0;A ROLLBACK",
		"CREATE DEFINER = a b PROCEDURE p() BEGIN COMMIT; END; COMMIT",
		"CREATE TABLE e (event int, begin int); COMMIT",
		strings.Repeat("SELECT 1; ", 20),
	}
}

func FuzzTxControl(f *testing.F) {
	for _, s := range txControlSeeds() {
		f.Add(s, false)
		f.Add(s, true)
	}
	f.Fuzz(func(t *testing.T, text string, warm bool) {
		for _, base := range []*SQLDialect{Postgres, MySQL, SQLite, GenericSQL} {
			// Each input gets new dialects, so the cache of a dialect never
			// reaches its limit while the fuzz test runs.
			d := &SQLDialect{Name: base.Name, Syntax: base.Syntax, ImplicitCommit: base.ImplicitCommit}
			if warm {
				// [SQLDialect.Classify] puts the text into the cache of the dialect.
				_ = d.Classify(Input{Text: text})
			}
			if got, want := d.TxControl(text), txControlReference(d, text); got != want {
				t.Errorf("%s: text %q (warm %v):\n got %+v\nwant %+v", d.Name, text, warm, got, want)
			}
			if got, want := d.Classify(Input{Text: text}), txControlReference(d, text); got.TxEffect != want.Effect ||
				got.TxChain != want.Chain {
				t.Errorf(
					"%s: Classify(%q): effect %v chain %v, want %+v",
					d.Name,
					text,
					got.TxEffect,
					got.TxChain,
					want,
				)
			}
		}
	})
}

func TestTxControl_FindsTransactionStatementAfterAnotherStatement(t *testing.T) {
	for _, tc := range []struct {
		d     *SQLDialect
		text  string
		later TxEffect
	}{
		{Postgres, "INSERT INTO t VALUES (1); COMMIT", TxCommit},
		{SQLite, "SELECT 1; BEGIN; SELECT 2", TxBegin},
		{MySQL, "INSERT INTO t VALUES (1); CREATE TABLE u (id int)", TxImplicitCommit},
		{Postgres, "SELECT 'a; COMMIT'", TxNone},
		{Postgres, "SELECT 1; SAVEPOINT a", TxNone},
		// The statements of a BEGIN ATOMIC body end with semicolons.
		{Postgres, "CREATE FUNCTION f() RETURNS int BEGIN ATOMIC SELECT 1; END", TxNone},
		// The END of a body is not a COMMIT.
		{SQLite, "CREATE TRIGGER tr AFTER INSERT ON t BEGIN UPDATE u SET n = 1; END", TxNone},
		{SQLite, "CREATE TEMP TRIGGER IF NOT EXISTS tr AFTER INSERT ON t BEGIN DELETE FROM u; DELETE FROM v; END;", TxNone},
		{GenericSQL, "CREATE PROCEDURE p AS BEGIN UPDATE u SET n = 1; END", TxNone},
		{GenericSQL, "BEGIN TRY INSERT INTO t VALUES (1); END TRY BEGIN CATCH SELECT 1; END CATCH", TxNone},
		{GenericSQL, "DECLARE n int; BEGIN n := 1; END;", TxNone},
		// A statement before the body does not hide a COMMIT before the body.
		{SQLite, "SELECT 1; COMMIT; CREATE TRIGGER tr AFTER INSERT ON t BEGIN DELETE FROM u; END", TxCommit},
		// The search continues after the END of the body.
		{SQLite, "CREATE TRIGGER tr AFTER INSERT ON t BEGIN DELETE FROM u; END; COMMIT", TxCommit},
		{SQLite, "CREATE TRIGGER tr AFTER INSERT ON t BEGIN UPDATE u SET n = CASE WHEN n > 0 THEN 1 ELSE 0 END; END; COMMIT", TxCommit},
		{GenericSQL, "BEGIN TRY SELECT 1; END TRY BEGIN CATCH SELECT 2; END CATCH; ROLLBACK", TxRollback},
		{GenericSQL, "BEGIN IF x THEN SELECT 1; END IF; WHILE y DO SELECT 2; END WHILE; END; BEGIN TRANSACTION", TxBegin},
		{GenericSQL, "BEGIN CASE x WHEN 1 THEN SELECT 1; END CASE; END; COMMIT", TxCommit},
		// The scan does not find the end of a body, so a transaction statement
		// in a body also counts.
		{GenericSQL, "CREATE PROCEDURE p AS BEGIN BEGIN TRANSACTION; UPDATE u SET n = 1; COMMIT; END", TxBegin},
		{GenericSQL, "CREATE PROCEDURE p AS BEGIN WHILE x BEGIN SELECT 1; END; COMMIT; END", TxCommit},
		{GenericSQL, "CREATE OR ALTER PROCEDURE p AS BEGIN COMMIT; END", TxCommit},
		{SQLite, "CREATE TRIGGER tr AFTER INSERT ON t BEGIN DELETE FROM u; COMMIT", TxCommit},
		// The statements of a block outside a body run now.
		{GenericSQL, "BEGIN TRY BEGIN TRANSACTION; INSERT INTO t VALUES (1); COMMIT; END TRY BEGIN CATCH ROLLBACK; END CATCH", TxBegin},
		{GenericSQL, "BEGIN TRY SELECT 1; END TRY BEGIN CATCH ROLLBACK; END CATCH", TxRollback},
		{GenericSQL, "INSERT INTO t VALUES (1); BEGIN TRY ROLLBACK; END TRY BEGIN CATCH SELECT 1; END CATCH", TxRollback},
		{GenericSQL, "IF @x = 1 BEGIN COMMIT; END", TxCommit},
		// In SQL Server, the statements of a block need no semicolons.
		{GenericSQL, "BEGIN TRY BEGIN TRAN INSERT INTO t VALUES (1) COMMIT END TRY", TxBegin},
		{GenericSQL, "IF @x = 1 BEGIN INSERT INTO t VALUES (1) ROLLBACK END", TxRollback},
		{MySQL, "BEGIN NOT ATOMIC INSERT INTO t VALUES (1); COMMIT; END", TxCommit},
		// After a block or a CASE, an END can end the block.
		{GenericSQL, "IF @x = 1 BEGIN SELECT 1; END", TxNone},
		{MySQL, "BEGIN NOT ATOMIC INSERT INTO t VALUES (1); END", TxNone},
		{SQLite, "SELECT CASE WHEN n > 0 THEN 1 ELSE 0 END FROM t; END", TxNone},
		// Outside a block, a transaction word inside a statement is a name.
		{SQLite, "INSERT INTO log (commit, rollback) VALUES (1, 2); SELECT 1", TxNone},
		{GenericSQL, "SELECT commit FROM log WHERE beginning > 0", TxNone},
		{GenericSQL, "BEGIN TRY SELECT t.commit FROM t; END TRY", TxNone},
		// A BEGIN ATOMIC body of Postgres is a block.
		{Postgres, "CREATE FUNCTION f() RETURNS int BEGIN ATOMIC SELECT 1; END; COMMIT", TxCommit},
		{SQLite, "CREATE TABLE e (event TEXT, begin INT); COMMIT", TxCommit},
		{SQLite, "CREATE TABLE t (id int); END", TxCommit},
		{GenericSQL, "CREATE FUNCTION a(); END", TxCommit},
		{Postgres, "CREATE FUNCTION a(); END", TxCommit},
	} {
		if got := tc.d.TxControl(tc.text); got.Effect != TxNone || got.Later != tc.later {
			t.Errorf("%s: TxControl(%q) = %+v, want Later %v", tc.d.Name, tc.text, got, tc.later)
		}
	}
}

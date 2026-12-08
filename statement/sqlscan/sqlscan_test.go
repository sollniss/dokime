package sqlscan_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sollniss/dokime/statement/sqlscan"
)

var syntaxes = map[string]sqlscan.Syntax{ //nolint:gochecknoglobals // A read-only table.
	"postgres": sqlscan.Postgres, "mysql": sqlscan.MySQL, "sqlite": sqlscan.SQLite, "generic": sqlscan.Generic,
}

func TestSplit(t *testing.T) {
	for _, tc := range []struct {
		sql    string
		syntax string
		want   []string
		ok     bool
	}{
		{"SELECT 1; SELECT 2", "postgres", []string{"SELECT 1", " SELECT 2"}, true},
		{"SELECT 'a;b'; SELECT 2", "postgres", []string{"SELECT 'a;b'", " SELECT 2"}, true},
		{"SELECT $$a;b$$; SELECT $t$;$t$", "postgres", []string{"SELECT $$a;b$$", " SELECT $t$;$t$"}, true},
		{"SELECT E'it\\'s;'; SELECT 2", "postgres", []string{"SELECT E'it\\'s;'", " SELECT 2"}, true},
		{"SELECT 'it\\'; SELECT 2", "postgres", []string{"SELECT 'it\\'", " SELECT 2"}, true},
		{"SELECT 'it\\'s;'; SELECT 2", "mysql", []string{"SELECT 'it\\'s;'", " SELECT 2"}, true},
		{"SELECT 1 # x;y\n; SELECT 2", "mysql", []string{"SELECT 1 # x;y\n", " SELECT 2"}, true},
		{"/* a /* b; */ c; */ SELECT 1; SELECT 2", "postgres", []string{"/* a /* b; */ c; */ SELECT 1", " SELECT 2"}, true},
		{"SELECT \"a;b\"; SELECT `c;d`", "mysql", []string{"SELECT \"a;b\"", " SELECT `c;d`"}, true},
		{"SELECT [a;b] FROM t; SELECT 2", "sqlite", []string{"SELECT [a;b] FROM t", " SELECT 2"}, true},
		{"COMMIT;", "postgres", []string{"COMMIT", ""}, true},
		{"SELECT 'open", "postgres", nil, false},
		{"/* open", "postgres", nil, false},
		{"CREATE FUNCTION f() RETURNS int BEGIN ATOMIC SELECT 1; END", "postgres", nil, false},
		{"CREATE FUNCTION f() RETURNS int BEGIN ATOMIC SELECT 1; END", "sqlite", []string{
			"CREATE FUNCTION f() RETURNS int BEGIN ATOMIC SELECT 1", " END",
		}, true},
	} {
		got, ok := sqlscan.Split(tc.sql, syntaxes[tc.syntax])
		if ok != tc.ok || !slices.Equal(got, tc.want) {
			t.Errorf("Split(%q, %s) = %q, %v, want %q, %v", tc.sql, tc.syntax, got, ok, tc.want, tc.ok)
		}
	}
}

func TestFirstWordAndWords(t *testing.T) {
	for _, tc := range []struct {
		sql   string
		first string
		words []string
	}{
		{"  -- c\n/* d */ commit and chain", "commit", []string{"COMMIT", "AND", "CHAIN"}},
		{"SET @@session.autocommit := 1; SELECT 2", "SET", []string{"SET", "SESSION", "AUTOCOMMIT", "=", "1"}},
		{"(SELECT 1)", "", []string{"SELECT", "1"}},
		{"ſtart", "ſtart", []string{"ſTART"}},
	} {
		if got := sqlscan.FirstWord(tc.sql, sqlscan.Postgres); got != tc.first {
			t.Errorf("FirstWord(%q) = %q, want %q", tc.sql, got, tc.first)
		}
		if got := sqlscan.Words(tc.sql, sqlscan.Postgres, 8); !slices.Equal(got, tc.words) {
			t.Errorf("Words(%q) = %q, want %q", tc.sql, got, tc.words)
		}
	}
}

func TestWordIs_FoldsOnlyASCII(t *testing.T) {
	if !sqlscan.WordIs("Commit", "COMMIT") || sqlscan.WordIs("ſtart", "START") || sqlscan.WordIs("COMMITS", "COMMIT") {
		t.Error("WordIs must fold only ASCII letters and compare whole words")
	}
}

// FuzzSplit checks the tokens for any text. The tokens must cover all of the
// text. The parts of Split must join to the text.
func FuzzSplit(f *testing.F) {
	for _, s := range []string{
		"SELECT 1; SELECT 'a;b'", "$$x;$$;$a$;$a$", "E'\\';'; --x\n;", "/* /* */ ;", "`a;b`;[c;d]", "\"a\"\"b\";",
		"BEGIN ATOMIC; END", "#x\n;", "ſtart;", " ;",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		for name, syn := range syntaxes {
			for i := 0; i < len(s); {
				tok, _ := sqlscan.Next(s, i, syn)
				if tok.Start != i || tok.End <= i || tok.End > len(s) {
					t.Fatalf("%s: token %+v at %d of %q", name, tok, i, s)
				}
				i = tok.End
			}
			if parts, ok := sqlscan.Split(s, syn); ok && strings.Join(parts, ";") != s {
				t.Fatalf("%s: parts %q do not join to %q", name, parts, s)
			}
			stmt, rest, ok := sqlscan.FirstStatement(s, syn)
			if ok && rest != "" && stmt+";"+rest != s {
				t.Fatalf("%s: FirstStatement(%q) = %q, %q", name, s, stmt, rest)
			}
		}
	})
}

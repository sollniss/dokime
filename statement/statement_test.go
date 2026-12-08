package statement //nolint:testpackage // The test checks the unexported cache of a dialect.

import (
	"slices"
	"strings"
	"testing"
)

func TestClassifySQL_MapsEachKind(t *testing.T) {
	for _, tc := range []struct {
		text string
		want Kind
	}{
		{"SELECT 1", Read},
		{"UPDATE t SET a = 1", Write},
		{"BEGIN", Tx},
		{"DROP TABLE t", DDL},
		{"SET search_path = app", Other},
	} {
		if got := GenericSQL.Classify(Input{Text: tc.text}).Kind; got != tc.want {
			t.Errorf("GenericSQL.Classify(%q).Kind = %q, want %q", tc.text, got, tc.want)
		}
	}
}

func TestClassifySQL_AppendToTargetsDoesNotReachCache(t *testing.T) {
	const text = "UPDATE accounts SET n = 1 WHERE id IN (SELECT id FROM users)"
	first := GenericSQL.Classify(Input{Text: text})
	want := slices.Clone(first.Targets)
	if len(want) == 0 {
		t.Fatal("expected targets")
	}
	_ = append(first.Targets, "added")
	second := GenericSQL.Classify(Input{Text: text})
	if !slices.Equal(second.Targets, want) {
		t.Errorf("cached targets: %q, want %q", second.Targets, want)
	}
	if second.Text != text || second.Verb != "UPDATE" || second.Kind != Write {
		t.Errorf("cached result: %+v, want the UPDATE with its text", second)
	}
}

func TestClassifySQL_SkipsCacheForLongText(t *testing.T) {
	text := "SELECT x FROM t WHERE x IN (" + strings.Repeat("1,", maxCachedSQLText) + "1)"
	GenericSQL.Classify(Input{Text: text})
	if _, ok := GenericSQL.cache.m.Load(text); ok {
		t.Error("a text over the limit must not go into the cache")
	}
}

func TestClassifyMySQL_HasOwnCache(t *testing.T) {
	// In MySQL, the backslash escapes the quote, so the text is 1 SELECT. In
	// Postgres, the text has a DELETE after the string.
	const text = `SELECT 'a\'; DELETE FROM t; --'`
	if got := GenericSQL.Classify(Input{Text: text}).Kind; got != Write {
		t.Errorf("GenericSQL.Classify(%q).Kind = %q, want %q", text, got, Write)
	}
	if got := MySQL.Classify(Input{Text: text}).Kind; got != Read {
		t.Errorf("MySQL.Classify(%q).Kind = %q, want %q", text, got, Read)
	}
}

func TestClassifyMySQL_DoubleDashWithoutSpaceIsNotComment(t *testing.T) {
	// In MySQL, a comment needs a space after "--". So "n--1" is n - (-1).
	// The text after it stays part of the statement.
	const text = "UPDATE t SET n = n--1 WHERE id IN (SELECT id FROM u)"
	if got := MySQL.Classify(Input{Text: text}).Targets; !slices.Contains(got, "u") {
		t.Errorf("MySQL.Classify(%q).Targets = %q, want t and u", text, got)
	}
}

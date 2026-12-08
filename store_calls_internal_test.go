package dokime

import (
	"strings"
	"testing"

	"github.com/sollniss/dokime/statement"
)

// describeStatementReference is the first implementation of
// describeStatement. FuzzDescribeStatement compares the current one with it.
func describeStatementReference(st statement.Statement) string {
	text := strings.Join(strings.Fields(st.Text), " ")
	if text == "" {
		text = st.Verb
	}
	if len(text) > maxStatementText {
		text = text[:maxStatementText] + "..."
	}
	return text
}

func FuzzDescribeStatement(f *testing.F) {
	// The seed inputs. go test runs these seeds also without -fuzz.
	seeds := []string{
		"",
		"   ",
		"SELECT 1",
		"  SELECT\n\t*   FROM users\r\n WHERE id = $1  ",
		strings.Repeat("a ", 60),
		strings.Repeat("x", 99) + "  y",
		strings.Repeat("x", 100),
		strings.Repeat("x", 101),
		strings.Repeat(" \n", 300) + "z",
		"SELECT 'é' \u00a0FROM\u0085t",
		"bad \xff\xfe utf8",
		strings.Repeat("é", 60),
	}
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, text string) {
		st := statement.Statement{Verb: "VERB", Text: text}
		want := describeStatementReference(st)
		// The second call can get the result from the cache.
		for range 2 {
			if got := describeStatement(st); got != want {
				t.Errorf("text %q:\n got %q\nwant %q", text, got, want)
			}
		}
		if got := describeText(text); got != want && (got != "" || want != st.Verb) {
			t.Errorf("describeText(%q) = %q, want %q", text, got, want)
		}
	})
}

func TestStoreCall_DescribeCallListsTxRowsAndInjected(t *testing.T) {
	st := statement.GenericSQL.Classify(statement.Input{Text: "UPDATE accounts SET n = n - 1"})
	tests := []struct {
		call StoreCall
		want string
	}{
		{StoreCall{Statement: st, Rows: -1}, "UPDATE accounts SET n = n - 1"},
		{StoreCall{Statement: st, Rows: 0}, "UPDATE accounts SET n = n - 1 [rows 0]"},
		{StoreCall{Statement: st, Tx: 3, Rows: -1}, "UPDATE accounts SET n = n - 1 [tx 3]"},
		{StoreCall{Statement: st, Tx: 1, Rows: 12}, "UPDATE accounts SET n = n - 1 [tx 1, rows 12]"},
		{StoreCall{Statement: st, Rows: -1, Injected: true}, "UPDATE accounts SET n = n - 1 [injected]"},
		{
			StoreCall{Statement: st, Tx: 2, Rows: 1, Injected: true},
			"UPDATE accounts SET n = n - 1 [tx 2, rows 1, injected]",
		},
	}
	for _, tt := range tests {
		if got := tt.call.DescribeCall(); got != tt.want {
			t.Errorf("got  %q\nwant %q", got, tt.want)
		}
	}
}

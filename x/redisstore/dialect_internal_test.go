package redisstore

import (
	"reflect"
	"testing"

	"github.com/sollniss/dokime/statement"
)

func TestClassify_ArgsMatchText(t *testing.T) {
	// The hook gives the arguments. Another caller of the dialect gives only
	// the text. Both must give the same result.
	commands := [][]string{
		{"get", "k"},
		{"SET", "k", "a b", "ex", "10"},
		{"mset", "a", "1", "b", "2"},
		{"del", "x", "y z", ""},
		{"eval", "return 1", "2", "k1", "k2", "arg"},
		{"hset", "h", `q"t`, "\\"},
		{"unknowncmd", "x"},
		{},
	}
	d := dialect{}
	for _, args := range commands {
		fromArgs := d.Classify(statement.Input{Args: args})
		fromText := d.Classify(statement.Input{Text: commandText(args)})
		if !reflect.DeepEqual(fromArgs, fromText) {
			t.Errorf("%q: args give %+v, text gives %+v", args, fromArgs, fromText)
		}
	}
}

func TestDialect_CopiesRegularKeys(t *testing.T) {
	for _, tc := range []struct {
		args []string
		keys []string
	}{
		{[]string{"set", "k", "payload", "EX", "10"}, []string{"k"}},
		{[]string{"hset", "h", "field", "value"}, []string{"h"}},
		{[]string{"mget", "a", "b"}, []string{"a", "b"}},
		{[]string{"copy", "a", "b", "DB", "1"}, []string{"a", "b"}},
		{[]string{"blpop", "a", "b", "0"}, []string{"a", "b"}},
		{[]string{"mset", "a", "1", "b", "2"}, []string{"a", "b"}},
		{[]string{"rename", "a"}, []string{"a"}},
		{[]string{"get"}, nil},
		{[]string{"blpop", "0"}, nil},
		{[]string{"multi"}, nil},
	} {
		t.Run(commandText(tc.args), func(t *testing.T) {
			args := append([]string(nil), tc.args...)
			st := Dialect().Classify(statement.Input{Args: args})
			if !reflect.DeepEqual(st.Targets, tc.keys) {
				t.Fatalf("targets = %q, want %q", st.Targets, tc.keys)
			}

			// Sharing the argument array would also retain non-key payloads.
			clear(args)
			if !reflect.DeepEqual(st.Targets, tc.keys) {
				t.Errorf("clearing arguments changed targets to %q, want %q", st.Targets, tc.keys)
			}
		})
	}
}

func TestDialect_SetsTxEffect(t *testing.T) {
	for cmd, want := range map[string]statement.TxEffect{
		"MULTI": statement.TxBegin, "EXEC": statement.TxCommit, "DISCARD": statement.TxRollback,
		"WATCH k": statement.TxNone, "GET k": statement.TxNone,
	} {
		if got := Dialect().Classify(statement.Input{Text: cmd}).TxEffect; got != want {
			t.Errorf("Classify(%q).TxEffect = %v, want %v", cmd, got, want)
		}
	}
}

func TestDialect_FindsKeysOfSpecialCommands(t *testing.T) {
	for _, tc := range []struct {
		cmd  string
		keys []string
		kind statement.Kind
	}{
		{"XINFO STREAM s", []string{"s"}, statement.Read},
		{"XINFO CONSUMERS s g", []string{"s"}, statement.Read},
		{"OBJECT ENCODING k", []string{"k"}, statement.Read},
		{"MEMORY USAGE k", []string{"k"}, statement.Read},
		{"XGROUP CREATE s g $", []string{"s"}, statement.Write},
		{"ZUNIONSTORE d 2 a b WEIGHTS 1 2", []string{"d", "a", "b"}, statement.Write},
		{"ZINTERSTORE d 1 a", []string{"d", "a"}, statement.Write},
		{"ZINTER 2 a b WITHSCORES", []string{"a", "b"}, statement.Read},
		{"SINTERCARD 2 a b LIMIT 1", []string{"a", "b"}, statement.Read},
		{"SORT k", []string{"k"}, statement.Read},
		{"SORT k BY w_* STORE d", []string{"k", "d"}, statement.Write},
		{"GEORADIUS k 0 0 1 km STORE d", []string{"k", "d"}, statement.Write},
		{"GEORADIUS k 0 0 1 km", []string{"k"}, statement.Read},
		{"LMPOP 2 a b LEFT", []string{"a", "b"}, statement.Write},
		{"BZMPOP 0 1 a MIN", []string{"a"}, statement.Write},
		{"XREAD COUNT 1 STREAMS a b 0 0", []string{"a", "b"}, statement.Read},
		{"XREADGROUP GROUP g c STREAMS a >", []string{"a"}, statement.Write},
		{"BITOP AND d a b", []string{"d", "a", "b"}, statement.Write},
		{"LCS a b", []string{"a", "b"}, statement.Read},
		{"GEOSEARCHSTORE d s FROMMEMBER m BYRADIUS 1 km", []string{"d", "s"}, statement.Write},
	} {
		st := Dialect().Classify(statement.Input{Text: tc.cmd})
		if !reflect.DeepEqual(st.Targets, tc.keys) || st.Kind != tc.kind {
			t.Errorf("Classify(%q) = keys %q, kind %s, want %q, %s", tc.cmd, st.Targets, st.Kind, tc.keys, tc.kind)
		}
	}
}

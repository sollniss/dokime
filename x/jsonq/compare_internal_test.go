package jsonq

import "testing"

func TestJSONEqual_ComparesNumbersByValue(t *testing.T) {
	cases := []struct {
		want, got string
		equal     bool
	}{
		{`1`, `1`, true},
		{`1`, `1.0`, true},
		{`1.5`, `1.50`, true},
		{`100`, `1e2`, true},
		{`100`, `1E+2`, true},
		{`0.01`, `1e-2`, true},
		{`-0`, `0`, true},
		{`{"n":1,"list":[2,3.0]}`, `{"list":[2.0,3],"n":1.0}`, true},
		// A float64 cannot hold these integers exactly.
		{`12345678901234567890`, `12345678901234567890.0`, true},
		{`12345678901234567890`, `12345678901234567891`, false},
		{`1`, `2`, false},
		{`1`, `1.0000000000000001`, false},
		{`1`, `"1"`, false},
		{`1`, `true`, false},
		{`[1]`, `[1,1]`, false},
		{`{"n":1}`, `{"n":1,"m":1}`, false},
		{`{"n":null}`, `{}`, false},
		// An exponent that is too large for an exact value: only the same text
		// is equal.
		{`1e5000`, `1e5000`, true},
		{`1e5000`, `10e4999`, false},
	}
	for _, c := range cases {
		equal, msg := jsonEqual([]byte(c.want), []byte(c.got))
		if equal != c.equal {
			t.Errorf("jsonEqual(%s, %s) = %v, want %v", c.want, c.got, equal, c.equal)
		}
		if equal != (msg == "") {
			t.Errorf("jsonEqual(%s, %s): equal = %v with message %q", c.want, c.got, equal, msg)
		}
	}
}

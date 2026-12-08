package jsonq

import (
	"testing"

	"github.com/tidwall/gjson"

	"github.com/sollniss/dokime/assertion"
)

func TestLines_SkipsIncompleteLastLineOfPartialBody(t *testing.T) {
	for _, tc := range []struct {
		name    string
		body    string
		partial bool
		want    int
	}{
		{"complete", "{\"a\":1}\n{\"a\":2}", false, 2},
		{"partial with incomplete line", "{\"a\":1}\n{\"a\":", true, 1},
		{"partial without line break", "{\"a\":1}", true, 0},
		{"partial at line break", "{\"a\":1}\n{\"a\":2}\n", true, 2},
		{"empty lines and CR LF", "\r\n{\"a\":1}\r\n\r\n{\"a\":2}\r\n", false, 2},
	} {
		p := &assertion.Payload{Body: []byte(tc.body), Partial: tc.partial}
		got := lines(p)
		if len(got) != tc.want {
			t.Errorf("%s: %d lines, want %d", tc.name, len(got), tc.want)
		}
		// A path of JSON Lines sees the same lines.
		if msg := invalidFor(p, "..#"); msg != "" {
			t.Errorf("%s: invalidFor = %q", tc.name, msg)
		}
		if n := gjson.GetBytes(queryBody(p, "..#"), "..#").Int(); n != int64(tc.want) {
			t.Errorf("%s: ..# = %d, want %d", tc.name, n, tc.want)
		}
		for _, l := range got {
			if !l.valid {
				t.Errorf("%s: line %q is not valid", tc.name, l.raw)
			}
		}
	}
}

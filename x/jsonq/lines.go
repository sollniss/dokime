// This file contains the assertions on a body of JSON Lines: 1 JSON value on
// each line.

package jsonq

import (
	"bytes"
	"strconv"

	"github.com/tidwall/gjson"

	"github.com/sollniss/dokime/assertion"
	"github.com/sollniss/dokime/ext"
)

// JSONLines returns the lines of a body of JSON Lines. The assertions on the
// set return Self, so the response chain continues:
//
//	resp.JSONLines().Count(3)
//	resp.JSONLines().Last().JSON("status").String("done")
//
// The set skips empty lines. A body of a stream that is still open is not
// complete. For such a body, the set has no last line without a newline. A line that is not valid JSON fails only the assertions on that line.
// The root of [JSONRooter] applies to each line.
func (e *JSONExt[Self]) JSONLines() *JSONLines[Self] {
	chain := e.Chain.Derive("JSONLines")
	root := e.root()
	ls := lines(e.Payload)
	bind := func(i int, l line, c *assertion.Chain) *JSONLine[Self] {
		return &JSONLine[Self]{base: e.MixinBase, chain: c, root: root, line: l, index: i}
	}
	return &JSONLines[Self]{Set: assertion.NewSet(assertion.SetConfig[Self, *JSONLine[Self]]{
		Owner: e.Owner,
		Chain: chain,
		Len:   len(ls),
		At: func(i int) *JSONLine[Self] {
			return bind(i, ls[i], chain.Derive("At("+strconv.Itoa(i)+")"))
		},
		// The chain already failed, so the assertions on the line do nothing.
		Empty: func() *JSONLine[Self] { return bind(-1, line{}, chain) },
		Noun:  "line",
	})}
}

// JSONLines is the set of the lines of a body of JSON Lines. The embedded
// [assertion.Set] has the assertions on the number of lines, for example Count
// and None. It also has the access to the lines, for example At and Last.
type JSONLines[Self any] struct {
	assertion.Set[Self, *JSONLine[Self]]
}

// JSONLine is 1 line of a body of JSON Lines. Its assertions return the
// response, as the assertions of [JSONExt.JSON] do.
type JSONLine[Self any] struct {
	base  *ext.MixinBase[Self]
	chain *assertion.Chain
	root  string
	line  line
	index int
}

// JSON queries the line with a gjson path below the root of [JSONRooter] and
// returns a [JSONAsserter]. If the line is not valid JSON, every assertion on
// the [JSONAsserter] fails.
func (l *JSONLine[Self]) JSON(path string) *JSONAsserter[Self] {
	a := &JSONAsserter[Self]{
		base:  l.base,
		chain: l.chain.DeriveCall("JSON", path),
		path:  path,
		root:  l.root,
	}
	if !l.line.valid {
		a.invalid = notJSONLine
		return a
	}
	a.result = gjson.GetBytes(l.line.raw, joinPath(l.root, path))
	return a
}

// Raw returns the text of the line, without the newline. Do not change the
// slice.
func (l *JSONLine[Self]) Raw() []byte { return l.line.raw }

// Index returns the index of the line in the set.
func (l *JSONLine[Self]) Index() int { return l.index }

// line is 1 line of a body of JSON Lines.
type line struct {
	raw   []byte
	valid bool
}

type linesKey struct{}

// completeLines returns the body without a last line that has no newline, if
// the body is partial. It returns a complete body as it is.
func completeLines(p *assertion.Payload) []byte {
	if !p.Partial {
		return p.Body
	}
	if i := bytes.LastIndexByte(p.Body, '\n'); i >= 0 {
		return p.Body[:i+1]
	}
	return nil
}

// lines splits the body into its lines of JSON Lines. It skips empty lines. If
// the body is partial, lines also skips a last line without a newline. The
// payload caches the result of a complete body.
func lines(p *assertion.Payload) []line {
	ls, _ := p.Cached(linesKey{}, func() ([]line, error) {
		var out []line
		for raw := range bytes.SplitSeq(completeLines(p), []byte("\n")) {
			raw = bytes.TrimSpace(raw)
			if len(raw) == 0 {
				continue
			}
			out = append(out, line{raw: raw, valid: gjson.ValidBytes(raw)})
		}
		return out, nil
	})
	return ls
}

package sqlclass

import (
	"strings"

	"github.com/sollniss/dokime/statement/sqlscan"
)

type tokKind int

const (
	// tokWord is an unquoted word: a keyword or a name. Its text is in lower
	// case.
	tokWord tokKind = iota + 1
	// tokIdent is a quoted name. Its text has no quotes.
	tokIdent
	// tokPunct is a parenthesis, a comma, a semicolon, or a dot.
	tokPunct
	// tokOther is every other token: a literal, a parameter, or an operator.
	tokOther
)

type token struct {
	kind tokKind
	text string
}

func (t token) is(kind tokKind, text string) bool { return t.kind == kind && t.text == text }

func (t token) isWord(text string) bool { return t.is(tokWord, text) }

func (t token) isPunct(text string) bool { return t.is(tokPunct, text) }

// lex splits SQL into tokens with the rules of [sqlscan]. It skips comments and
// spaces. If a literal or a comment has no end, lex stops at the end of the
// text.
func lex(sql string, syn sqlscan.Syntax) []token {
	var toks []token
	for i := 0; i < len(sql); {
		t, _ := sqlscan.Next(sql, i, syn)
		text := t.Text(sql)
		switch t.Kind { //nolint:exhaustive // The default handles the literals and the operators.
		case sqlscan.Space, sqlscan.Comment:
		case sqlscan.Word:
			toks = append(toks, token{tokWord, strings.ToLower(text)})
		case sqlscan.QuotedName:
			toks = append(toks, token{tokIdent, unquote(text)})
		case sqlscan.Punct:
			toks = append(toks, token{tokPunct, text})
		default:
			toks = append(toks, token{tokOther, text})
		}
		i = t.End
	}
	return toks
}

// unquote returns the name in a quoted name. 2 quotes in a row are 1 quote.
func unquote(s string) string {
	open, closing := s[0], s[0]
	if open == '[' {
		closing = ']'
	}
	if len(s) >= 2 && s[len(s)-1] == closing {
		s = s[1 : len(s)-1]
	} else {
		s = s[1:]
	}
	if open == '[' {
		return s
	}
	q := string(closing)
	return strings.ReplaceAll(s, q+q, q)
}

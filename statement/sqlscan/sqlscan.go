// Package sqlscan reads the tokens of SQL text. It does not parse SQL. It
// finds the parts that change the meaning of a semicolon or of a keyword:
// quoted text, comments, and the special literals of each dialect. With the
// tokens, it splits a string into statements and reads the first words of a
// statement.
//
// The rules of a dialect are a [Syntax]. The package has the rules of Postgres,
// MySQL, and SQLite, and a [Generic] syntax for other databases.
package sqlscan

import (
	"strings"
	"unicode/utf8"
)

// Syntax holds the rules of a SQL dialect for the tokens.
type Syntax struct {
	// BackslashEscapes lets a backslash escape the next character in a
	// quoted string, as in MySQL.
	BackslashEscapes bool
	// DoubleQuotedStrings makes "text" a string, as in MySQL. Otherwise,
	// "text" is a quoted name.
	DoubleQuotedStrings bool
	// SpacedDashComments requires a space or a control character after the 2
	// characters that start a line comment, as in MySQL. In MySQL, n--1
	// subtracts -1 from n.
	SpacedDashComments bool
	// HashComments lets # start a comment to the end of the line, as in
	// MySQL. In Postgres, # is an operator.
	HashComments bool
	// DollarQuotes allows the dollar-quoted strings and the $1 parameters of
	// Postgres.
	DollarQuotes bool
	// EscapeStrings allows E'text' strings with backslash escapes, as in
	// Postgres.
	EscapeStrings bool
	// NestedComments allows a block comment in a block comment, as in
	// Postgres.
	NestedComments bool
	// BacktickNames allows a quoted name between 2 backtick characters, as in
	// MySQL and SQLite.
	BacktickNames bool
	// BracketNames allows a quoted name between [ and ], as in SQLite and SQL
	// Server.
	BracketNames bool
	// AtomicBodies marks the BEGIN ATOMIC bodies of Postgres. Their
	// statements end with semicolons, so [Split] does not split such a string.
	AtomicBodies bool
	// BlockBodies allows a body of statements between BEGIN and END, as in a
	// trigger of SQLite or a procedure of SQL Server. The statements of such
	// a body end with semicolons. The END of the body is not a COMMIT.
	BlockBodies bool
}

// The syntax of each dialect.
//
//nolint:gochecknoglobals // Fixed values. A Syntax has no pointers, so a copy cannot change them.
var (
	Postgres = Syntax{
		DollarQuotes: true, EscapeStrings: true, NestedComments: true, AtomicBodies: true,
	}
	MySQL = Syntax{
		BackslashEscapes: true, DoubleQuotedStrings: true, HashComments: true, BacktickNames: true,
		SpacedDashComments: true, BlockBodies: true,
	}
	SQLite = Syntax{BacktickNames: true, BracketNames: true, BlockBodies: true}
	// Generic accepts the quoted names of all dialects and the literals of
	// Postgres. It is the syntax for a database that has no Syntax here.
	Generic = Syntax{
		DollarQuotes: true, EscapeStrings: true, NestedComments: true,
		BacktickNames: true, BracketNames: true, AtomicBodies: true, BlockBodies: true,
	}
)

// Kind is the kind of a [Token].
type Kind uint8

// The kinds of tokens.
const (
	// Space is a sequence of space characters.
	Space Kind = iota + 1
	// Comment is a line comment or a block comment.
	Comment
	// Word is an unquoted keyword or name.
	Word
	// QuotedName is a name between quote characters, for example "name".
	QuotedName
	// String is a quoted string. The escape strings and the dollar-quoted
	// strings of Postgres are also strings.
	String
	// Number is a number.
	Number
	// Param is a parameter: $1 or ?.
	Param
	// Punct is a parenthesis, a comma, a semicolon, or a dot.
	Punct
	// Other is every other token. It is 1 rune.
	Other
)

// Token is 1 token of SQL text. Its text is s[Start:End].
type Token struct {
	Kind       Kind
	Start, End int
}

// Text returns the text of the token in s.
func (t Token) Text(s string) string { return s[t.Start:t.End] }

// Blank reports whether the token is a space or a comment.
func (t Token) Blank() bool { return t.Kind == Space || t.Kind == Comment }

// Next returns the token at s[i]. It returns false for a quoted text or a
// comment without an end. The token then ends at the end of s.
func Next(s string, i int, syn Syntax) (Token, bool) {
	c := s[i]
	switch {
	case isSpace(c):
		end := i + 1
		for end < len(s) && isSpace(s[end]) {
			end++
		}
		return Token{Space, i, end}, true
	case isDashComment(s, i, syn), syn.HashComments && c == '#':
		return Token{Comment, i, lineEnd(s, i)}, true
	case strings.HasPrefix(s[i:], "/*"):
		end, ok := blockCommentEnd(s, i, syn.NestedComments)
		return Token{Comment, i, end}, ok
	case c == '\'':
		end, ok := quoteEnd(s, i, '\'', syn.BackslashEscapes)
		return Token{String, i, end}, ok
	case c == '"':
		if syn.DoubleQuotedStrings {
			end, ok := quoteEnd(s, i, '"', syn.BackslashEscapes)
			return Token{String, i, end}, ok
		}
		end, ok := quoteEnd(s, i, '"', false)
		return Token{QuotedName, i, end}, ok
	case c == '`' && syn.BacktickNames:
		end, ok := quoteEnd(s, i, '`', false)
		return Token{QuotedName, i, end}, ok
	case c == '[' && syn.BracketNames && isBracketName(s, i):
		return Token{QuotedName, i, i + strings.IndexByte(s[i:], ']') + 1}, true
	case c == '$' && syn.DollarQuotes:
		return dollarToken(s, i)
	case c == '?':
		return Token{Param, i, i + 1}, true
	case c == '(' || c == ')' || c == ',' || c == ';' || c == '.':
		return Token{Punct, i, i + 1}, true
	case c >= '0' && c <= '9':
		return numberToken(s, i, syn), true
	case isWordStart(s, i):
		return wordToken(s, i, syn)
	default:
		_, size := utf8.DecodeRuneInString(s[i:])
		return Token{Other, i, i + size}, true
	}
}

// numberToken reads the number at i. With DollarQuotes, a $ after a number
// starts the next token, as in 0$$text$$. In MySQL, 0$$ is a name.
func numberToken(s string, i int, syn Syntax) Token {
	end := i + 1
	for end < len(s) && isWordByte(s, end) && (s[end] != '$' || !syn.DollarQuotes) {
		end++
	}
	return Token{Number, i, end}
}

// wordToken reads the word at i. The word E or e before a quote starts a
// Postgres string with backslash escapes, as in E'it\'s'.
func wordToken(s string, i int, syn Syntax) (Token, bool) {
	end := i
	for end < len(s) && isWordByte(s, end) {
		end++
	}
	if syn.EscapeStrings && end-i == 1 && (s[i] == 'e' || s[i] == 'E') && end < len(s) && s[end] == '\'' {
		lit, ok := quoteEnd(s, end, '\'', true)
		return Token{String, i, lit}, ok
	}
	return Token{Word, i, end}, true
}

// dollarToken reads a token that starts with $: a parameter such as $1, or a
// string between 2 equal tags. A tag is a name between 2 $ characters.
func dollarToken(s string, i int) (Token, bool) {
	j := i + 1
	if j < len(s) && s[j] >= '0' && s[j] <= '9' {
		for j < len(s) && s[j] >= '0' && s[j] <= '9' {
			j++
		}
		return Token{Param, i, j}, true
	}
	for j < len(s) && s[j] != '$' && isWordByte(s, j) {
		j++
	}
	if j >= len(s) || s[j] != '$' {
		return Token{Other, i, i + 1}, true
	}
	tag := s[i : j+1]
	if k := strings.Index(s[j+1:], tag); k >= 0 {
		return Token{String, i, j + 1 + k + len(tag)}, true
	}
	return Token{String, i, len(s)}, false
}

// isBracketName reports whether the [ at i starts a quoted name. After a word,
// a ), or a ], the [ starts an index or the elements of a SQL ARRAY. A quoted
// name has an end and no quote.
func isBracketName(s string, i int) bool {
	if i > 0 {
		switch p := s[i-1]; {
		case p == ')' || p == ']' || p == '_',
			p >= 'a' && p <= 'z', p >= 'A' && p <= 'Z', p >= '0' && p <= '9':
			return false
		}
	}
	end := strings.IndexByte(s[i:], ']')
	return end > 0 && !strings.ContainsAny(s[i:i+end], `'"`)
}

func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v'
}

// isWordStart reports whether the byte at i can start a word. Postgres, MySQL,
// and SQLite allow each byte of a multi-byte character in a name.
func isWordStart(s string, i int) bool {
	c := s[i]
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= utf8.RuneSelf
}

// isWordByte reports whether the byte at i can be a part of a word. Postgres
// and MySQL allow $ in a name after the first character.
func isWordByte(s string, i int) bool {
	c := s[i]
	return isWordStart(s, i) || c == '$' || c >= '0' && c <= '9'
}

// WordIs reports whether a word is the keyword. upper is the keyword in upper
// case. The comparison ignores the case of ASCII letters only, as the
// databases do for keywords, so "ſtart" is not START.
func WordIs(word, upper string) bool {
	if len(word) != len(upper) {
		return false
	}
	for i := range len(word) {
		c := word[i]
		if c >= 'a' && c <= 'z' {
			c -= 'a' - 'A'
		}
		if c != upper[i] {
			return false
		}
	}
	return true
}

// upperASCII returns the word with its ASCII letters in upper case.
func upperASCII(s string) string {
	for i := range len(s) {
		if s[i] >= 'a' && s[i] <= 'z' {
			b := []byte(s)
			for j := i; j < len(b); j++ {
				if b[j] >= 'a' && b[j] <= 'z' {
					b[j] -= 'a' - 'A'
				}
			}
			return string(b)
		}
	}
	return s
}

// lineEnd returns the index after the line comment at i. A line comment ends
// at a line feed or a carriage return, as in Postgres.
func lineEnd(s string, i int) int {
	if j := strings.IndexAny(s[i:], "\n\r"); j >= 0 {
		return i + j + 1
	}
	return len(s)
}

func blockCommentEnd(s string, i int, nested bool) (int, bool) {
	if !nested {
		if j := strings.Index(s[i+2:], "*/"); j >= 0 {
			return i + 2 + j + 2, true
		}
		return len(s), false
	}
	depth := 0
	for j := i; j+1 < len(s); j++ {
		switch {
		case s[j] == '/' && s[j+1] == '*':
			depth++
			j++
		case s[j] == '*' && s[j+1] == '/':
			depth--
			j++
			if depth == 0 {
				return j + 1, true
			}
		}
	}
	return len(s), false
}

// quoteEnd returns the index after the quote that ends the quoted text at i. 2
// quotes in a row are 1 quote in the text. If backslash is true, a backslash
// also escapes the next character.
func quoteEnd(s string, i int, quote byte, backslash bool) (int, bool) {
	for j := i + 1; j < len(s); j++ {
		switch s[j] {
		case '\\':
			if backslash {
				j++
			}
		case quote:
			if j+1 < len(s) && s[j+1] == quote {
				j++
				continue
			}
			return j + 1, true
		}
	}
	return len(s), false
}

// isDashComment reports whether a -- comment starts at i.
func isDashComment(s string, i int, syn Syntax) bool {
	if !strings.HasPrefix(s[i:], "--") {
		return false
	}
	if !syn.SpacedDashComments || i+2 == len(s) {
		return true
	}
	c := s[i+2]
	return c <= ' ' || c == 0x7f
}

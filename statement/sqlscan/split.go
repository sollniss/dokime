package sqlscan

// Split splits SQL text at the semicolons between its statements. Joined with
// ";", the parts give the text again. A part can be blank.
//
// If Split cannot find the statements safely, it returns false. That is the
// case for a quoted text or a comment without an end. It is also the case for a
// BEGIN ATOMIC body of Postgres, because the statements of such a body end with
// semicolons.
func Split(s string, syn Syntax) ([]string, bool) {
	var parts []string
	start := 0
	prev := ""
	for i := 0; i < len(s); {
		tok, ok := Next(s, i, syn)
		if !ok {
			return nil, false
		}
		switch {
		case tok.Kind == Punct && s[i] == ';':
			parts = append(parts, s[start:i])
			start = tok.End
			prev = ""
		case tok.Kind == Word:
			word := tok.Text(s)
			if syn.AtomicBodies && WordIs(prev, "BEGIN") && WordIs(word, "ATOMIC") {
				return nil, false
			}
			prev = word
		case !tok.Blank():
			prev = ""
		}
		i = tok.End
	}
	return append(parts, s[start:]), true
}

// FirstStatement returns the text of the first statement that is not empty,
// and the text after the semicolon that ends it. It returns false for a quoted
// text or a comment without an end.
func FirstStatement(s string, syn Syntax) (stmt, rest string, ok bool) {
	s = skipEmpty(s, syn)
	for i := 0; i < len(s); {
		tok, tokOK := Next(s, i, syn)
		if !tokOK {
			return s, "", false
		}
		if tok.Kind == Punct && s[i] == ';' {
			return s[:i], s[tok.End:], true
		}
		i = tok.End
	}
	return s, "", true
}

// skipEmpty returns the text after the spaces, the comments, and the
// semicolons of the empty statements at its start.
func skipEmpty(s string, syn Syntax) string {
	for i := 0; i < len(s); {
		tok, ok := Next(s, i, syn)
		if !ok || (!tok.Blank() && (tok.Kind != Punct || s[i] != ';')) {
			return s[i:]
		}
		i = tok.End
	}
	return ""
}

// FirstWord returns the first word of the first statement that is not empty,
// after its spaces and comments. If that statement starts with no word,
// FirstWord returns "".
func FirstWord(s string, syn Syntax) string {
	for i := 0; i < len(s); {
		tok, ok := Next(s, i, syn)
		switch {
		case !ok:
			return ""
		case tok.Blank(), tok.Kind == Punct && s[i] == ';':
			i = tok.End
		case tok.Kind == Word:
			return tok.Text(s)
		default:
			return ""
		}
	}
	return ""
}

// HasStatement reports whether the text has a statement that is not empty.
// The spaces, the comments, and the semicolons of empty statements do not
// count, because the databases ignore an empty statement.
func HasStatement(s string, syn Syntax) bool {
	for i := 0; i < len(s); {
		tok, _ := Next(s, i, syn)
		if !tok.Blank() && (tok.Kind != Punct || s[i] != ';') {
			return true
		}
		i = tok.End
	}
	return false
}

// IsBlank reports whether the text has only spaces and comments.
func IsBlank(s string, syn Syntax) bool {
	for i := 0; i < len(s); {
		tok, _ := Next(s, i, syn)
		if !tok.Blank() {
			return false
		}
		i = tok.End
	}
	return true
}

// Words returns up to n words of the first statement, with the ASCII letters
// in upper case. The words also include the numbers and each = sign. The other
// tokens are not in the result. With the = signs, a caller can read a SET
// statement.
func Words(s string, syn Syntax, n int) []string {
	var words []string
	for i := 0; i < len(s) && len(words) < n; {
		tok, ok := Next(s, i, syn)
		if !ok {
			break
		}
		text := tok.Text(s)
		switch {
		case tok.Kind == Punct && text == ";":
			return words
		case tok.Kind == Word, tok.Kind == Number, tok.Kind == Other && text == "=":
			words = append(words, upperASCII(text))
		}
		i = tok.End
	}
	return words
}

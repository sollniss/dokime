package mailenv

import (
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// paramSegment is 1 part of a parameter in the extended form of RFC 2231.
type paramSegment struct {
	n        int
	value    string
	extended bool
}

// extendedParam returns the parameter name of the header value v in the
// extended form of RFC 2231. In this form, the name ends with "*". The
// value starts with a charset and can have continuations.
// [mime.ParseMediaType] discards such a parameter in a charset other than
// UTF-8 and US-ASCII, so extendedParam converts the text with the charsets of
// [toUTF8]. If v has no such parameter, or if the parameter does not decode,
// extendedParam returns "".
func extendedParam(charsets CharsetReader, v, name string) string {
	// The key of each segment has a "*".
	if !strings.Contains(v, "*") {
		return ""
	}
	segs := paramSegments(v, name)
	if len(segs) == 0 {
		return ""
	}
	charset := ""
	var b strings.Builder
	for i, s := range segs {
		if s.n != i {
			// A continuation is missing.
			return ""
		}
		value := s.value
		if !s.extended {
			b.WriteString(value)
			continue
		}
		if i == 0 {
			// The first part starts with the charset and the language.
			parts := strings.SplitN(value, "'", 3)
			if len(parts) != 3 {
				return ""
			}
			charset, value = parts[0], parts[2]
		}
		decoded, err := url.PathUnescape(value)
		if err != nil {
			return ""
		}
		b.WriteString(decoded)
	}
	out, err := toUTF8(charsets, charset, []byte(b.String()))
	if err != nil {
		return ""
	}
	return string(out)
}

// paramSegments returns the parts of the parameter name of the header value
// v in the extended form, in the order of their numbers.
func paramSegments(v, name string) []paramSegment {
	var segs []paramSegment
	prefix := strings.ToLower(name) + "*"
	for _, p := range splitParams(v) {
		key, value, ok := strings.Cut(p, "=")
		if !ok {
			continue
		}
		rest, ok := strings.CutPrefix(strings.ToLower(strings.TrimSpace(key)), prefix)
		if !ok {
			continue
		}
		s := paramSegment{value: unquote(strings.TrimSpace(value))}
		if num, ext := strings.CutSuffix(rest, "*"); num == "" {
			// name*=: 1 extended value without continuations.
			s.extended = true
		} else {
			n, err := strconv.Atoi(num)
			if err != nil || n < 0 {
				continue
			}
			s.n, s.extended = n, ext
		}
		segs = append(segs, s)
	}
	slices.SortFunc(segs, func(a, b paramSegment) int { return a.n - b.n })
	return segs
}

// splitParams splits the parameters of a header value at the semicolons
// outside quoted strings. The first part is the media type or the
// disposition.
func splitParams(v string) []string {
	var parts []string
	start, quoted := 0, false
	for i := 0; i < len(v); i++ {
		switch v[i] {
		case '\\':
			if quoted {
				i++
			}
		case '"':
			quoted = !quoted
		case ';':
			if !quoted {
				parts = append(parts, v[start:i])
				start = i + 1
			}
		}
	}
	return append(parts, v[start:])
}

// unquote removes the quotes of a quoted string and its backslash escapes.
func unquote(s string) string {
	if len(s) < 2 || s[0] != '"' || s[len(s)-1] != '"' {
		return s
	}
	var b strings.Builder
	for i := 1; i < len(s)-1; i++ {
		if s[i] == '\\' && i+1 < len(s)-1 {
			i++
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

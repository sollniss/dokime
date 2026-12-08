package mailenv

import (
	"fmt"
	"strings"
	"testing"
)

func TestGlob(t *testing.T) {
	for _, tc := range []struct {
		pattern, s string
		want       bool
	}{
		{"a@example.com", "a@example.com", true},
		{"a@example.com", "b@example.com", false},
		{"*@example.com", "a@example.com", true},
		{"*@example.com", "a@example.org", false},
		{"Confirm*", "Confirm your account", true},
		{"*spam*", "Buy spam now", true},
		{"a*b*b", "ab", false},
		{"a*b*b", "abb", true},
		{"*", "", true},
		{"a*", "", false},
	} {
		if got := glob(tc.pattern, tc.s); got != tc.want {
			t.Errorf("glob(%q, %q) = %v, want %v", tc.pattern, tc.s, got, tc.want)
		}
	}
}

func TestStageOf(t *testing.T) {
	for _, tc := range []struct {
		name string
		m    Matcher
		want Stage
	}{
		{"no matcher", AllOf(), StageData},
		{"recipient", Recipient("a@x"), StageRcpt},
		{"not recipient", Not(Recipient("a@x")), StageRcpt},
		{"any of recipients", AnyOf(Recipient("a@x"), Recipient("b@x")), StageRcpt},
		{"recipient and subject", AllOf(Recipient("a@x"), Subject("s")), StageData},
		{"where", Where("d", func(*Delivery) bool { return true }), StageData},
	} {
		if got := stageOf(tc.m); got != tc.want {
			t.Errorf("%s: stageOf = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestMatcher_String(t *testing.T) {
	m := AllOf(Recipient("a@x"), Not(Subject("hi")), AnyOf(To("b@x"), Cc("c@x")))
	want := `recipient=a@x, not(subject="hi"), anyOf(to=b@x, cc=c@x)`
	if got := m.String(); got != want {
		t.Errorf("String = %q, want %q", got, want)
	}
}

func TestRule_ResultMatcherSelectsNothing(t *testing.T) {
	// At the time of a rule, the delivery has no result yet.
	d := &Delivery{Message: emptyMessage()}
	if Accepted().match(d) || Rejected().match(d) {
		t.Error("a delivery without a result must match neither Accepted nor Rejected")
	}
}

func TestExtendedParam_DecodesRFC2231Forms(t *testing.T) {
	for _, tc := range []struct {
		header, want string
	}{
		{`attachment; filename*=iso-8859-1''%E9t%E9.txt`, "été.txt"},
		{`attachment; filename*=windows-1252'de'%DCbersicht.pdf`, "Übersicht.pdf"},
		{`attachment; filename*0*=iso-8859-1''%E9t; filename*1="e;.txt"`, "éte;.txt"},
		{`attachment; filename*1*=%E9.txt; filename*0*=iso-8859-1''%E9t`, "été.txt"},
		// A missing continuation and a value without a charset do not decode.
		{`attachment; filename*0*=iso-8859-1''a; filename*2=c`, ""},
		{`attachment; filename*=%E9.txt`, ""},
		{`attachment; filename="plain.txt"`, ""},
	} {
		if got := extendedParam(nil, tc.header, "filename"); got != tc.want {
			t.Errorf("extendedParam(%q) = %q, want %q", tc.header, got, tc.want)
		}
	}
}

// FuzzExtendedParam encodes the value of the fuzz input in the extended form
// of RFC 2231, with UTF-8, continuations, quoted parts, mixed key case, and
// parts in another order. extendedParam must return the value. It also
// decodes the raw input as a header without a panic.
func FuzzExtendedParam(f *testing.F) {
	f.Add("été.txt", []byte{3, 7, 0xff})
	f.Add("a;b\"c\\d e'f%g*h", []byte{1, 2, 3, 4, 5, 6})
	f.Add("", []byte{})
	f.Add("report 2026.pdf", []byte{0x80, 4, 9})
	f.Fuzz(func(t *testing.T, value string, layout []byte) {
		_ = extendedParam(nil, value, "filename")

		header := encodeRFC2231("filename", value, layout)
		if got := extendedParam(nil, header, "filename"); got != value {
			t.Errorf("extendedParam(%q) = %q, want %q", header, got, value)
		}
	})
}

// encodeRFC2231 encodes value as the parameter name in the extended form of
// RFC 2231. The bytes of layout choose the parts, their form, and their order.
func encodeRFC2231(name, value string, layout []byte) string {
	next := func() byte {
		if len(layout) == 0 {
			return 0
		}
		b := layout[0]
		layout = layout[1:]
		return b
	}
	// Split the value into parts of 1 to 8 bytes.
	var chunks []string
	for rest := value; rest != ""; {
		n := min(int(next()%8)+1, len(rest))
		chunks = append(chunks, rest[:n])
		rest = rest[n:]
	}
	if len(chunks) == 0 {
		chunks = []string{""}
	}
	parts := make([]string, len(chunks))
	for i, c := range chunks {
		key := fmt.Sprintf("%s*%d", name, i)
		if len(chunks) == 1 && next()&1 != 0 {
			key = name
		}
		if next()&2 != 0 {
			key = strings.ToUpper(key)
		}
		// A part after the first can be a quoted string, if it is printable
		// ASCII.
		if i > 0 && next()&4 != 0 && isPrintableASCII(c) {
			q := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(c)
			parts[i] = key + `="` + q + `"`
			continue
		}
		enc := percentEncodeAttr(c)
		if i == 0 {
			enc = "utf-8''" + enc
		}
		parts[i] = key + "*=" + enc
	}
	// Swap the parts into another order.
	for i := range parts {
		j := int(next()) % len(parts)
		parts[i], parts[j] = parts[j], parts[i]
	}
	return "attachment; size=3; " + strings.Join(parts, "; ") + `; creation-date="x;y"`
}

// percentEncodeAttr encodes each byte that is not an attribute-char of RFC
// 2231.
func percentEncodeAttr(s string) string {
	const attrChars = "!#$&+-.^_`|~"
	var b strings.Builder
	for i := range len(s) {
		c := s[i]
		alnum := 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9'
		if alnum || strings.IndexByte(attrChars, c) >= 0 {
			b.WriteByte(c)
			continue
		}
		fmt.Fprintf(&b, "%%%02X", c)
	}
	return b.String()
}

func isPrintableASCII(s string) bool {
	for i := range len(s) {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

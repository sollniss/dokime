// This file contains the selection of elements and the comparisons of an
// element for the mixin and the check functions. Each compare function returns
// the empty string for a correct element. For an incorrect element, it returns
// the failure message.

package htmlq

import (
	"bytes"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/PuerkitoBio/goquery"
	"github.com/andybalholm/cascadia"
	"golang.org/x/net/html"

	"github.com/sollniss/dokime/assertion"
)

const noElement = "no element matches the selector"

type documentKey struct{}

// document decodes the response body as HTML. The response caches the result,
// so all callers get the same [*goquery.Document].
func document(resp *assertion.Payload) (*goquery.Document, error) {
	return resp.Cached(documentKey{}, func() (*goquery.Document, error) {
		doc, err := goquery.NewDocumentFromReader(bytes.NewReader(resp.Body))
		if err != nil {
			return nil, fmt.Errorf("cannot decode the response body as HTML: %w", err)
		}
		return doc, nil
	})
}

// find returns the elements of the response body that match the CSS selector.
// find compiles the selector itself, because goquery does not report an invalid
// CSS selector.
func find(resp *assertion.Payload, selector string) (*goquery.Selection, error) {
	doc, err := document(resp)
	if err != nil {
		return nil, err
	}
	matcher, err := compileSelector(selector)
	if err != nil {
		return nil, fmt.Errorf("the selector is not valid: %w", err)
	}
	return doc.FindMatcher(matcher), nil
}

// compileSelector returns the compiled CSS selector. A compiled selector only
// reads the document, so all assertions share it. The cache has a limit, so a
// test that builds selectors from data cannot fill the memory.
func compileSelector(selector string) (cascadia.Selector, error) {
	if m, ok := selectors.Load(selector); ok {
		return m.(cascadia.Selector), nil //nolint:errcheck // The cache holds only cascadia.Selector values.
	}
	m, err := cascadia.Compile(selector)
	if err != nil {
		return nil, err
	}
	if selectorCount.Load() < maxCachedSelectors {
		if _, loaded := selectors.LoadOrStore(selector, m); !loaded {
			selectorCount.Add(1)
		}
	}
	return m, nil
}

const maxCachedSelectors = 1024

//nolint:gochecknoglobals // A compiled selector is the same for every test.
var (
	selectors     sync.Map // string -> cascadia.Selector
	selectorCount atomic.Int64
)

// text returns the text of the element with 1 space character between the words
// and without other whitespace.
func text(el *goquery.Selection) string {
	return strings.Join(strings.Fields(el.Text()), " ")
}

func compareCount(sel *goquery.Selection, n int) string {
	if got := sel.Length(); got != n {
		return fmt.Sprintf("expected %d element(s), got %d", n, got)
	}
	return ""
}

func compareText(el *goquery.Selection, want string) string {
	want = strings.Join(strings.Fields(want), " ")
	if got := text(el); got != want {
		return fmt.Sprintf("expected text %q, got %q", want, got)
	}
	return ""
}

func compareTextContains(el *goquery.Selection, part string) string {
	part = strings.Join(strings.Fields(part), " ")
	if got := text(el); !strings.Contains(got, part) {
		return fmt.Sprintf("expected text that contains %q, got %q", part, got)
	}
	return ""
}

func compareAttr(el *goquery.Selection, name, want string) string {
	got, ok := el.Attr(name)
	switch {
	case !ok:
		return fmt.Sprintf(
			"expected attribute %s=%q, but the element has no %s attribute",
			name, want, name,
		)
	case got != want:
		return fmt.Sprintf("expected attribute %s=%q, got %q", name, want, got)
	}
	return ""
}

func compareClass(el *goquery.Selection, classes []string) string {
	for _, c := range classes {
		if !el.HasClass(c) {
			return fmt.Sprintf(
				"expected class %q, got class=%q",
				c, el.AttrOr("class", ""),
			)
		}
	}
	return ""
}

func compareInnerHTML(el *goquery.Selection, want string) string {
	got, err := el.Html()
	if err != nil {
		return fmt.Sprintf("cannot render the element: %v", err)
	}
	normal, err := normalHTML(want, el.Nodes[0])
	if err != nil {
		return fmt.Sprintf("cannot decode expected HTML: %v", err)
	}
	got, normal = strings.TrimSpace(got), strings.TrimSpace(normal)
	if got != normal {
		return fmt.Sprintf("not equal\nexpected:\n%s\ngot:\n%s", normal, got)
	}
	return ""
}

// normalHTML decodes the fragment as the content of the given element and
// renders it again. The result then has the same form as the HTML of goquery.
func normalHTML(fragment string, parent *html.Node) (string, error) {
	nodes, err := html.ParseFragment(strings.NewReader(fragment), parent)
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	for _, n := range nodes {
		if err = html.Render(&buf, n); err != nil {
			return "", err
		}
	}
	return buf.String(), nil
}

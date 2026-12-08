package htmlq

import (
	"strings"
	"testing"

	"github.com/PuerkitoBio/goquery"
)

func TestCompileSelector_CachesValidSelectors(t *testing.T) {
	// A group of selectors matches all its parts. A cached selector gives the
	// same result. An invalid selector fails each time.
	doc, err := goquery.NewDocumentFromReader(strings.NewReader("<h1>a</h1><p>b</p><p>c</p>"))
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		m, cerr := compileSelector("h1, p")
		if cerr != nil {
			t.Fatal(cerr)
		}
		if got := doc.FindMatcher(m).Length(); got != 3 {
			t.Errorf("the group matches %d elements, want 3", got)
		}
	}
	for range 2 {
		if _, cerr := compileSelector("h1["); cerr == nil {
			t.Error("an invalid selector must fail")
		}
	}
	if _, cached := selectors.Load("h1["); cached {
		t.Error("an invalid selector must not go into the cache")
	}
}

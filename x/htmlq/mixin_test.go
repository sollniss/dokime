package htmlq_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/PuerkitoBio/goquery"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/x/htmlq"
)

func handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /page", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<!DOCTYPE html>
<html>
<head><title>Test Page</title></head>
<body>
  <h1>Hello</h1>
  <ul id="items">
    <li class="item first">Alpha</li>
    <li class="item">Beta</li>
    <li class="item">Gamma</li>
  </ul>
  <a href="/next">Next</a>
  <p id="intro">
    Welcome,
    <b class='name'>alice</b>!
  </p>
  <button id="save" class="btn btn-submit" disabled>Save</button>
</body>
</html>`))
	})
	return mux
}

type htmlResp struct {
	httpenv.ResponseBase[*htmlResp]
	htmlq.HTMLExt[*htmlResp]
}

type htmlSession struct {
	dokime.SessionBase[*htmlSession]

	App httpenv.AppOf[*httpenv.DefaultRequest[*htmlResp], *htmlResp]
}

func newHTMLEnv(t *testing.T) *dokime.EnvironmentOf[*htmlSession] {
	t.Helper()
	env, err := dokime.NewCustomEnvironment(
		func(_ *testing.T, s *dokime.FactoryContext) *htmlSession {
			return &htmlSession{
				App: httpenv.NewAppOf[*httpenv.DefaultRequest[*htmlResp], *htmlResp](s, handler()),
			}
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestHTMLAsserter_GetReturnsSelection(t *testing.T) {
	newHTMLEnv(t).Run(t, func(s *htmlSession) {
		var texts []string
		s.App.GET("/page").Expect().HTML("#items .item").Get().
			Each(func(_ int, sel *goquery.Selection) {
				texts = append(texts, sel.Text())
			})

		expected := []string{"Alpha", "Beta", "Gamma"}
		if len(texts) != len(expected) {
			t.Fatalf("expected %d items, got %d", len(expected), len(texts))
		}
		for i, want := range expected {
			if texts[i] != want {
				t.Errorf("item %d: expected %q, got %q", i, want, texts[i])
			}
		}
	})
}

func TestHTMLExt_PassesOnMatchingElements(t *testing.T) {
	newHTMLEnv(t).Run(t, func(s *htmlSession) {
		s.App.GET("/page").Expect().
			Status(http.StatusOK).
			HTML("h1").Exists().
			HTML("h1").Text("Hello").
			HTML("h2").None().
			HTML("#items .item").Count(3).
			HTML("#items .item").Text("Alpha"). // The first element.
			HTML("#items .item").At(1).Text("Beta").
			HTML("#items .item").At(-1).Text("Gamma").
			HTML("#items > li:nth-of-type(2)").Text("Beta").
			HTML("#items .item").Class("item", "first").
			HTML("a").Attr("href", "/next").
			HTML("#save").Attr("disabled", "").
			HTML("#save").Class("btn", "btn-submit").
			HTML("#intro").Text("Welcome,\n alice!").
			HTML("#intro").TextContains("alice").
			HTML("#intro").InnerHTML(`Welcome,
    <b class="name">alice</b>!`).
			HTML("#items").At(0).TextContains("Beta")
	})
}

func TestHTMLExt_FailsOnMismatch(t *testing.T) {
	cases := map[string]struct {
		assert func(r *htmlResp)
		want   string
	}{
		"Exists": {
			func(r *htmlResp) { r.HTML("h2").Exists() },
			"HTML(h2).Exists: assert: no element matches the selector",
		},
		"None": {
			func(r *htmlResp) { r.HTML("h1").None() },
			"HTML(h1).None(): assert: expected no element, got 1",
		},
		"Count": {
			func(r *htmlResp) { r.HTML(".item").Count(2) },
			"HTML(.item).Count(2): assert: expected 2 element(s), got 3",
		},
		"Text": {
			func(r *htmlResp) { r.HTML("h1").Text("Bye") },
			`HTML(h1).Text: assert: expected text "Bye", got "Hello"`,
		},
		"Text none": {
			func(r *htmlResp) { r.HTML("h2").Text("x") },
			"HTML(h2).Text: assert: no element matches the selector",
		},
		"TextContains": {
			func(r *htmlResp) { r.HTML("h1").TextContains("x") },
			`expected text that contains "x", got "Hello"`,
		},
		"Attr": {
			func(r *htmlResp) { r.HTML("a").Attr("href", "/x") },
			`HTML(a).Attr: assert: expected attribute href="/x", got "/next"`,
		},
		"Attr none": {func(r *htmlResp) { r.HTML("a").Attr("rel", "x") }, "the element has no rel attribute"},
		"Class": {
			func(r *htmlResp) { r.HTML("#save").Class("btn", "big") },
			`HTML(#save).Class: assert: expected class "big", got class="btn btn-submit"`,
		},
		"InnerHTML": {
			func(r *htmlResp) { r.HTML("h1").InnerHTML("<b>Hello</b>") },
			"HTML(h1).InnerHTML: assert: not equal",
		},
		"At": {
			func(r *htmlResp) { r.HTML(".item").At(5).Text("x") },
			"HTML(.item).At(5).Text: assert: no element at index 5: the selector matches 3 element(s)",
		},
		"selector": {
			func(r *htmlResp) { r.HTML("h1[").Exists() },
			"HTML(h1[).Exists: decode: the selector is not valid",
		},
	}
	env := newHTMLEnv(t)
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			failed, output := dokimetest.FailedOutput(func(t *testing.T) {
				env.Run(t, func(s *htmlSession) { c.assert(s.App.GET("/page").Expect()) })
			})
			if !failed || !strings.Contains(output, c.want) {
				t.Errorf("failed = %v, want %q in output:\n%s", failed, c.want, output)
			}
		})
	}
}

func TestHTMLExt_ChainStopsAfterFailure(t *testing.T) {
	env := newHTMLEnv(t)
	failed, output := dokimetest.FailedOutput(func(t *testing.T) {
		env.Run(t, func(s *htmlSession) {
			s.App.GET("/page").Expect().
				HTML("h1").Text("Bye").
				HTML("h1").Text("Other")
		})
	})
	if !failed || strings.Contains(output, "Other") {
		t.Errorf("failed = %v, output:\n%s", failed, output)
	}

	// The Get method stops the test after a failed assertion. It does the same for a
	// CSS selector that is invalid.
	for name, use := range map[string]func(r *htmlResp){
		"after failure": func(r *htmlResp) { r.Status(http.StatusTeapot).HTML("h1").Get() },
		"selector":      func(r *htmlResp) { r.HTML("h1[").Get() },
	} {
		t.Run(name, func(t *testing.T) {
			continued := false
			stopped := dokimetest.Failed(func(t *testing.T) {
				env.Run(t, func(s *htmlSession) {
					use(s.App.GET("/page").Expect())
					continued = true
				})
			})
			if !stopped || continued {
				t.Errorf("failed = %v, continued = %v", stopped, continued)
			}
		})
	}
}

func TestHTMLExt_DecodesTheBodyOnce(t *testing.T) {
	newHTMLEnv(t).Run(t, func(s *htmlSession) {
		// All queries on 1 response use the same *goquery.Document, also from
		// the workers of Concurrent.
		resp := s.App.GET("/page").Expect()
		doc := resp.Document()
		if resp.Document() != doc {
			t.Error("Document decoded the body again")
		}
		root := doc.Nodes[0]
		for _, sel := range []*goquery.Selection{
			resp.HTML("h1").Get(),
			resp.HTML(".item").At(1).Get(),
		} {
			node := sel.Nodes[0]
			for node.Parent != nil {
				node = node.Parent
			}
			if node != root {
				t.Error("HTML decoded the body again")
			}
		}

		// A different response has its own *goquery.Document.
		if s.App.GET("/page").Expect().Document() == doc {
			t.Error("2 responses share 1 document")
		}

		docs := s.Concurrent(8, func(dokime.TestingT, *htmlSession, int) *goquery.Document {
			resp.HTML("h1").Text("Hello")
			return resp.Document()
		})
		for _, d := range docs {
			if d != doc {
				t.Error("a worker decoded the body again")
			}
		}
	})
}

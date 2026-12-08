package htmlq_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sollniss/dokime/assertion"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/x/htmlq"
)

// The check functions need no response mixin. These tests use the default
// session of httpenv.Run.

func TestCheck_PassesOnMatchingElements(t *testing.T) {
	httpenv.Run(t, handler(), func(s *httpenv.Session) {
		s.App.GET("/page").Expect().Status(http.StatusOK).Check(
			htmlq.Exists("h1"),
			htmlq.None("h2"),
			htmlq.Count("#items .item", 3),
			htmlq.Text("h1", "Hello"),
			htmlq.TextContains("#intro", "alice"),
			htmlq.Attr("a", "href", "/next"),
			htmlq.Class("#save", "btn", "btn-submit"),
			htmlq.InnerHTML("#items > li:nth-of-type(2)", "Beta"),
		)
	})
}

func TestCheck_FailsOnMismatch(t *testing.T) {
	cases := map[string]struct {
		check assertion.PayloadCheck
		want  string
	}{
		"Exists":       {htmlq.Exists("h2"), "Check: assert: HTML(h2).Exists: no element matches the selector"},
		"None":         {htmlq.None("h1"), "HTML(h1).None: expected 0 element(s), got 1"},
		"Count":        {htmlq.Count(".item", 2), "HTML(.item).Count: expected 2 element(s), got 3"},
		"Text":         {htmlq.Text("h1", "Bye"), `HTML(h1).Text: expected text "Bye", got "Hello"`},
		"TextContains": {htmlq.TextContains("h1", "x"), `HTML(h1).TextContains: expected text that contains "x"`},
		"Attr":         {htmlq.Attr("a", "href", "/x"), `HTML(a).Attr: expected attribute href="/x", got "/next"`},
		"Class":        {htmlq.Class("#save", "big"), `HTML(#save).Class: expected class "big"`},
		"InnerHTML":    {htmlq.InnerHTML("h1", "<b>Hello</b>"), "HTML(h1).InnerHTML: not equal"},
		"selector":     {htmlq.Exists("h1["), "HTML(h1[).Exists: the selector is not valid"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			failed, output := dokimetest.FailedOutput(func(t *testing.T) {
				httpenv.Run(t, handler(), func(s *httpenv.Session) {
					s.App.GET("/page").Expect().Check(c.check)
				})
			})
			if !failed || !strings.Contains(output, c.want) {
				t.Errorf("failed = %v, want %q in output:\n%s", failed, c.want, output)
			}
		})
	}
}

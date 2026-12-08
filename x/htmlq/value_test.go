package htmlq_test

import (
	"strings"
	"testing"

	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/x/htmlq"
)

func TestOf_AssertsWithoutSession(t *testing.T) {
	page := []byte(`<html><body><h1>alice</h1><ul><li class="tag">a</li><li class="tag">b</li></ul></body></html>`)

	htmlq.Of(t, page).
		HTML("h1").Text("alice").
		HTML("li.tag").Count(2).
		HTML("li.tag").At(1).Text("b")

	if got := htmlq.Of(t, page).HTML("h1").Get().Text(); got != "alice" {
		t.Errorf("Get().Text() = %q, want %q", got, "alice")
	}
}

func TestOf_FailureShowsSelectorAndBody(t *testing.T) {
	failed, output := dokimetest.FailedOutput(func(t *testing.T) {
		htmlq.Of(t, []byte(`<h1>bob</h1>`)).
			HTML("h1").Text("alice").
			HTML("h1").Text("carol") // The chain failed, so this assertion does nothing.
	})
	if !failed {
		t.Fatal("expected the test to fail")
	}
	for _, want := range []string{
		`htmlq.Of: HTML(h1).Text: assert:`,
		`body: <h1>bob</h1>`,
	} {
		if !strings.Contains(output, want) {
			t.Errorf("output does not contain %q:\n%s", want, output)
		}
	}
	if strings.Contains(output, "carol") {
		t.Errorf("an assertion after the first failure ran:\n%s", output)
	}
}

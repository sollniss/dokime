package jsonq_test

import (
	"strings"
	"testing"

	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/x/jsonq"
)

func TestOf_AssertsWithoutSession(t *testing.T) {
	body := []byte(`{"user": {"name": "alice"}, "items": [1, 2, 3]}`)

	jsonq.Of(t, body).
		JSON("user.name").String("alice").
		JSON("items.#").Int(3).
		JSON("missing").None()

	if got := jsonq.Of(t, body).JSON("items.1").Get().Int(); got != 2 {
		t.Errorf("Get().Int() = %d, want 2", got)
	}
}

func TestOf_FailureShowsPathAndBody(t *testing.T) {
	failed, output := dokimetest.FailedOutput(func(t *testing.T) {
		jsonq.Of(t, []byte(`{"name": "bob"}`)).
			JSON("name").String("alice").
			JSON("name").String("carol") // The chain failed, so this assertion does nothing.
	})
	if !failed {
		t.Fatal("expected the test to fail")
	}
	for _, want := range []string{
		`jsonq.Of: JSON(name).String: assert:`,
		`body: {"name": "bob"}`,
	} {
		if !strings.Contains(output, want) {
			t.Errorf("output does not contain %q:\n%s", want, output)
		}
	}
	if strings.Contains(output, "carol") {
		t.Errorf("an assertion after the first failure ran:\n%s", output)
	}
}

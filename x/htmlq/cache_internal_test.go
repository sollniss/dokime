package htmlq

import (
	"testing"

	"github.com/sollniss/dokime/assertion"
)

func TestDocument_SharedWithCheckFunctions(t *testing.T) {
	// The check functions read the *goquery.Document that the payload keeps.
	// The mixin reads the same one.
	payload := &assertion.Payload{T: t, Body: []byte(`<html><body><h1>Hello</h1></body></html>`)}

	doc, err := document(payload)
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := document(payload); again != doc {
		t.Error("document decoded the body again")
	}
	if err = Text("h1", "Hello")(payload); err != nil {
		t.Errorf("Text: %v", err)
	}

	sel, err := find(payload, "h1")
	if err != nil {
		t.Fatal(err)
	}
	node := sel.Nodes[0]
	for node.Parent != nil {
		node = node.Parent
	}
	if node != doc.Nodes[0] {
		t.Error("find decoded the body again")
	}
}

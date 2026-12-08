package engine

import (
	"context"
	"testing"
	"time"
)

type testCore struct{ Session[testCore] }

type testSpan string

func (s testSpan) ID() string { return string(s) }

// withSpanID returns a node with a span ID, as the server side of a protocol
// gets it from a header.
func withSpanID(ctx context.Context, id string) context.Context {
	return &node[testCore]{Context: ctx, spanID: id}
}

func TestSpanIDFromContext_ReadsAllForms(t *testing.T) {
	ctx := t.Context()
	if _, ok := SpanIDFromContext(ctx); ok {
		t.Error("a context without a span must report false")
	}
	if id, ok := SpanIDFromContext(withSpanID(ctx, "7")); !ok || id != "7" {
		t.Errorf("string form: got %q, %v", id, ok)
	}
	if id, ok := SpanIDFromContext(RequestContext[testCore](ctx, nil, testSpan("8"), nil)); !ok || id != "8" {
		t.Errorf("span of a send: got %q, %v", id, ok)
	}
	if id, ok := SpanIDFromContext(&node[testCore]{Context: ctx, spanID: "9"}); !ok || id != "9" {
		t.Errorf("span ID from a header: got %q, %v", id, ok)
	}
	if _, ok := SpanIDFromContext(withSpanID(ctx, "")); ok {
		t.Error("an empty ID must report false")
	}
	if _, ok := SpanIDFromContext(RequestContext[testCore](ctx, nil, testSpan(""), nil)); ok {
		t.Error("a span with an empty ID must report false")
	}
}

func TestNode_BehavesAsChainOfWithValue(t *testing.T) {
	sess := &Session[testCore]{}
	parent, cancel := context.WithCancel(WithSession(withSpanID(t.Context(), "outer"), sess))

	// Nil fields fall back to the parent.
	empty := RequestContext[testCore](parent, nil, nil, nil)
	if got, _ := FromContext[testCore](empty); got != sess {
		t.Error("the session of the parent is not visible")
	}
	if id, _ := SpanIDFromContext(empty); id != "outer" {
		t.Errorf("span ID %q, want the ID of the parent", id)
	}
	if _, ok := RequestValue(empty); ok {
		t.Error("marks that are not set must be nil")
	}

	// Non-nil fields hide the values of the parent.
	inner := &Session[testCore]{}
	ctx := &node[testCore]{Context: parent, session: inner, spanID: "inner", value: uint8(3)}
	if got, _ := FromContext[testCore](ctx); got != inner {
		t.Error("the session of the context does not hide the session of the parent")
	}
	if id, _ := SpanIDFromContext(ctx); id != "inner" {
		t.Errorf("span ID %q, want inner", id)
	}
	if v, _ := RequestValue(ctx); v != uint8(3) {
		t.Error("the marks are not set")
	}

	// A context that derives from it gets the values and the cancellation.
	child, stop := context.WithCancel(context.WithoutCancel(ctx))
	defer stop()
	if id, _ := SpanIDFromContext(child); id != "inner" {
		t.Errorf("span ID through WithoutCancel %q, want inner", id)
	}
	derived, stopDerived := context.WithCancel(ctx)
	defer stopDerived()
	cancel()
	select {
	case <-derived.Done():
	case <-time.After(time.Second):
		t.Fatal("the cancellation of the parent did not reach the derived context")
	}
	if child.Err() != nil {
		t.Error("WithoutCancel must not cancel")
	}
}

func TestAttach_ResolvesIDsInTheTree(t *testing.T) {
	root := &testCore{}
	InitRoot(&root.Session, root, RootConfig[testCore]{})
	child := &testCore{}
	InitChild(&child.Session, child, &root.Session)

	ctx := Attach(t.Context(), &root.Session, ID(&child.Session), "5")
	got, ok := FromContext[testCore](ctx)
	if !ok || Owner(got) != child {
		t.Errorf("Attach resolved %v, %v; want the child session", got, ok)
	}
	if id, _ := SpanIDFromContext(ctx); id != "5" {
		t.Errorf("span ID %q, want 5", id)
	}
	if Attach(t.Context(), &root.Session, "", "") != t.Context() {
		t.Error("Attach without IDs must return the context")
	}
	if _, found := FromContext[testCore](Attach(t.Context(), &root.Session, "99", "")); found {
		t.Error("an unknown session ID must not resolve")
	}
	if Of[testCore](child) != &child.Session {
		t.Error("Of must return the embedded session")
	}
}

func TestAttach_NilSessionKeepsOnlyTheSpan(t *testing.T) {
	ctx := Attach[testCore](t.Context(), nil, "1", "7")
	if _, ok := FromContext[testCore](ctx); ok {
		t.Error("a nil session must resolve no session")
	}
	if id, ok := SpanIDFromContext(ctx); !ok || id != "7" {
		t.Errorf("span: got %q, %v", id, ok)
	}
	if got := Attach[testCore](t.Context(), nil, "1", ""); got != t.Context() {
		t.Error("without a span and a resolved session, Attach must return ctx")
	}
}

func TestWithUntracked_MarksTheContextAndItsChildren(t *testing.T) {
	ctx := t.Context()
	if Untracked(ctx) {
		t.Fatal("a plain context must not have the mark")
	}
	marked := WithUntracked[testCore](ctx)
	if !Untracked(marked) {
		t.Fatal("WithUntracked must set the mark")
	}
	if WithUntracked[testCore](marked) != marked {
		t.Error("WithUntracked on a marked context must return it")
	}
	sess := &Session[testCore]{}
	child := RequestContext[testCore](marked, sess, testSpan("1"), nil)
	if !Untracked(child) {
		t.Error("a node that derives from a marked context must keep the mark")
	}
	if got, _ := FromContext[testCore](child); got != sess {
		t.Error("the mark must not hide the session")
	}
}

func TestCause_PrefersContextThenActiveThenRoot(t *testing.T) {
	root := &testCore{}
	InitRoot(&root.Session, root, RootConfig[testCore]{})
	child := &testCore{}
	InitChild(&child.Session, child, &root.Session)
	other := &testCore{}
	InitChild(&other.Session, other, &root.Session)

	ctx := t.Context()
	if got := Cause(ctx, &root.Session); got != root {
		t.Error("without a session in the context and no active sub-test, Cause must return the root")
	}
	SetActive(&root.Session, child)
	if got := Cause(ctx, &root.Session); got != child {
		t.Error("without a session in the context, Cause must return the active sub-test")
	}
	if got := Cause(WithSession(ctx, &other.Session), &root.Session); got != other {
		t.Error("the session in the context must win over the active sub-test")
	}
	if got := Cause[testCore](ctx, nil); got != nil {
		t.Error("without a root and a session in the context, Cause must return nil")
	}
}

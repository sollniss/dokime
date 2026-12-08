package engine

import (
	"context"
	"io"
	"runtime/trace"
	"strings"
	"testing"
	"unicode/utf8"
)

// startTrace runs an execution trace until the end of the test. If a trace
// already runs, for example from go test -trace, startTrace uses it.
func startTrace(t *testing.T) {
	t.Helper()
	if trace.IsEnabled() {
		return
	}
	if err := trace.Start(io.Discard); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(trace.Stop)
}

func newTracedRoot(t *testing.T) *Session[testCore] {
	t.Helper()
	core := &testCore{}
	InitRoot(&core.Session, core, RootConfig[testCore]{})
	InitBase(t.Context(), &core.Session)
	StartSessionTask(&core.Session, "session", "test", t.Name())
	if core.task == nil {
		t.Fatal("a session that starts during a trace must get a task")
	}
	return &core.Session
}

type otherKey struct{}

func TestTrace_NodeKeepsTheValuesOfTheParent(t *testing.T) {
	startTrace(t)
	s := newTracedRoot(t)
	parent := context.WithValue(t.Context(), otherKey{}, "v")
	ctx := WithSession(parent, s)
	if ctx.(*node[testCore]).trace == nil {
		t.Fatal("the context of a session with a task must hold the task")
	}
	if got := ctx.Value(otherKey{}); got != "v" {
		t.Errorf("value of the parent: got %v, want v", got)
	}
	if got, ok := FromContext[testCore](ctx); !ok || got != s {
		t.Errorf("session: got %p, %v, want %p", got, ok, s)
	}
}

func TestTrace_ChildSessionTaskHasTheParentTask(t *testing.T) {
	startTrace(t)
	root := newTracedRoot(t)
	child := &testCore{}
	InitChild(&child.Session, child, root)
	StartSessionTask(&child.Session, "session", "test", "child")
	if child.task == nil || child.task == root.task {
		t.Fatal("a sub-session must get its own task")
	}
	// The context of the child task descends from the context of the root
	// task, so the trace links the 2 tasks.
	if child.task.ctx.Value(otherKey{}) != nil {
		t.Error("the context of a task must hold no other value")
	}
}

func TestTrace_SpanTaskGoesToTheServerSide(t *testing.T) {
	startTrace(t)
	s := newTracedRoot(t)
	StartSpanTask(s, "1", "span", "span", "Request(GET /a)")
	want := s.tree.spans.load("1").ctx

	client := RequestContext[testCore](WithSession(t.Context(), s), nil, testSpan("1"), nil)
	if got := client.(*node[testCore]).trace; got != want {
		t.Error("the client side must get the task of the span")
	}
	server := Attach(t.Context(), s, ID(s), "1")
	if got := server.(*node[testCore]).trace; got != want {
		t.Error("the server side must get the task of the span")
	}
	// A span without a task gets the task of the session.
	server = Attach(t.Context(), s, ID(s), "2")
	if got := server.(*node[testCore]).trace; got != s.task.ctx {
		t.Error("the server side of a span without a task must get the task of the session")
	}
}

func TestTrace_SessionEndEndsOpenSpanTasks(t *testing.T) {
	startTrace(t)
	s := newTracedRoot(t)
	StartSpanTask(s, "1", "span", "span", "a")
	StartSpanTask(s, "2", "span", "span", "b")
	EndSpanTask(s, "1")
	EndSpanTask(s, "1")
	if got := s.tree.spans.open.Load(); got != 1 {
		t.Fatalf("open span tasks: got %d, want 1", got)
	}
	EndBase(s)
	if got := s.tree.spans.open.Load(); got != 0 {
		t.Errorf("open span tasks after the end of the session: got %d, want 0", got)
	}
	if !s.task.ended.Load() {
		t.Error("the end of the session must end its task")
	}
}

func TestTrace_NoTaskWithoutTrace(t *testing.T) {
	if trace.IsEnabled() {
		t.Skip("a trace runs")
	}
	core := &testCore{}
	InitRoot(&core.Session, core, RootConfig[testCore]{})
	StartSessionTask(&core.Session, "session", "test", t.Name())
	StartSpanTask(&core.Session, "1", "span", "span", "a")
	if core.task != nil || core.tree.spans.open.Load() != 0 {
		t.Error("without a trace, no task must start")
	}
	if WithSession(t.Context(), &core.Session).(*node[testCore]).trace != nil {
		t.Error("without a trace, the context must hold no task")
	}
}

func TestLogParts_SplitsAtTheStartsOfRunes(t *testing.T) {
	msg := strings.Repeat("a", MaxLogSize-1) + "é" + strings.Repeat("ü", 600)
	parts := logParts(msg)
	if len(parts) != 3 || strings.Join(parts, "") != msg {
		t.Fatalf("got %d parts, want 3 that join to the message", len(parts))
	}
	for i, p := range parts {
		if len(p) > MaxLogSize || !utf8.ValidString(p) {
			t.Errorf("part %d: %d bytes, valid UTF-8 %v", i, len(p), utf8.ValidString(p))
		}
	}
	if got := logParts(""); len(got) != 1 || got[0] != "" {
		t.Errorf("an empty message must be 1 empty part, got %q", got)
	}
}

func TestLogParts_SplitsTextWithoutStartsOfRunes(t *testing.T) {
	// Each byte 0x80 continues a rune, so no part has the start of a rune.
	msg := strings.Repeat("\x80", 2*MaxLogSize+5)
	parts := logParts(msg)
	if len(parts) != 3 || strings.Join(parts, "") != msg {
		t.Fatalf("got %d parts, want 3 that join to the message", len(parts))
	}
	for i, p := range parts {
		if len(p) > MaxLogSize {
			t.Errorf("part %d: %d bytes, want at most %d", i, len(p), MaxLogSize)
		}
	}
}

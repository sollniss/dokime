package engine

import (
	"context"
	"runtime/pprof"
	"strings"
	"testing"
)

type labelsTestKey struct{}

// labelledTree returns a root session and a child session with the labels
// that the testing package gives a test and its sub-test.
func labelledTree(t *testing.T, rootName, childName string) (root, child *testCore) {
	t.Helper()
	root, child = &testCore{}, &testCore{}
	InitRoot(&root.Session, root, RootConfig[testCore]{})
	InitChild(&child.Session, child, &root.Session)
	ctx := t.Context()
	InitBase(pprof.WithLabels(ctx, pprof.Labels("test.iter", "0", "test.name", rootName)), &root.Session)
	InitBase(pprof.WithLabels(ctx, pprof.Labels("test.iter", "0", "test.name", childName)), &child.Session)
	t.Cleanup(func() {
		EndBase(&child.Session)
		EndBase(&root.Session)
	})
	return root, child
}

// goroutineLabelsHold reports whether a goroutine has the label test.name with
// the value name, from the goroutine profile.
func goroutineLabelsHold(t *testing.T, name string) bool {
	t.Helper()
	var b strings.Builder
	if err := pprof.Lookup("goroutine").WriteTo(&b, 1); err != nil {
		t.Fatal(err)
	}
	return strings.Contains(b.String(), `"test.name":"`+name+`"`)
}

func TestAttach_RequestOfSubSessionHasItsLabels(t *testing.T) {
	root, child := labelledTree(t, "TestLabelsRoot", "TestLabelsRoot/child")
	server := context.WithValue(Base(&root.Session), labelsTestKey{}, "server value")

	ctx := Attach(server, &root.Session, ID(&child.Session), "")
	if v, _ := pprof.Label(ctx, "test.name"); v != "TestLabelsRoot/child" {
		t.Errorf("test.name label %q, want the label of the child session", v)
	}
	if ctx.Value(labelsTestKey{}) != "server value" {
		t.Error("the other values of the server context are not visible")
	}

	// The application adds its own labels on top of the labels of the session.
	pprof.Do(ctx, pprof.Labels("app", "orders"), func(ctx context.Context) {
		if v, _ := pprof.Label(ctx, "test.name"); v != "TestLabelsRoot/child" {
			t.Errorf("test.name label %q in pprof.Do, want the label of the child session", v)
		}
		if v, _ := pprof.Label(ctx, "app"); v != "orders" {
			t.Errorf("app label %q, want orders", v)
		}
	})
}

func TestLabelGoroutine_SetsTheLabelsOfTheSession(t *testing.T) {
	root, child := labelledTree(t, "TestLabelGoroutineRoot", "TestLabelGoroutineRoot/child")
	ctx := Attach(Base(&root.Session), &root.Session, ID(&child.Session), "")

	labelled, stop := make(chan struct{}), make(chan struct{})
	go func() {
		defer LabelGoroutine(ctx)()
		close(labelled)
		<-stop
	}()
	defer close(stop)
	<-labelled
	if !goroutineLabelsHold(t, "TestLabelGoroutineRoot/child") {
		t.Error("the handler goroutine does not have the labels of the child session")
	}
}

func TestLabelGoroutine_RestoresTheLabelsOfTheServer(t *testing.T) {
	root, child := labelledTree(t, "TestLabelRestoreRoot", "TestLabelRestoreRoot/child")
	ctx := Attach(Base(&root.Session), &root.Session, ID(&child.Session), "")

	restoredCh, stop := make(chan struct{}), make(chan struct{})
	go func() {
		LabelGoroutine(ctx)()
		close(restoredCh)
		<-stop
	}()
	defer close(stop)
	<-restoredCh
	if goroutineLabelsHold(t, "TestLabelRestoreRoot/child") {
		t.Error("the goroutine keeps the labels of the child session after restore")
	}
	if !goroutineLabelsHold(t, "TestLabelRestoreRoot") {
		t.Error("the goroutine does not have the labels of the server session after restore")
	}
}

func TestLabelGoroutine_SessionWithoutLabelsChangesNothing(t *testing.T) {
	root, child := &testCore{}, &testCore{}
	InitRoot(&root.Session, root, RootConfig[testCore]{})
	InitChild(&child.Session, child, &root.Session)
	InitBase(t.Context(), &child.Session)
	t.Cleanup(func() { EndBase(&child.Session) })
	server := pprof.WithLabels(t.Context(), pprof.Labels("server", "yes"))

	ctx := Attach(server, &root.Session, ID(&child.Session), "")
	if v, _ := pprof.Label(ctx, "server"); v != "yes" {
		t.Errorf("server label %q, want the label of the server context", v)
	}
	if ctx.Value(labelsKey{}) != nil {
		t.Error("a session without labels must not mark the context for new labels")
	}
	LabelGoroutine(ctx)() // Must not panic.
}

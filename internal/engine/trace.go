// This file contains the tasks of the execution trace. If a trace runs when a
// session starts, the session gets a task. A span gets a child task of the
// task of its session. The node of a context holds the task, so the regions,
// logs, and tasks of the application nest under the session or the span.
//
// If no trace runs, each function returns at once. Then the tasks need no
// allocation.

package engine

import (
	"context"
	"runtime/trace"
	"sync"
	"sync/atomic"
	"unicode/utf8"
)

// MaxLogSize is the size of the longest message of 1 log that the runtime
// keeps. The runtime cuts a longer message without a mark.
const MaxLogSize = 1024

// traceLogMore is the category of a log that continues the previous log of its
// goroutine in its task. See [Log].
const traceLogMore = "dokime.more"

// Log logs message with the category category into the task of ctx. A
// message longer than [MaxLogSize] goes into 2 or more logs: the first log has
// category, and each next log has the category "dokime.more". A program that
// reads the trace joins them. Log splits the message only at the start of a
// rune.
func Log(ctx context.Context, category, message string) {
	for i, part := range logParts(message) {
		if i > 0 {
			category = traceLogMore
		}
		trace.Log(ctx, category, part)
	}
}

// logParts splits message into parts of at most [MaxLogSize] bytes, at the
// starts of runes. A message that is not UTF-8 text can have no start of a
// rune in a part, so then the part has [MaxLogSize] bytes. An empty message
// is 1 empty part.
func logParts(message string) []string {
	var parts []string
	for len(message) > MaxLogSize {
		n := MaxLogSize
		for n > 0 && !utf8.RuneStart(message[n]) {
			n--
		}
		if n == 0 {
			n = MaxLogSize
		}
		parts = append(parts, message[:n])
		message = message[n:]
	}
	return append(parts, message)
}

// traceHandler is the type of the region of [StartHandlerRegion].
const traceHandler = "dokime.Handler"

// StartHandlerRegion starts the region "dokime.Handler" in the task of ctx and
// returns the function that ends it. ctx is the context of the server side of
// a request, from [Attach]. The region shows the goroutine and the time of the
// handler of the request. If no trace runs, or if ctx holds no task of dokime,
// StartHandlerRegion starts no region.
func StartHandlerRegion(ctx context.Context) (end func()) {
	if !trace.IsEnabled() || ctx.Value(traceKey{}) == nil {
		return func() {}
	}
	return trace.StartRegion(ctx, traceHandler).End
}

// TaskGroup is a task of the execution trace that holds the tasks of other
// work. A nil *TaskGroup is valid and holds nothing.
type TaskGroup struct{ t *task }

// StartTaskGroup starts a task of the type kind as a child of the task of s.
// The task logs name with the category category. If no trace runs,
// StartTaskGroup returns nil.
func StartTaskGroup[C any](s *Session[C], kind, category, name string) *TaskGroup {
	if !trace.IsEnabled() {
		return nil
	}
	return &TaskGroup{t: newTask(s.task, kind, category, name)}
}

// End ends the task of g.
func (g *TaskGroup) End() {
	if g != nil {
		g.t.end()
	}
}

// StartWorkerTask starts a task of the type kind as a child of g, for a worker
// session s. The task becomes the task of s, so the spans of s are children of
// the task. StartWorkerTask returns ctx with the task, for the work of s, and
// the function that ends the task. Call it on the goroutine of the worker. If
// g is nil, StartWorkerTask returns ctx and a function that does nothing.
func StartWorkerTask[C any](
	ctx context.Context, s *Session[C], g *TaskGroup, kind, category, name string,
) (context.Context, func()) {
	if g == nil {
		return ctx, func() {}
	}
	s.task = newTask(g.t, kind, category, name)
	return &node[C]{Context: ctx, trace: s.task.ctx}, s.task.end
}

// task is 1 task of the execution trace.
type task struct {
	// ctx holds only the task and the tasks of its parents. Its root is
	// context.Background, so a lookup in ctx finds no other value.
	ctx   context.Context //nolint:containedctx // The node of a context asks this context for the task.
	task  *trace.Task
	ended atomic.Bool
}

// newTask starts a task of the type kind, as a child of the task of parent.
// parent can be nil. The task logs name with the category category.
func newTask(parent *task, kind, category, name string) *task {
	pctx := context.Background()
	if parent != nil {
		pctx = parent.ctx
	}
	ctx, tt := trace.NewTask(pctx, kind)
	trace.Log(ctx, category, name)
	return &task{ctx: ctx, task: tt}
}

// end ends the task. Only the first call has an effect.
func (k *task) end() {
	if k != nil && k.ended.CompareAndSwap(false, true) {
		k.task.End()
	}
}

// context returns the context with the task, or nil for a nil task.
func (k *task) context() context.Context {
	if k == nil {
		return nil
	}
	return k.ctx
}

// spanTask is the task of 1 span, with the ID of the session that started the
// span.
type spanTask struct {
	*task

	session string
}

// spanTasks holds the open tasks of the spans of 1 session tree.
type spanTasks struct {
	m sync.Map // span ID → *spanTask.
	// open counts the entries of m, so a tree without span tasks skips the
	// lookups.
	open atomic.Int64
}

func (st *spanTasks) load(id string) *task {
	if st.open.Load() == 0 {
		return nil
	}
	v, ok := st.m.Load(id)
	if !ok {
		return nil
	}
	return v.(*spanTask).task //nolint:errcheck // The map only stores span tasks.
}

// StartSessionTask starts the task of s, as a child of the task of the parent
// session. kind is the type of the task. The task logs the name of the test
// with the category category. If no trace runs, StartSessionTask does nothing.
// [EndBase] ends the task.
func StartSessionTask[C any](s *Session[C], kind, category, name string) {
	if !trace.IsEnabled() {
		return
	}
	var parent *task
	if s.parent != nil {
		parent = s.parent.task
	}
	s.task = newTask(parent, kind, category, name)
}

// StartSpanTask starts the task of the span with the ID id, as a child of the
// task of s. kind is the type of the task. The task logs the label of the span
// with the category category. [RequestContext] and [Attach] put the task into
// the context of the work. If no trace runs, StartSpanTask does nothing.
// [EndSpanTask] or the end of s ends the task.
func StartSpanTask[C any](s *Session[C], id, kind, category, label string) {
	if !trace.IsEnabled() || s.tree == nil {
		return
	}
	st := &spanTask{task: newTask(s.task, kind, category, label), session: s.id}
	if _, loaded := s.tree.spans.m.LoadOrStore(id, st); loaded {
		st.end()
		return
	}
	s.tree.spans.open.Add(1)
}

// SpanTaskLog logs message with the category category into the task of the
// span with the ID id. If the span has no open task, SpanTaskLog does nothing.
func SpanTaskLog[C any](s *Session[C], id, category, message string) {
	if s.tree == nil {
		return
	}
	if k := s.tree.spans.load(id); k != nil {
		Log(k.ctx, category, message)
	}
}

// EndSpanTask ends the task of the span with the ID id. If the span has no
// task, EndSpanTask does nothing.
func EndSpanTask[C any](s *Session[C], id string) {
	if s.tree == nil || s.tree.spans.open.Load() == 0 {
		return
	}
	if v, ok := s.tree.spans.m.LoadAndDelete(id); ok {
		s.tree.spans.open.Add(-1)
		v.(*spanTask).end() //nolint:errcheck // The map only stores span tasks.
	}
}

// endTasks ends the task of s and the tasks of the spans that s started.
func endTasks[C any](s *Session[C]) {
	s.task.end()
	if s.tree == nil || s.tree.spans.open.Load() == 0 {
		return
	}
	s.tree.spans.m.Range(func(key, v any) bool {
		if st := v.(*spanTask); st.session == s.id { //nolint:errcheck // The map only stores span tasks.
			if _, ok := s.tree.spans.m.LoadAndDelete(key); ok {
				s.tree.spans.open.Add(-1)
				st.end()
			}
		}
		return true
	})
}

// traceOf returns the context with the task for the work of s and the span
// with the ID span. If the span has a task, traceOf returns the task of the
// span. Else it returns the task of s. If neither has a task, traceOf returns
// nil.
// s can be nil.
func traceOf[C any](s *Session[C], span string) context.Context {
	return traceIn(s, s, span)
}

// requestTrace returns the context with the task for the request of
// [RequestContext]. If s is nil, the session in parent gives the tree of the
// span.
func requestTrace[C any](parent context.Context, s *Session[C], span Span) context.Context {
	if !trace.IsEnabled() {
		return nil
	}
	if s == nil {
		s, _ = FromContext[C](parent)
	}
	return traceOf(s, span.ID())
}

// traceIn returns the context with the task for the work of sess and the span
// with the ID span. The span is in the tree of s. traceIn returns the task of
// the span if the span has one, else the task of sess. It returns nil if
// neither has a task. s and sess can be nil.
func traceIn[C any](s, sess *Session[C], span string) context.Context {
	if !trace.IsEnabled() {
		return nil
	}
	if span != "" && s != nil && s.tree != nil {
		if k := s.tree.spans.load(span); k != nil {
			return k.ctx
		}
	}
	if sess == nil {
		return nil
	}
	return sess.task.context()
}

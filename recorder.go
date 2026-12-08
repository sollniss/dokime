// This file contains [Recorder], the recorder of the calls of an upstream
// that all protocols share.

package dokime

import (
	"context"
	"runtime/trace"
	"strings"

	"github.com/sollniss/dokime/internal/engine"
)

// Recorder returns a recorder of the session tree for calls that set their
// upstream themselves in [Call.Upstream]. The recorder has no name. For the
// calls of 1 upstream, use [UpstreamContext.Recorder].
func (s *Core) Recorder() *Recorder {
	return &Recorder{st: s.upstreams}
}

// Recorder is the recorder that an upstream writes its calls to. Get it from
// [UpstreamContext.Recorder]. Any goroutine can use it. Recorder has no Fatal
// method, because an adapter records calls on the goroutine of the
// application.
type Recorder struct {
	name string
	st   *upstreamState
}

// Name returns the name of the upstream that the calls of this recorder belong
// to.
func (r *Recorder) Name() string { return r.name }

// Record appends a call to the call log. If Upstream is empty, Record sets it
// to the name of the registered upstream. If Target is empty, Record sets
// Target to the value of Upstream.
func (r *Recorder) Record(c Call) {
	r.fill(&c)
	r.st.record(&c)
}

// RecordContext records a call as [Recorder.Record] does and tags the call
// with the [Span] that ctx belongs to. Give it the context that the
// application used for the call. Use RecordContext, not Record, so the
// assertions of a request or an invocation see the calls of the adapter.
//
// If the adapter knows when the call starts, use [Recorder.StartCall]
// instead. Then the execution trace also shows the duration of the call.
func (r *Recorder) RecordContext(ctx context.Context, c Call) {
	r.recordContext(ctx, &c)
	if trace.IsEnabled() {
		// The log goes into the task of the request in ctx.
		engine.Log(ctx, traceLogCall, cutTraceValue(c.describe(), maxTraceText))
	}
}

// CallStart describes 1 call of the application to an upstream, at its start.
// [Recorder.StartCall] receives it.
type CallStart struct {
	// Protocol names the protocol of the call in the execution trace, for
	// example "http" or "grpc".
	Protocol string
	// Upstream names the upstream in the execution trace. If Upstream is "",
	// the trace uses the name of the recorder.
	Upstream string
}

// StartCall starts 1 call of the application to an upstream. ctx is the
// context of the call in the application. Call [CallOp.End] when the call
// ends:
//
//	op := rec.StartCall(ctx, dokime.CallStart{Protocol: "nats"})
//	err := publish(ctx, subject, data)
//	op.End(dokime.Call{Op: "pub", Route: subject, Err: err})
//
// During an execution trace, the call gets a task "dokime.Call" with the name
// of the upstream. The task is a child of the task of the request in ctx.
func (r *Recorder) StartCall(ctx context.Context, s CallStart) CallOp {
	op := CallOp{rec: r, ctx: ctx}
	if trace.IsEnabled() {
		upstream := s.Upstream
		if upstream == "" {
			upstream = r.name
		}
		op.taskCtx, op.task = trace.NewTask(ctx, strings.TrimSpace(traceCall+" "+upstream))
		if s.Protocol != "" {
			trace.Log(op.taskCtx, traceLogProtocol, s.Protocol)
		}
	}
	return op
}

// Errorf fails the sub-test that runs now at the lowest level. Any goroutine
// can call Errorf, also after the end of the test, as with a [Reporter].
func (r *Recorder) Errorf(format string, args ...any) { r.st.activeT().Errorf(format, args...) }

// Logf logs to the test output of the sub-test that runs now at the lowest
// level.
func (r *Recorder) Logf(format string, args ...any) { r.st.activeT().Logf(format, args...) }

// Helper marks the function that calls it as a test helper function.
func (r *Recorder) Helper() { r.st.activeT().Helper() }

// fill sets the upstream and the target of c, if c does not set them.
func (r *Recorder) fill(c *Call) {
	if c.Upstream == "" {
		c.Upstream = r.name
	}
	if c.Target == "" {
		c.Target = c.Upstream
	}
}

// recordContext tags c with the span and the session in ctx, sets the
// defaults of [Recorder.Record], and records c.
func (r *Recorder) recordContext(ctx context.Context, c *Call) {
	c.span, _ = engine.SpanIDFromContext(ctx)
	c.session, _ = coreFromContext(ctx)
	r.fill(c)
	r.st.record(c)
}

// CallOp is 1 call of the application that runs. [Recorder.StartCall]
// returns it. Call [CallOp.End] once.
type CallOp struct {
	rec *Recorder
	ctx context.Context //nolint:containedctx // The call keeps the context of the application until End.
	// task is the task of the call in the execution trace. taskCtx holds the
	// task. If no trace ran when the call started, both are nil.
	task    *trace.Task
	taskCtx context.Context //nolint:containedctx // End logs the call into the task.
}

// End records the call c as [Recorder.RecordContext] does, with the context
// of [Recorder.StartCall]. Then End ends the task of the call in the
// execution trace. If the exchange of c implements [CallStatuser], the task
// also gets the status of the call.
func (op CallOp) End(c Call) {
	op.rec.recordContext(op.ctx, &c)
	if op.task == nil {
		return
	}
	// The task holds the parts of the call as separate values. The log
	// "dokime.call" with the whole call is only for a call without a task.
	if c.Op != "" {
		trace.Log(op.taskCtx, traceLogOp, c.Op)
	}
	trace.Log(op.taskCtx, traceLogTarget, c.address())
	if s, ok := c.Exchange.(CallStatuser); ok {
		if status := s.CallStatus(); status != "" {
			trace.Log(op.taskCtx, traceLogStatus, status)
		}
	}
	if c.Err != nil {
		engine.Log(op.taskCtx, traceLogError, cutTraceValue(c.Err.Error(), maxTraceText))
	}
	op.task.End()
}

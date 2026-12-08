package dokime

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log" //nolint:depguard // slog.SetDefault changes the log package, so WithSlogDefault restores it.
	"log/slog"
	"math"
	"runtime/trace"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sollniss/dokime/internal/engine"
)

// NewSlogHandler returns a [slog.Handler] that sends each record to the test
// output of the session that caused the record. A record goes to the session
// in its context, such as [Core.Context] or the r.Context() of a request from
// a session. A record without a session in its context goes to the deepest
// sub-session that runs now. If sub-sessions run in parallel, such a record
// goes to the parent test. With no sub-session, it goes to s. After the test ends, records go to [os.Stderr].
func NewSlogHandler(s Session, opts ...SlogOption) slog.Handler {
	cfg := resolveSlogConfig(opts)
	if cfg.newHandler == nil {
		panic("dokime: WithSlogHandler: handler factory must not be nil")
	}
	return newSlogRouter(&logOutput{root: CoreOf(s)}, cfg)
}

// WithSlogDefault replaces the default slog logger with a logger that uses
// [NewSlogHandler] while each test runs. After the test, it restores the
// default logger. The default logger is process-global, so the test and its
// parent tests must not call t.Parallel. Such a call panics. Parallel
// sub-sessions work. For a process-global logger that is not slog, use
// [WithLogOutput].
func WithSlogDefault(opts ...SlogOption) EnvironmentOption {
	return EnvironmentOptionFunc(func(c *EnvironmentConfig) error {
		cfg := resolveSlogConfig(opts)
		if cfg.newHandler == nil {
			return errors.New("dokime: WithSlogDefault: WithSlogHandler factory must not be nil")
		}
		c.base.logOutputs = append(c.base.logOutputs, logOutputSet{
			name: "WithSlogDefault",
			set:  func(out *logOutput) func() { return setSlogDefault(out, cfg) },
		})
		return nil
	})
}

// WithSlogHandler sets the handler that writes the records for
// [NewSlogHandler]. The option takes a factory, not a handler, because each
// test and each call of NewSlogHandler needs a handler with its own writer. The default is a [slog.NewTextHandler] with default options.
func WithSlogHandler(newHandler func(w io.Writer) slog.Handler) SlogOption {
	return slogOption(func(c *slogConfig) { c.newHandler = newHandler })
}

// SlogOption changes the configuration of [NewSlogHandler].
type SlogOption interface {
	applySlog(c *slogConfig)
}

// slogOption is the [SlogOption] of a function.
type slogOption func(*slogConfig)

func (o slogOption) applySlog(c *slogConfig) { o(c) }

// The options of type [SlogOption].
func _() {
	_ = []SlogOption{
		WithSlogHandler(nil),
	}
}

type slogConfig struct {
	newHandler func(w io.Writer) slog.Handler
}

// resolveSlogConfig applies the given options to the default configuration. If
// the caller gave a nil factory to [WithSlogHandler], newHandler is nil.
func resolveSlogConfig(opts []SlogOption) slogConfig {
	cfg := slogConfig{
		newHandler: func(w io.Writer) slog.Handler { return slog.NewTextHandler(w, nil) },
	}
	for _, opt := range opts {
		opt.applySlog(&cfg)
	}
	return cfg
}

// setSlogDefault replaces the default logger of the process with a router on
// out and returns the function that restores it.
func setSlogDefault(out *logOutput, cfg slogConfig) func() {
	// slog.SetDefault also sends the output of the log package to the new
	// handler. A later slog.SetDefault with the default handler of slog does
	// not undo that, so the restore function restores the log package itself.
	prev, prevWriter, prevFlags := slog.Default(), log.Writer(), log.Flags()
	slog.SetDefault(slog.New(newSlogRouter(out, cfg)))
	return func() {
		slog.SetDefault(prev)
		log.SetOutput(prevWriter)
		log.SetFlags(prevFlags)
	}
}

// slogRouter selects a test for each record and calls the handler of that test.
// WithAttrs and WithGroup return a child router, which derives the handler of
// a test from the handler of its parent.
type slogRouter struct {
	out        *logOutput
	newHandler func(w io.Writer) slog.Handler
	proto      slog.Handler // A handler only for Enabled, which needs no writer.
	// parent is nil for the router of NewSlogHandler. The op field holds the
	// call that created this router.
	parent *slogRouter
	op     slogOp

	// trace formats the records for the execution trace. All routers of 1
	// NewSlogHandler share it. traceHandler is the handler of this router
	// for the trace. The router creates it on the first record during a trace.
	trace        *slogTrace
	traceOnce    sync.Once
	traceHandler slog.Handler

	// last is the entry of the last record.
	last atomic.Pointer[slogEntry]
	mu   sync.Mutex
	// handlers holds the entry of each test. It stays nil while only 1 test
	// logs, because the last field then holds the only entry.
	handlers map[*testing.T]*slogEntry
}

// newSlogRouter returns a router that selects the test of each record with out.
func newSlogRouter(out *logOutput, cfg slogConfig) *slogRouter {
	return &slogRouter{
		out:        out,
		newHandler: cfg.newHandler,
		proto:      cfg.newHandler(io.Discard),
		trace:      &slogTrace{},
	}
}

func (h *slogRouter) Enabled(ctx context.Context, level slog.Level) bool {
	return h.proto.Enabled(ctx, level)
}

func (h *slogRouter) Handle(ctx context.Context, r slog.Record) error {
	if trace.IsEnabled() {
		h.logTrace(ctx, r)
	}
	return h.handlerFor(h.resolve(ctx)).Handle(ctx, r)
}

func (h *slogRouter) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 {
		return h
	}
	return h.clone(slogOp{attrs: attrs})
}

func (h *slogRouter) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	return h.clone(slogOp{group: name})
}

// logTrace writes r as a log into the task in ctx, with the category
// "slog.LEVEL", for example "slog.WARN". The message is a JSON object, as
// [slog.JSONHandler] writes it. The field "msg" holds the message of r. The
// other fields hold the attributes of r. A record without a task in ctx gets a
// log without a task.
func (h *slogRouter) logTrace(ctx context.Context, r slog.Record) {
	h.traceOnce.Do(func() { h.traceHandler = h.newTraceHandler() })
	st := h.trace
	st.mu.Lock()
	st.buf.Reset()
	_ = h.traceHandler.Handle(ctx, r)
	msg := strings.TrimSpace(st.buf.String())
	st.mu.Unlock()
	engine.Log(ctx, "slog."+r.Level.String(), cutTraceValue(msg, maxTraceExchange))
}

// newTraceHandler creates the handler of the router for the trace. The
// handler writes no time and no level. The trace has the time of the log. The
// category of the log has the level.
func (h *slogRouter) newTraceHandler() slog.Handler {
	if h.parent != nil {
		h.parent.traceOnce.Do(func() { h.parent.traceHandler = h.parent.newTraceHandler() })
		return h.op.apply(h.parent.traceHandler)
	}
	return slog.NewJSONHandler(&h.trace.buf, &slog.HandlerOptions{
		Level: slog.Level(math.MinInt),
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if len(groups) == 0 && (a.Key == slog.TimeKey || a.Key == slog.LevelKey) {
				return slog.Attr{}
			}
			return a
		},
	})
}

func (h *slogRouter) clone(op slogOp) slog.Handler {
	return &slogRouter{
		out:        h.out,
		newHandler: h.newHandler,
		proto:      h.proto,
		trace:      h.trace,
		parent:     h,
		op:         op,
	}
}

func (h *slogRouter) resolve(ctx context.Context) *Core {
	return h.out.core(ctx)
}

// handlerFor returns the handler for the test of the given session.
func (h *slogRouter) handlerFor(s *Core) slog.Handler {
	t := s.t.T
	if e := h.last.Load(); e != nil && e.t == t {
		return e.h
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	prev := h.last.Load()
	switch {
	case prev == nil:
	case prev.t == t:
		// Another goroutine created the entry after the check above.
		return prev.h
	case h.handlers == nil:
		// The second test: the entry of the first test moves into the map.
		h.handlers = map[*testing.T]*slogEntry{prev.t: prev}
	}
	e, ok := h.handlers[t]
	if !ok {
		// The locks go only from a child to its parent, so they cannot
		// deadlock.
		e = &slogEntry{t: t, h: h.newHandlerFor(s)}
		if h.handlers != nil {
			h.handlers[t] = e
		}
	}
	h.last.Store(e)
	return e.h
}

// newHandlerFor creates the handler of the test of the given session.
func (h *slogRouter) newHandlerFor(s *Core) slog.Handler {
	if h.parent == nil {
		return h.newHandler(testOutput{t: s.t.T})
	}
	return h.op.apply(h.parent.handlerFor(s))
}

// slogOp records a WithAttrs or WithGroup call. The handler of a test gets the
// call when the router creates the handler.
type slogOp struct {
	group string
	attrs []slog.Attr
}

func (op slogOp) apply(h slog.Handler) slog.Handler {
	if op.group != "" {
		return h.WithGroup(op.group)
	}
	// WithAttrs transfers ownership. Keep the originals for the next handler.
	return h.WithAttrs(slices.Clone(op.attrs))
}

// slogEntry is the handler of 1 test.
type slogEntry struct {
	t *testing.T
	h slog.Handler
}

// slogTrace formats records for the execution trace with a JSON handler. The
// handlers of all routers write to the same buffer, so the mutex guards the
// buffer during 1 record.
type slogTrace struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

package engine

import "context"

// The values that package engine keeps in a context have these keys. Only
// [node] answers them. So such a value is always in a node. A lookup of
// such a value stops at the nearest node that holds it.
type (
	sessionKey   struct{}
	spanKey      struct{}
	valueKey     struct{}
	untrackedKey struct{}
	traceKey     struct{}
	labelsKey    struct{}
)

// Span is the span of a send.
type Span interface {
	ID() string
}

// node is the only context type that holds these values:
//
//   - the session that caused the work
//   - the span of the work, as a [Span] or as an ID from a header
//   - the value of a protocol package
//   - the mark of the statements that the stores do not record
//   - the profiler labels of the session of a request from [Attach]
//
// A chain of [context.WithValue] contexts needs up to 5 allocations for these
// values. A node needs 1 allocation. A node has no cancellation of its own:
// Done, Err, and Deadline come from the parent.
//
// An unset field falls back to the parent. For all other keys, Value
// asks the parent, as a context from [context.WithValue] does.
type node[C any] struct {
	context.Context //nolint:containedctx // The parent of a context, as in context.WithValue.

	session *Session[C]
	// span is the span of a send. spanID is a span ID from a header. Only 1 of
	// them is set.
	span      Span
	spanID    string
	value     any
	untracked bool
	// trace holds the task of the work in the execution trace, or it is nil.
	// See [traceOf].
	trace context.Context //nolint:containedctx // Only the task of the work. The root is context.Background.
	// labelOwner is the session of the server of a request from [Attach],
	// or it is nil. If labelOwner is set, the node has the profiler labels of
	// its session, not the labels of the parent. See [LabelGoroutine].
	labelOwner *Session[C]
}

func (c *node[C]) Value(key any) any {
	switch key.(type) {
	case sessionKey:
		if c.session != nil {
			return c.session
		}
	case spanKey:
		// SpanIDFromContext reads the ID from the node. So the ID string needs
		// no allocation in an interface value.
		if c.span != nil || c.spanID != "" {
			return c
		}
	case valueKey:
		if c.value != nil {
			return c.value
		}
	case untrackedKey:
		if c.untracked {
			return c
		}
	case traceKey:
		if c.trace != nil {
			return c.trace
		}
	case labelsKey:
		if c.labelOwner != nil {
			return c
		}
	default:
		if v := c.foreignValue(key); v != nil {
			return v
		}
	}
	return c.Context.Value(key)
}

// foreignValue returns the value for a key of another package from the task
// or the labels of c, or nil. The task of c and the labels of its session hide
// a task and labels in the parent. c.trace holds only the task. The labels of
// the session hold only the labels. So for any other key the lookup finds nil
// and goes on in the parent.
func (c *node[C]) foreignValue(key any) any {
	if c.labelOwner != nil {
		if v := c.session.labels.Value(key); v != nil {
			return v
		}
	}
	if c.trace != nil {
		return c.trace.Value(key)
	}
	return nil
}

func (c *node[C]) spanIDOf() string {
	if c.span != nil {
		return c.span.ID()
	}
	return c.spanID
}

// WithSession returns a copy of ctx that holds s.
func WithSession[C any](ctx context.Context, s *Session[C]) context.Context {
	return &node[C]{Context: ctx, session: s, trace: traceOf(s, "")}
}

// RequestContext returns the context of 1 request of a protocol. s, span, and
// v can be nil. Then the context has the value of the parent.
func RequestContext[C any](parent context.Context, s *Session[C], span Span, v any) context.Context {
	n := &node[C]{Context: parent, session: s, span: span, value: v}
	if span != nil {
		n.trace = requestTrace(parent, s, span)
	}
	return n
}

// Attach returns the context of the server side for a session ID and a span
// ID that a protocol sent from the client side. The session ID resolves in the
// tree of s. If both IDs are "", or if neither resolves, Attach returns ctx.
//
// s is the session of the server. If the session of the ID has profiler
// labels, the context has these labels, not the labels of ctx. See
// [LabelGoroutine].
func Attach[C any](ctx context.Context, s *Session[C], session, span string) context.Context {
	var sess *Session[C]
	if session != "" {
		sess, _ = Lookup(s, session)
	}
	if sess == nil && span == "" {
		return ctx
	}
	n := &node[C]{Context: ctx, session: sess, spanID: span, trace: traceIn(s, sess, span)}
	if relabel(s, sess) {
		n.labelOwner = s
	}
	return n
}

// WithUntracked returns a copy of ctx with the mark of the statements that the
// stores do not record. If ctx already has the mark, WithUntracked returns
// ctx.
func WithUntracked[C any](ctx context.Context) context.Context {
	if Untracked(ctx) {
		return ctx
	}
	return &node[C]{Context: ctx, untracked: true}
}

// FromContext returns the session in ctx.
func FromContext[C any](ctx context.Context) (*Session[C], bool) {
	s, ok := ctx.Value(sessionKey{}).(*Session[C])
	return s, ok && s != nil
}

// SpanIDFromContext returns the ID of the span that ctx belongs to. If ctx
// belongs to no span, it returns false.
func SpanIDFromContext(ctx context.Context) (string, bool) {
	v, ok := ctx.Value(spanKey{}).(interface{ spanIDOf() string })
	if !ok {
		return "", false
	}
	id := v.spanIDOf()
	return id, id != ""
}

// RequestValue returns the value of [RequestContext], if the context has one.
func RequestValue(ctx context.Context) (any, bool) {
	v := ctx.Value(valueKey{})
	return v, v != nil
}

// Untracked reports whether ctx has the mark of [WithUntracked].
func Untracked(ctx context.Context) bool {
	return ctx.Value(untrackedKey{}) != nil
}

// Cause returns the core of the session that caused work with the context ctx:
//
//  1. the session in ctx
//  2. else the sub-session at the lowest level that runs now in the
//     tree of root
//  3. else the core of root
//
// For parallel sub-sessions, step 2 gives their parent session. root can be nil.
// Then Cause returns nil for a context without a session.
func Cause[C any](ctx context.Context, root *Session[C]) *C {
	if s, ok := FromContext[C](ctx); ok {
		return s.owner
	}
	if root == nil {
		return nil
	}
	if c := Active(root); c != nil {
		return c
	}
	return root.owner
}

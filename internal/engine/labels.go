// This file contains the profiler labels of [runtime/pprof] for the handlers
// of requests. The testing package puts the labels of a test into
// t.Context(), so the base context of a session holds them. The goroutines of
// a server have the labels of the goroutine that started the server. But a
// request can come from another session of the tree. A server can also start
// on its first request. So the handler of a request gets the labels of the
// session that sent the request.

package engine

import (
	"context"
	"runtime/pprof"
)

// labelsOf returns a context with only the profiler labels of ctx, or nil if
// ctx has no labels. Its root is [context.Background], so a lookup of any other
// key in it finds nil.
func labelsOf(ctx context.Context) context.Context {
	var kv []string
	pprof.ForLabels(ctx, func(k, v string) bool {
		kv = append(kv, k, v)
		return true
	})
	if len(kv) == 0 {
		return nil
	}
	return pprof.WithLabels(context.Background(), pprof.Labels(kv...))
}

// relabel reports whether a request of sess on the server of owner gets the
// labels of sess.
func relabel[C any](owner, sess *Session[C]) bool {
	return owner != nil && sess != nil && sess.labels != nil
}

// restoreLabels sets the labels of the goroutine to the labels of the session
// of the server.
func (c *node[C]) restoreLabels() {
	if c.labelOwner.labels == nil {
		pprof.SetGoroutineLabels(context.Background())
		return
	}
	pprof.SetGoroutineLabels(c.labelOwner.labels)
}

// LabelGoroutine sets the profiler labels of the current goroutine to the
// labels of ctx, if ctx is from [Attach] and its session has labels. It
// returns the function that sets the labels of the session of the server.
// Else it changes nothing.
func LabelGoroutine(ctx context.Context) (restore func()) {
	n, ok := ctx.Value(labelsKey{}).(interface{ restoreLabels() })
	if !ok {
		return func() {}
	}
	pprof.SetGoroutineLabels(ctx)
	return n.restoreLabels
}

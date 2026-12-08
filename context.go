// This file contains the lookup of the session in a context.

package dokime

import (
	"context"

	"github.com/sollniss/dokime/internal/engine"
)

// SessionFromContext returns the session in the context, or false. The
// context can come from [Core.Context], or it can be the context of a
// request from a session, on the server side. For the methods of the session
// core, use [CoreOf].
func SessionFromContext(ctx context.Context) (Session, bool) {
	c, ok := coreFromContext(ctx)
	if !ok {
		return nil, false
	}
	return c, true
}

// coreFromContext returns the session core in the context, or false.
func coreFromContext(ctx context.Context) (*Core, bool) {
	es, ok := engine.FromContext[Core](ctx)
	if !ok {
		return nil, false
	}
	c := engine.Owner(es)
	return c, c != nil
}

// SessionFromContextAs returns the session of type S in the context: the
// session that a test body receives. The context can come from
// [Core.Context]. It can also be the server-side context of a request from a
// session. For a request from a [SessionBase.Concurrent] worker, it returns
// the parent session of the worker. If the context holds no S,
// SessionFromContextAs returns false.
//
// A handler runs on its own goroutine while the test waits for the response.
// It can read the session and fail the test with Errorf, but it must not
// change the session or call the Fatal methods.
func SessionFromContextAs[S any](ctx context.Context) (S, bool) {
	core, ok := coreFromContext(ctx)
	if !ok {
		var zero S
		return zero, false
	}
	return typedSession[S](core)
}

func typedSession[S any](core *Core) (S, bool) {
	s, ok := engine.Typed(&core.coreState).(S)
	return s, ok
}

// causeOf returns the session that caused work with the context ctx. See
// [engine.Cause] for the steps. root is a session of the session tree, or
// nil. The recorders, the stores, and the slog handlers all use causeOf, so
// they attribute work to the same session.
func causeOf(ctx context.Context, root *Core) *Core {
	if root == nil {
		return engine.Cause[Core](ctx, nil)
	}
	return engine.Cause(ctx, &root.coreState)
}

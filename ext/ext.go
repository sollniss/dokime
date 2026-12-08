package ext

import (
	"context"
	"reflect"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/internal/engine"
)

// AddPart adds the part to the environment. Call it in the Apply method of an
// option. [Part] describes when each function of the part runs.
func AddPart(c *dokime.EnvironmentConfig, p Part) error {
	return engine.AddPart(configOf(c), enginePart{
		Key:      p.Key,
		Start:    p.Start,
		Child:    p.Child,
		EndChild: p.EndChild,
		Validate: p.Validate,
	})
}

// Config returns the value of type T of the environment of the options. On
// the first call for T, Config stores a new zero T. An option changes the
// value in its Apply method. A session reads the value with [dokime.EnvValue]
// and the type *T.
//
// The tests of an environment share its values, so do not change a value
// after the environment exists.
func Config[T any](c *dokime.EnvironmentConfig) *T {
	v := engine.ConfigValue(configOf(c), reflect.TypeFor[*T](), func() any { return new(T) })
	return v.(*T) //nolint:errcheck // The key is the type *T.
}

// SubSessionCleaner is a value of a session tree from [TreeValue]
// that runs a cleanup after each sub-session. CleanupSubSession runs after the
// cleanups of the sub-session, so those cleanups still see the state of the
// sub-session. It does not run for a [dokime.SessionBase.Concurrent] worker.
//
// Use SubSessionCleaner for protocol state that tests change also without an
// option of the protocol package. For a part of the environment, use
// [Part.EndChild].
type SubSessionCleaner interface {
	CleanupSubSession(child dokime.Session)
}

// RequestValue returns the value of [RequestContext] if it has the
// type T.
func RequestValue[T any](ctx context.Context) (T, bool) {
	v, ok := engine.RequestValue(ctx)
	if !ok {
		var zero T
		return zero, false
	}
	t, ok := v.(T)
	return t, ok
}

// IDs returns the ID of the session and the ID of the span of the context,
// or "". The client side of a protocol sends them to the server side. The
// server side gives them to [Attach].
func IDs(ctx context.Context) (session, span string) {
	if s, ok := dokime.SessionFromContext(ctx); ok {
		session = dokime.CoreOf(s).ID()
	}
	span, _ = engine.SpanIDFromContext(ctx)
	return session, span
}

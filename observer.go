// This file contains the observers of the tests: [Observer] and [WithObserver].

package dokime

import "errors"

// WithObserver registers an observer of the sessions, the calls, and the spans
// of each test. If an environment has more than 1 observer, the observers run
// in the order of the options.
func WithObserver(o *Observer) EnvironmentOption {
	return EnvironmentOptionFunc(func(c *EnvironmentConfig) error {
		if o == nil {
			return errors.New("dokime: WithObserver: the observer must not be nil")
		}
		c.base.observers = append(c.base.observers, o)
		return nil
	})
}

// Observer holds functions that dokime calls for the events of a test. Each
// function is optional.
//
// The session of an event is the session that the test body receives, or the
// [Core] of the session before the factory returns the session. dokime calls
// [Observer.Call], [Observer.SpanStart], and [Observer.SpanEnd] on the
// goroutine of the application, so they can run concurrently. A function must
// not block or stop its goroutine.
type Observer struct {
	// SessionStart runs when a session of [EnvironmentOf.Run] or
	// [SessionBase.Run] starts, after its factory and before its BeforeEach
	// hooks. A [SessionBase.Concurrent] worker is not a session of its own.
	SessionStart func(s Session)
	// SessionEnd runs when a session ends, after its AfterEach hooks. failed
	// reports whether the test of the session failed.
	SessionEnd func(s Session, failed bool)
	// Call runs for each call that the application sends, also for each
	// statement of a store, when the call log records the call.
	Call func(s Session, c *Call)
	// SpanStart runs when a span starts.
	SpanStart func(s Session, sp *Span)
	// SpanEnd runs when a span ends.
	SpanEnd func(s Session, sp *Span)
}

// observeStart runs the SessionStart functions for the session sess of s.
func (s *Core) observeStart(sess any) {
	for _, o := range s.observers {
		if o.SessionStart != nil {
			o.SessionStart(observed(sess, s))
		}
	}
}

// observeEnd runs the SessionEnd functions for the session sess of s.
func (s *Core) observeEnd(sess any) {
	if len(s.observers) == 0 {
		return
	}
	failed := s.t.Failed()
	for _, o := range s.observers {
		if o.SessionEnd != nil {
			o.SessionEnd(observed(sess, s), failed)
		}
	}
}

func (s *Core) observeSpan(sp *Span, end bool) {
	for _, o := range s.observers {
		fn := o.SpanStart
		if end {
			fn = o.SpanEnd
		}
		if fn != nil {
			fn(sessionOf(s), sp)
		}
	}
}

// observed returns sess as a [Session], or core if sess is not one.
func observed(sess any, core *Core) Session {
	if s, ok := sess.(Session); ok {
		return s
	}
	return core
}

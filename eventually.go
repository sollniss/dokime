package dokime

import (
	"fmt"
	"runtime/trace"
	"time"
)

// Eventually polls condition until it returns true. If the timeout ends first,
// Eventually fails the test and stops it.
//
// Inside a bubble, Eventually calls [synctest.Wait] before each poll and moves
// the fake clock forward by the interval between 2 polls. To show the last
// state of the condition in the failure message, use
// [Core.EventuallyWith].
func (api sessionAPI) Eventually(condition func() bool, opts ...EventuallyOption) {
	s := api.c
	if !s.helpers.has(markEventually) {
		s.t.Helper()
		s.helpers.add(markEventually)
	}
	s.EventuallyWith(func() (bool, string) { return condition(), "" }, opts...)
}

// EventuallyWith polls condition like [Core.Eventually], but the condition
// also returns a detail string. The timeout failure message includes the
// detail from the last poll.
func (api sessionAPI) EventuallyWith(
	condition func() (ok bool, detail string),
	opts ...EventuallyOption,
) {
	s := api.c
	if !s.helpers.has(markEventuallyWith) {
		s.t.Helper()
		s.helpers.add(markEventuallyWith)
	}
	cfg := eventuallyConfig{
		timeout:  5 * time.Second,
		interval: 50 * time.Millisecond,
	}
	for _, opt := range opts {
		opt.applyEventually(&cfg)
	}
	if cfg.interval <= 0 {
		panic(fmt.Sprintf("dokime: Eventually: Interval must be > 0, got %s", cfg.interval))
	}
	if cfg.timeout <= 0 {
		panic(fmt.Sprintf("dokime: Eventually: Timeout must be > 0, got %s", cfg.timeout))
	}
	// The deferred End also runs after t.FailNow, on the same goroutine.
	defer trace.StartRegion(s.ctx, traceEventually).End()
	if s.bubble {
		s.eventuallyInBubble(condition, cfg)
	} else {
		s.eventuallyReal(condition, cfg)
	}
}

func (s *Core) eventuallyReal(
	condition func() (bool, string),
	cfg eventuallyConfig,
) {
	if !s.helpers.has(markEventuallyReal) {
		s.t.Helper()
		s.helpers.add(markEventuallyReal)
	}
	deadline := time.Now().Add(cfg.timeout)
	for {
		ok, detail := condition()
		if ok {
			return
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			s.t.Fatal(timeoutMessage(cfg.timeout, false, detail))
		}
		sleep := min(cfg.interval, remaining)
		time.Sleep(sleep)
	}
}

func (s *Core) eventuallyInBubble(
	condition func() (bool, string),
	cfg eventuallyConfig,
) {
	if !s.helpers.has(markEventuallyInBubble) {
		s.t.Helper()
		s.helpers.add(markEventuallyInBubble)
	}
	// If more than 1 goroutine polls, their time.Sleep calls overlap, so the
	// fake clock moves forward only once for all of them.
	s.settle()
	for elapsed := time.Duration(0); ; elapsed += cfg.interval {
		ok, detail := condition()
		if ok {
			return
		}
		if elapsed >= cfg.timeout {
			s.t.Fatal(timeoutMessage(cfg.timeout, true, detail))
		}
		time.Sleep(min(cfg.interval, cfg.timeout-elapsed))
		s.settle()
	}
}

func timeoutMessage(timeout time.Duration, fakeTime bool, detail string) string {
	msg := fmt.Sprintf("dokime: Eventually: condition not met after %s", timeout)
	if fakeTime {
		msg += " (fake time)"
	}
	if detail != "" {
		msg += ": " + detail
	}
	return msg
}

// Timeout sets the time limit for the polls of [Core.Eventually].
// When the time limit ends, Eventually fails the test. The default is 5 s.
func Timeout(d time.Duration) EventuallyOption {
	return eventuallyOption(func(c *eventuallyConfig) { c.timeout = d })
}

// Interval sets the time between 2 polls of [Core.Eventually]. The
// default is 50 ms.
func Interval(d time.Duration) EventuallyOption {
	return eventuallyOption(func(c *eventuallyConfig) { c.interval = d })
}

// EventuallyOption sets an option of [Core.Eventually]. Only the options of
// this package implement it.
type EventuallyOption interface {
	applyEventually(c *eventuallyConfig)
}

// eventuallyOption is the [EventuallyOption] of a function.
type eventuallyOption func(*eventuallyConfig)

func (o eventuallyOption) applyEventually(c *eventuallyConfig) { o(c) }

// The options of type [EventuallyOption].
func _() {
	_ = []EventuallyOption{
		Timeout(0),
		Interval(0),
	}
}

type eventuallyConfig struct {
	timeout  time.Duration
	interval time.Duration
}

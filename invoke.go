package dokime

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"runtime/debug"
	"strings"
	"time"

	"github.com/sollniss/dokime/assertion"
	"github.com/sollniss/dokime/internal/engine"
)

// Invoke runs fn as an invocation of the application, for work that no request
// starts. The context holds the session and the span of the invocation. The
// context ends when fn returns. The result holds the error of fn and the
// outbound calls that the application sent during the invocation.
//
// Invoke runs fn on the goroutine of the test. Inside a bubble, Invoke then
// waits until every other goroutine of the bubble blocks. If fn panics, Invoke
// fails the test and stops it.
func (api sessionAPI) Invoke(
	name string,
	fn func(ctx context.Context) error,
	opts ...InvokeOption,
) *Invocation {
	s := api.c
	s.t.Helper()
	return invoke(s, name, fn, opts...)
}

// WithPayload gives the payload of the invocation to the failure output. The
// payload has no effect on the invocation. A []byte or a string renders as
// text.
func WithPayload(v any) InvokeOption {
	return invokeOption(func(c *invokeConfig) {
		c.payload, c.hasPayload = v, true
	})
}

// WithDeadline sets a deadline for the context of the invocation. Inside a
// bubble, the deadline uses the fake clock.
func WithDeadline(d time.Duration) InvokeOption {
	return invokeOption(func(c *invokeConfig) { c.deadline = d })
}

// InvokeOption configures an invocation of the Invoke method of a session.
// Only the options of this package implement it.
type InvokeOption interface {
	applyInvoke(c *invokeConfig)
}

// invokeOption is the [InvokeOption] of a function.
type invokeOption func(*invokeConfig)

func (o invokeOption) applyInvoke(c *invokeConfig) { o(c) }

// The options of type [InvokeOption].
func _() {
	_ = []InvokeOption{
		WithPayload(nil),
		WithDeadline(0),
	}
}

type invokeConfig struct {
	payload    any
	hasPayload bool
	deadline   time.Duration
}

// Invocation is the result of an invocation. It is the [Span] of the
// invocation. After an assertion on the invocation fails, later assertions on
// the same invocation do nothing.
type Invocation struct {
	span *Span

	name       string
	payload    any
	hasPayload bool
	err        error
	elapsed    time.Duration
	chain      *assertion.Chain
}

func invoke(
	s *Core,
	name string,
	fn func(ctx context.Context) error,
	opts ...InvokeOption,
) *Invocation {
	s.t.Helper()
	if fn == nil {
		s.t.Fatalf("dokime: Invoke(%s): fn must not be nil", name)
	}
	var cfg invokeConfig
	for _, opt := range opts {
		opt.applyInvoke(&cfg)
	}

	inv := &Invocation{
		span:       newSpan(s, "Invoke", "", name),
		name:       name,
		payload:    cfg.payload,
		hasPayload: cfg.hasPayload,
	}
	inv.chain = assertion.NewChain(s.Reporter(), inv.span.label())

	ctx := engine.RequestContext[Core](s.ctx, nil, inv.span, nil)
	var cancel context.CancelFunc
	if cfg.deadline > 0 {
		ctx, cancel = context.WithTimeout(ctx, cfg.deadline)
	} else {
		ctx, cancel = context.WithCancel(ctx)
	}

	began := time.Now()
	panicked, stack := inv.run(ctx, fn)
	inv.elapsed = time.Since(began)
	// Cancel before the wait for the bubble. Then a goroutine of fn that waits
	// for the end of the context runs its cleanup before Invoke returns.
	cancel()
	if s.bubble {
		s.settle()
	}
	inv.span.endError(inv.err)

	if panicked != nil {
		s.t.Fatalf("dokime: Invoke(%s): panic: %v\n%s%s", name, panicked, stack, inv.dump())
	}
	return inv
}

// Name returns the name of the invocation.
func (inv *Invocation) Name() string { return inv.name }

// Err returns the error of the function of the invocation, or nil.
func (inv *Invocation) Err() error { return inv.err }

// Duration returns the time that the function of the invocation took. Inside
// a bubble, the time comes from the fake clock.
func (inv *Invocation) Duration() time.Duration { return inv.elapsed }

// ID returns the ID of the span of the invocation.
func (inv *Invocation) ID() string { return inv.span.id }

// Recorded returns the calls of the span of the invocation.
func (inv *Invocation) Recorded() iter.Seq[*Call] { return inv.span.Recorded() }

// CallsMatching returns the calls of the span of the invocation that m
// selects.
func (inv *Invocation) CallsMatching(m CallMatcher) *CallSet { return inv.span.CallsMatching(m) }

// OK fails the test if the function of the invocation returned an error. It
// returns the invocation, so you can add more assertions after OK.
func (inv *Invocation) OK() *Invocation {
	inv.span.sess.t.Helper()
	if inv.chain.Failed() {
		return inv
	}
	if inv.err != nil {
		inv.chain.Derive("OK").Failf("assert", "expected no error, got %v%s", inv.err, inv.dump())
	}
	return inv
}

// ErrorIs fails the test if the error of the invocation does not match
// target, in the sense of [errors.Is]. It returns the invocation, so you can
// add more assertions after ErrorIs.
func (inv *Invocation) ErrorIs(target error) *Invocation {
	inv.span.sess.t.Helper()
	if inv.chain.Failed() {
		return inv
	}
	if !errors.Is(inv.err, target) {
		inv.chain.Derive("Err").Failf("assert", "expected error %v, got %v%s", target, inv.err, inv.dump())
	}
	return inv
}

// Span returns the span of the invocation.
func (inv *Invocation) Span() *Span { return inv.span }

func (inv *Invocation) run(ctx context.Context, fn func(context.Context) error) (panicked any, stack []byte) {
	defer func() {
		if r := recover(); r != nil {
			panicked, stack = r, debug.Stack()
		}
	}()
	inv.err = fn(ctx)
	return nil, nil
}

// dump renders the invocation for a failure message. The result starts with
// "\n", so that it goes below the line of the assertion.
func (inv *Invocation) dump() string {
	var sb strings.Builder
	sb.WriteString("\n--- invocation ---\n")
	sb.WriteString("name:     ")
	sb.WriteString(inv.name)
	sb.WriteByte('\n')
	if inv.hasPayload {
		sb.WriteString("payload:  ")
		sb.WriteString(describeInvocationPayload(inv.payload))
		sb.WriteByte('\n')
	}
	if inv.err != nil {
		sb.WriteString("error:    ")
		sb.WriteString(inv.err.Error())
		sb.WriteByte('\n')
	} else {
		sb.WriteString("error:    (none)\n")
	}
	sb.WriteString(inv.span.describeCalls())
	return sb.String()
}

func (*Invocation) sealedSpanSource() {}

func describeInvocationPayload(v any) string {
	switch p := v.(type) {
	case []byte:
		return string(p)
	case string:
		return p
	default:
		return fmt.Sprintf("%+v", v)
	}
}

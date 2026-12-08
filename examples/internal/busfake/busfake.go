package busfake

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/sollniss/dokime"
)

// Handler gives the response for 1 subject. If a Handler returns an error, the
// call to Publish fails at the transport level.
type Handler func(payload []byte) ([]byte, error)

// Handlers maps each subject to the fake implementation of that subject.
type Handlers map[string]Handler

// Conn is the handle that the application uses to publish messages and to
// subscribe to subjects, as an *http.Client for HTTP.
type Conn struct {
	handlers  Handlers
	rec       *dokime.Recorder
	mu        sync.Mutex
	consumers map[string]Consumer
}

// Consumer handles 1 message that the application receives from the bus.
type Consumer func(ctx context.Context, payload []byte) error

// Subscribe registers the consumer of the application for a subject. A
// later call for the same subject replaces the consumer.
func (c *Conn) Subscribe(subject string, consumer Consumer) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.consumers == nil {
		c.consumers = make(map[string]Consumer)
	}
	c.consumers[subject] = consumer
}

// Publish sends the payload to the subject and records the call. The record
// uses ctx, so the assertions of the request or the invocation of ctx see the
// call.
func (c *Conn) Publish(ctx context.Context, subject string, payload []byte) ([]byte, error) {
	c.mu.Lock()
	h, ok := c.handlers[subject]
	c.mu.Unlock()

	msg := &Message{Subject: subject, Payload: payload}
	var err error
	if !ok {
		err = fmt.Errorf("busfake: no handler for subject %q", subject)
	} else {
		msg.Reply, err = h(payload)
	}

	// RecordContext is safe on any goroutine, because Recorder has no methods
	// of the Fatal family.
	c.rec.RecordContext(ctx, dokime.Call{
		Op:       "pub",
		Route:    subject,
		Err:      err,
		Exchange: msg,
	})
	return msg.Reply, err
}

// Deliver delivers a message to the consumer that the application
// subscribed for the subject, on the bus with the given name. The consumer
// runs with the Invoke method of a session, so its context holds the session.
// The result holds the calls of the application during the invocation.
//
// If the application has no consumer for the subject, Deliver fails the test
// and stops it. The message names the subjects that have a consumer.
func Deliver(s dokime.Session, name, subject string, payload []byte) *dokime.Invocation {
	core := dokime.CoreOf(s)
	t := core.Reporter()
	t.Helper()
	consumer, subjects := Bus(core, name).consumer(subject)
	if consumer == nil {
		t.Fatalf("busfake: Deliver: the application has no consumer for the subject %q on the bus %q; "+
			"subjects with a consumer: %s", subject, name, strings.Join(subjects, ", "))
	}
	return core.Invoke(subject, func(ctx context.Context) error {
		return consumer(ctx, payload)
	}, dokime.WithPayload(payload))
}

// Message is the exchange of a recorded call to the bus.
type Message struct {
	// Subject is the subject that the application published to.
	Subject string
	// Payload is what the application sent.
	Payload []byte
	// Reply is the response of the fake. If the call to Publish failed, Reply is
	// nil.
	Reply []byte
}

// DescribeCall implements [dokime.CallDescriber], so the failure output
// shows each call to the bus in the words of the bus.
func (m *Message) DescribeCall() string {
	out := "publish " + m.Subject
	if m.Reply != nil {
		out += fmt.Sprintf(" -> %d byte reply", len(m.Reply))
	}
	return out
}

func (c *Conn) consumer(subject string) (Consumer, []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	subjects := make([]string, 0, len(c.consumers))
	for s := range c.consumers {
		subjects = append(subjects, s)
	}
	sort.Strings(subjects)
	return c.consumers[subject], subjects
}

// WithUpstream registers a fake bus as an upstream with the given name. The
// handlers answer the calls. If handlers is empty, the option returns an error.
//
//	busfake.WithUpstream("orders", busfake.Handlers{
//		"orders.created": func(b []byte) ([]byte, error) { return []byte("ok"), nil },
//	})
func WithUpstream(name string, handlers Handlers) dokime.EnvironmentOption {
	return dokime.EnvironmentOptionFunc(func(c *dokime.EnvironmentConfig) error {
		if len(handlers) == 0 {
			return fmt.Errorf("busfake: WithUpstream: %q has no handlers", name)
		}
		return dokime.WithUpstream(name,
			func(_ *testing.T, uc *dokime.UpstreamContext) (*Conn, error) {
				return &Conn{handlers: handlers, rec: uc.Recorder()}, nil
			},
			dokime.WithMatcher(ParseSubject),
		).Apply(c)
	})
}

// Bus returns the connection to the fake bus that has the given name.
func Bus(s dokime.Session, name string) *Conn {
	core := dokime.CoreOf(s)
	return core.Upstream[*Conn](name).Ref
}

// Calls returns a typed view of the recorded calls to Publish that match the
// pattern, on the bus with the given name.
func Calls(s dokime.Session, name, pattern string) *MessageSet {
	core := dokime.CoreOf(s)
	return &MessageSet{set: core.Upstream[*Conn](name).Calls(pattern)}
}

// SpanCalls returns a typed view of the calls to Publish of 1 span that match
// the pattern. The view has the calls of every bus, because a span has no
// upstream name. If the pattern is invalid, SpanCalls panics.
//
//	inv := busfake.Deliver(s, "orders", "orders.created", msg).OK()
//	busfake.SpanCalls(inv, "orders.accepted").Count(1)
func SpanCalls(sp dokime.SpanSource, pattern string) *MessageSet {
	m, err := ParseSubject(pattern)
	if err != nil {
		panic(err.Error())
	}
	return &MessageSet{set: sp.CallsMatching(m)}
}

// MessageSet is the bus view of a [dokime.CallSet]. After an assertion fails,
// the later assertions do nothing.
type MessageSet struct {
	set *dokime.CallSet
}

// Count checks that exactly n calls to Publish matched.
func (m *MessageSet) Count(n int) *MessageSet {
	m.set.Count(n)
	return m
}

// None checks that no call to Publish matched.
func (m *MessageSet) None() *MessageSet {
	m.set.None()
	return m
}

// Len returns the number of matched calls to Publish.
func (m *MessageSet) Len() int { return m.set.Len() }

// At returns the message at index i of the matched calls. If i is not a valid
// index, At fails the test and stops it.
func (m *MessageSet) At(i int) *Message {
	call := m.set.At(i)
	if call == nil {
		return nil
	}
	return dokime.MustExchangeOf[*Message](call)
}

// Last returns the newest matched message.
func (m *MessageSet) Last() *Message { return m.At(m.set.Len() - 1) }

// All returns an iterator over the matched messages and their index, in the
// order in which the application published them. It checks nothing.
func (m *MessageSet) All() iter.Seq2[int, *Message] {
	return func(yield func(int, *Message) bool) {
		for i, call := range m.set.All() {
			if !yield(i, dokime.MustExchangeOf[*Message](call)) {
				return
			}
		}
	}
}

// ParseSubject decodes a subject pattern into a [dokime.CallMatcher]. It uses
// the wildcards of a broker for subjects, not the HTTP pattern syntax of
// dokime. If the pattern is empty, ParseSubject returns an error.
//
//	orders.created   one subject
//	orders.*         exactly one more token
//	orders.>         one or more further tokens
func ParseSubject(pattern string) (dokime.CallMatcher, error) {
	if strings.TrimSpace(pattern) == "" {
		return nil, errors.New("busfake: empty subject pattern")
	}
	want := strings.Split(pattern, ".")
	return dokime.MatcherFunc(pattern, func(c *dokime.Call) bool {
		// Select only calls to the bus, because every protocol shares the recorder.
		if _, ok := dokime.ExchangeOf[*Message](c); !ok {
			return false
		}
		return matchTokens(want, strings.Split(c.Route, "."))
	}), nil
}

// matchTokens applies the "*" wildcard for 1 token and the ">" wildcard for 1
// or more tokens at the end.
func matchTokens(want, got []string) bool {
	for i, w := range want {
		if w == ">" {
			return len(got) > i
		}
		if i >= len(got) {
			return false
		}
		if w != "*" && w != got[i] {
			return false
		}
	}
	return len(got) == len(want)
}

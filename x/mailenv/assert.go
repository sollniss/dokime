// This file contains the handles of a test for the mail upstreams and the set
// of recorded messages.

package mailenv

import (
	"strconv"
	"strings"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/assertion"
	"github.com/sollniss/dokime/ext"
)

// UpstreamOf is the handle of a session for a fake mail upstream. M is the
// message type of the assertions. [Upstream] is the handle with the message
// type [*DefaultMessage].
type UpstreamOf[M MessageMixin] struct {
	s    *dokime.Core
	name string
}

// Upstream is the upstream handle with the message type [*DefaultMessage].
type Upstream = UpstreamOf[*DefaultMessage]

// UpstreamFor returns the handle of the mail upstream with the name or the
// alias. [MessagesAs.MailUpstream] keeps the message type of the session.
func UpstreamFor(s dokime.Session, name string) *Upstream {
	return &Upstream{s: dokime.CoreOf(s), name: name}
}

// Server returns the handle that the application uses.
func (u *UpstreamOf[M]) Server() *Server {
	u.s.Reporter().Helper()
	return ServerFor(u.s, u.name)
}

func (u *UpstreamOf[M]) query(m dokime.CallMatcher) *dokime.CallSet {
	u.s.Reporter().Helper()
	return u.s.Upstream[*Server](u.name).CallsMatching(m)
}

// Messages returns the attempts of the session to this upstream that all
// matchers select. Without matchers, Messages returns all attempts. The set
// holds the accepted and the rejected attempts.
func (u *UpstreamOf[M]) Messages(ms ...Matcher) *MessageSetOf[M] {
	u.s.Reporter().Helper()
	return newMessageSet[M](u.query, AllOf(ms...))
}

// Await waits until an attempt to this upstream matches all matchers and
// returns the newest such attempt. If no attempt matches before the timeout
// of [dokime.Core.Eventually], Await fails the test and stops it.
func (u *UpstreamOf[M]) Await(ms ...Matcher) M {
	u.s.Reporter().Helper()
	return await[M](u.s, u.query, AllOf(ms...))
}

// On adds a rule for the deliveries to this upstream that all matchers
// select. Without matchers, the rule selects every message. The newest rule
// applies first. The rules of a sub-session end with the sub-session.
//
// Until a method such as [Rule.Fail] gives the rule a reply, the rule answers
// with 451 4.3.0.
func (u *UpstreamOf[M]) On(ms ...Matcher) *Rule {
	u.s.Reporter().Helper()
	m := AllOf(ms...)
	r := &Rule{matcher: m, stage: stageOf(m), owner: u.s.ID()}
	rules := &ServerFor(u.s, u.name).srv.rules
	rules.add(r)
	u.s.T().Cleanup(func() { rules.remove(r) })
	return r
}

// OutboxOf is the handle of a session for the messages to every mail
// upstream. [Outbox] is the handle with the message type [*DefaultMessage].
type OutboxOf[M MessageMixin] struct {
	s *dokime.Core
}

// Outbox is the outbox handle with the message type [*DefaultMessage].
type Outbox = OutboxOf[*DefaultMessage]

// OutboxFor returns the handle for the messages of the session to every mail
// upstream.
func OutboxFor(s dokime.Session) *Outbox {
	return &Outbox{s: dokime.CoreOf(s)}
}

func (o *OutboxOf[M]) query(m dokime.CallMatcher) *dokime.CallSet {
	o.s.Reporter().Helper()
	return o.s.CallsMatching("mail", m)
}

// Messages returns the attempts of the session to every mail upstream that
// all matchers select, as [UpstreamOf.Messages] does.
func (o *OutboxOf[M]) Messages(ms ...Matcher) *MessageSetOf[M] {
	o.s.Reporter().Helper()
	return newMessageSet[M](o.query, AllOf(ms...))
}

// Await waits until an attempt to a mail upstream matches all matchers, as
// [UpstreamOf.Await] does.
func (o *OutboxOf[M]) Await(ms ...Matcher) M {
	o.s.Reporter().Helper()
	return await[M](o.s, o.query, AllOf(ms...))
}

// SpanMessages returns the attempts of 1 [dokime.Span] to every mail upstream
// that all matchers select.
func SpanMessages(sp dokime.SpanSource, ms ...Matcher) *MessageSet {
	return newMessageSet[*DefaultMessage](sp.CallsMatching, AllOf(ms...))
}

func await[M MessageMixin](s *dokime.Core, query func(dokime.CallMatcher) *dokime.CallSet, m Matcher) M {
	s.Reporter().Helper()
	var set *dokime.CallSet
	s.EventuallyWith(func() (bool, string) {
		set = query(m)
		if set.Len() > 0 {
			return true, ""
		}
		return false, "no message matches " + m.String() + recordedMessages(query(AllOf()))
	})
	d := dokime.MustExchangeOf[*Delivery](set.At(set.Len() - 1))
	return bindMessage[M](d, set.Chain().DeriveCall("Await", "").WithDetail(d), set.Reporter())
}

// recordedMessages lists the attempts of the set for a failure message. The
// result starts with "\n".
func recordedMessages(set *dokime.CallSet) string {
	if set.Len() == 0 {
		return "\nno messages were recorded"
	}
	var sb strings.Builder
	sb.WriteString("\nrecorded messages:")
	for _, c := range set.All() {
		d := dokime.MustExchangeOf[*Delivery](c)
		sb.WriteString("\n  ")
		sb.WriteString(c.Upstream)
		sb.WriteString(" ")
		sb.WriteString(d.display())
		sb.WriteString(" -> ")
		sb.WriteString(d.Result.Reply.String())
	}
	return sb.String()
}

// MessageSetOf is the set of recorded attempts that the matchers of the
// handle selected. M is the message type. [MessageSet] is the set with the
// message type [*DefaultMessage].
//
// The set is a snapshot. To see the later attempts of the application, create
// a new set. After an assertion on the set fails, the later assertions on the
// same set do nothing.
//
// The embedded [assertion.Set] has the assertions on the number of attempts, for
// example Count and None. It also has the access to the attempts, for example
// At and Last.
type MessageSetOf[M MessageMixin] struct {
	assertion.Set[*MessageSetOf[M], M]

	set     *dokime.CallSet
	matcher Matcher
	query   func(dokime.CallMatcher) *dokime.CallSet
}

// MessageSet is the message set with the message type [*DefaultMessage].
type MessageSet = MessageSetOf[*DefaultMessage]

func newMessageSet[M MessageMixin](query func(dokime.CallMatcher) *dokime.CallSet, m Matcher) *MessageSetOf[M] {
	s := &MessageSetOf[M]{set: query(m), matcher: m, query: query}
	t := s.set.Reporter()
	s.Set = dokime.ViewSet(s.set, s,
		func(i int, c *dokime.Call) M {
			d := dokime.MustExchangeOf[*Delivery](c)
			return bindMessage[M](d, s.set.Chain().DeriveCall("At", strconv.Itoa(i)).WithDetail(d), t)
		},
		func() M {
			// The message has no content. Its chain already failed, so its
			// assertions do nothing.
			return bindMessage[M](&Delivery{Message: emptyMessage()}, s.set.Chain(), t)
		})
	return s
}

// Calls returns the [dokime.CallSet] that the set wraps.
func (s *MessageSetOf[M]) Calls() *dokime.CallSet { return s.set }

// Accepted returns a new set with the attempts of this set that the upstream
// accepted. The new set is a new snapshot.
func (s *MessageSetOf[M]) Accepted() *MessageSetOf[M] {
	s.set.Reporter().Helper()
	return newMessageSet[M](s.query, AllOf(s.matcher, Accepted()))
}

// Rejected returns a new set with the attempts of this set that the upstream
// rejected. The new set is a new snapshot.
func (s *MessageSetOf[M]) Rejected() *MessageSetOf[M] {
	s.set.Reporter().Helper()
	return newMessageSet[M](s.query, AllOf(s.matcher, Rejected()))
}

// MessagesAs is a session mixin that gives a session the methods MailUpstream and
// Outbox with the message type M. Do not create a MessagesAs value in a test,
// because the environment binds the mixin to each session. A session without
// MessagesAs can use [UpstreamFor] and [OutboxFor], or [NewMessagesAs].
type MessagesAs[M MessageMixin] struct {
	s ext.SessionRef
}

// MailMixin is the session mixin with the message type [*DefaultMessage].
type MailMixin = MessagesAs[*DefaultMessage]

// NewMessagesAs returns a MessagesAs with the message type [*DefaultMessage]
// that is bound to s.
func NewMessagesAs(s dokime.Session) *MessagesAs[*DefaultMessage] {
	return &MessagesAs[*DefaultMessage]{s: ext.NewSessionRef(s)}
}

// Bind implements [dokime.Binder]. If M is not a valid message type, Bind
// panics.
func (m *MessagesAs[M]) Bind(*testing.T, *dokime.FactoryContext) {
	if err := ext.CheckComposite[M, MessageBase[M], ext.MixinBase[M]](); err != nil {
		panic(err.Error())
	}
}

// MailUpstream returns the handle of the mail upstream with the name or the alias.
func (m *MessagesAs[M]) MailUpstream(name string) *UpstreamOf[M] {
	return &UpstreamOf[M]{s: dokime.CoreOf(m.s.Session()), name: name}
}

// Outbox returns the handle for the messages to every mail upstream.
func (m *MessagesAs[M]) Outbox() *OutboxOf[M] {
	return &OutboxOf[M]{s: dokime.CoreOf(m.s.Session())}
}

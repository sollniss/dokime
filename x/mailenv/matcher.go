// This file contains the matchers that select deliveries for assertions and
// rules.

package mailenv

import (
	"net/mail"
	"strconv"
	"strings"

	"github.com/sollniss/dokime"
)

// Matcher selects deliveries. It implements [dokime.CallMatcher], so it also
// works with [dokime.UpstreamHandle.CallsMatching]. Only this package
// implements Matcher. For your own logic, use [Where].
//
// A string argument of a matcher matches exactly. A "*" in the argument
// matches any text. Addresses match without case.
type Matcher interface {
	dokime.CallMatcher

	// match reports whether d is a delivery that the matcher selects.
	match(d *Delivery) bool
	// reads returns the data of the delivery that the matcher reads.
	reads() fieldSet
}

// fieldSet is the data of a delivery that a matcher reads. A rule applies at
// the earliest stage of the transport that has all the data.
type fieldSet uint8

const (
	readsRecipient fieldSet = 1 << iota
	readsMessage
)

type matcher struct {
	desc   string
	fields fieldSet
	fn     func(d *Delivery) bool
}

func (m *matcher) String() string { return m.desc }

// MatchCall implements [dokime.CallMatcher]. A call of another protocol does
// not match.
func (m *matcher) MatchCall(c *dokime.Call) bool {
	d, ok := dokime.ExchangeOf[*Delivery](c)
	return ok && m.fn(d)
}

func (m *matcher) match(d *Delivery) bool { return m.fn(d) }
func (m *matcher) reads() fieldSet        { return m.fields }

// Recipient selects the deliveries with the recipient addr. That is each
// address that gets the message: To, Cc, and Bcc.
func Recipient(addr string) Matcher {
	return &matcher{
		desc:   "recipient=" + addr,
		fields: readsRecipient,
		fn: func(d *Delivery) bool {
			for _, rcpt := range d.Envelope.To {
				if globFold(addr, rcpt) {
					return true
				}
			}
			return false
		},
	}
}

func headerAddress(key, addr string, list func(*Message) []*mail.Address) Matcher {
	return &matcher{
		desc:   key + "=" + addr,
		fields: readsMessage,
		fn: func(d *Delivery) bool {
			for _, a := range list(d.Message) {
				if globFold(addr, a.Address) {
					return true
				}
			}
			return false
		},
	}
}

// From selects the deliveries with the address in the From header.
func From(addr string) Matcher { return headerAddress("from", addr, (*Message).From) }

// To selects the deliveries with the address in the To header.
func To(addr string) Matcher { return headerAddress("to", addr, (*Message).To) }

// Cc selects the deliveries with the address in the Cc header.
func Cc(addr string) Matcher { return headerAddress("cc", addr, (*Message).Cc) }

// Bcc selects the deliveries with the address as a Bcc recipient: a
// recipient that is not in the To header or the Cc header.
func Bcc(addr string) Matcher {
	return &matcher{
		desc:   "bcc=" + addr,
		fields: readsRecipient | readsMessage,
		fn: func(d *Delivery) bool {
			for _, rcpt := range d.Bcc() {
				if globFold(addr, rcpt) {
					return true
				}
			}
			return false
		},
	}
}

// Subject selects the deliveries with the subject. The subject matches with
// case.
func Subject(subject string) Matcher {
	return &matcher{
		desc:   "subject=" + strconv.Quote(subject),
		fields: readsMessage,
		fn:     func(d *Delivery) bool { return glob(subject, d.Message.Subject()) },
	}
}

// Where selects the deliveries for which fn returns true. desc describes the
// matcher in failure messages.
func Where(desc string, fn func(d *Delivery) bool) Matcher {
	return &matcher{desc: desc, fields: readsMessage, fn: fn}
}

// AllOf selects the deliveries that all matchers select. AllOf without
// matchers selects every delivery.
func AllOf(ms ...Matcher) Matcher {
	if len(ms) == 1 {
		return ms[0]
	}
	descs := make([]string, len(ms))
	var fields fieldSet
	for i, m := range ms {
		descs[i] = m.String()
		fields |= m.reads()
	}
	desc := strings.Join(descs, ", ")
	if len(ms) == 0 {
		desc = "*"
	}
	return &matcher{
		desc:   desc,
		fields: fields,
		fn: func(d *Delivery) bool {
			for _, m := range ms {
				if !m.match(d) {
					return false
				}
			}
			return true
		},
	}
}

// AnyOf selects the deliveries that at least 1 matcher selects.
func AnyOf(ms ...Matcher) Matcher {
	descs := make([]string, len(ms))
	var fields fieldSet
	for i, m := range ms {
		descs[i] = m.String()
		fields |= m.reads()
	}
	return &matcher{
		desc:   "anyOf(" + strings.Join(descs, ", ") + ")",
		fields: fields,
		fn: func(d *Delivery) bool {
			for _, m := range ms {
				if m.match(d) {
					return true
				}
			}
			return false
		},
	}
}

// Not selects the deliveries that m does not select.
func Not(m Matcher) Matcher {
	return &matcher{
		desc:   "not(" + m.String() + ")",
		fields: m.reads(),
		fn:     func(d *Delivery) bool { return !m.match(d) },
	}
}

// Accepted selects the deliveries that the upstream accepted, for example to
// wait for the retry of a rejected message:
//
//	s.MailUpstream("mailer").Await(
//		mailenv.Recipient(addr),
//		mailenv.Accepted(),
//	)
//
// The result of a delivery does not exist when a rule applies, so a rule
// with Accepted selects no delivery.
func Accepted() Matcher {
	return &matcher{
		desc:   "accepted",
		fields: readsMessage,
		fn:     func(d *Delivery) bool { return d.Accepted() },
	}
}

// Rejected selects the deliveries that the upstream rejected. As for
// [Accepted], a rule with Rejected selects no delivery.
func Rejected() Matcher {
	return &matcher{
		desc:   "rejected",
		fields: readsMessage,
		fn:     func(d *Delivery) bool { return d.Result.Reply.Code != 0 && !d.Accepted() },
	}
}

// globFold is [glob] without case.
func globFold(pattern, s string) bool {
	return glob(strings.ToLower(pattern), strings.ToLower(s))
}

// glob reports whether s matches the pattern. "*" in the pattern matches any
// text, also an empty text. No other character has a special meaning.
func glob(pattern, s string) bool {
	prefix, rest, ok := strings.Cut(pattern, "*")
	if !ok {
		return pattern == s
	}
	if !strings.HasPrefix(s, prefix) {
		return false
	}
	s = s[len(prefix):]
	for {
		part, next, more := strings.Cut(rest, "*")
		if !more {
			return strings.HasSuffix(s, part)
		}
		i := strings.Index(s, part)
		if i < 0 {
			return false
		}
		s, rest = s[i+len(part):], next
	}
}

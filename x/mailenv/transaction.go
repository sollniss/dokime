// This file contains the transaction: the steps of 1 message attempt that
// every transport shares.

package mailenv

import (
	"context"
	"net"
	"strings"
	"unicode/utf8"
)

// Transaction is 1 attempt of the application to send a message. Every
// transport gives its attempts to a Transaction. So the rules of
// [UpstreamOf.On], the checks of the addresses, and the record are the same
// for every transport.
//
// A transport calls [Transaction.Mail], then [Transaction.Rcpt] for each
// recipient, then [Transaction.Data]. A transport that gets the complete
// message in 1 request calls the same methods one after the other. The
// transaction records the attempt once, when it ends. Only 1 goroutine can
// use a Transaction.
type Transaction struct {
	srv *server
	ctx context.Context //nolint:containedctx // The context of the attempt.
	d   *Delivery

	// mailed is true after the upstream accepted the sender.
	mailed   bool
	accepted int
	// rejection is the last rejection of a recipient.
	rejection Reply
	done      bool
}

// Begin starts an attempt. d holds the data of the transport: Transport, Conn,
// and Extra. The transaction sets the other fields. ctx is the context of the
// attempt. It selects the session of the rules and the span of the record.
func (c *TransportContext) Begin(ctx context.Context, d *Delivery) *Transaction {
	if d.Message == nil {
		d.Message = emptyMessage()
	}
	return &Transaction{srv: c.srv, ctx: ctx, d: d}
}

// Mail gives the sender to the upstream and returns the reply. An empty sender
// is valid: SMTP uses it for a message about a failed delivery. If the
// upstream rejects the sender, the attempt ends.
func (tx *Transaction) Mail(from string) Reply {
	if tx.done || tx.mailed {
		return sequenceError("the attempt already has a sender")
	}
	tx.d.Envelope.From = from
	r := Reply{Code: 501, Enhanced: "5.1.7", Text: "bad sender address syntax"}
	if from == "" || validAddress(from) {
		r = tx.srv.rules.decide(tx.ctx, tx.srv.root, StageMail, tx.probe(nil))
	}
	if !r.Accepted() {
		return tx.end(r)
	}
	tx.mailed = true
	return r
}

// Rcpt gives 1 recipient to the upstream and returns the reply. A rejected
// recipient does not end the attempt, as for an SMTP server.
func (tx *Transaction) Rcpt(to string) Reply {
	if tx.done || !tx.mailed {
		return sequenceError("the attempt has no sender")
	}
	r := Reply{Code: 501, Enhanced: "5.1.3", Text: "bad recipient address syntax"}
	if validAddress(to) {
		r = tx.srv.rules.decide(tx.ctx, tx.srv.root, StageRcpt, tx.probe([]string{to}))
	}
	tx.d.Envelope.To = append(tx.d.Envelope.To, to)
	tx.d.Result.Recipients = append(tx.d.Result.Recipients, RecipientResult{Addr: to, Reply: r})
	if r.Accepted() {
		tx.accepted++
	} else {
		tx.rejection = r
	}
	return r
}

// HasRecipient reports whether the upstream accepted at least 1 recipient.
func (tx *Transaction) HasRecipient() bool { return tx.accepted > 0 }

// Data gives the content to the upstream, ends the attempt, and returns the
// final reply. Without an accepted recipient, the reply is 554 5.5.1. In this
// case, the rules for the complete message do not apply. msg can be nil for
// such an attempt.
func (tx *Transaction) Data(msg *Message) Reply {
	if tx.done || !tx.mailed {
		return sequenceError("the attempt has no sender")
	}
	if tx.accepted == 0 {
		r := Reply{Code: 554, Enhanced: enhancedInvalidCommand, Text: "no valid recipients"}
		// The record has the reply to the recipient, as for a client that
		// ends the attempt without the content.
		if tx.rejection.Code != 0 {
			tx.end(tx.rejection)
			return r
		}
		return tx.end(r)
	}
	if msg != nil {
		tx.d.Message = msg
	}
	return tx.end(tx.srv.rules.decide(tx.ctx, tx.srv.root, StageData, tx.d))
}

// Reject ends the attempt with a reply of the transport itself. The rules do
// not apply. msg is the content, or nil if the transport has none.
func (tx *Transaction) Reject(msg *Message, r Reply) Reply {
	if tx.done {
		return sequenceError("the attempt already ended")
	}
	if msg != nil {
		tx.d.Message = msg
	}
	return tx.end(r)
}

// Abort ends an attempt that the client stopped before the content. The
// attempt is in the record only if the upstream rejected a recipient. After the
// end of the attempt, Abort does nothing.
func (tx *Transaction) Abort() {
	if tx.done {
		return
	}
	if tx.rejection.Code == 0 {
		tx.done = true
		return
	}
	tx.end(tx.rejection)
}

// end records the attempt with the final reply r.
func (tx *Transaction) end(r Reply) Reply {
	tx.done = true
	tx.d.Result.Reply = r
	tx.srv.record(tx.ctx, tx.d)
	return r
}

// probe returns the delivery for the rules of a step before the content. It
// has the data of the transport, the sender, the recipients to, and an empty
// message.
func (tx *Transaction) probe(to []string) *Delivery {
	return &Delivery{
		Transport: tx.d.Transport,
		Envelope:  Envelope{From: tx.d.Envelope.From, To: to},
		Message:   emptyMessage(),
		Conn:      tx.d.Conn,
		Extra:     tx.d.Extra,
	}
}

// Enhanced codes of more than 1 reply (RFC 3463).
const (
	enhancedOK             = "2.0.0"
	enhancedInvalidCommand = "5.5.1"
)

func sequenceError(text string) Reply {
	return Reply{Code: 503, Enhanced: enhancedInvalidCommand, Text: "bad sequence of commands: " + text}
}

// validAddress reports whether addr has the form of a mail address: a
// Mailbox as [isMailbox] checks it, or "postmaster" without a domain.
func validAddress(addr string) bool {
	return strings.EqualFold(addr, "postmaster") || isMailbox(addr)
}

// isMailbox reports whether s is a Mailbox of RFC 5321 in valid UTF-8 and
// with at most 254 bytes. Examples are "a@example.com",
// "\"two words\"@example.com", and "a@[192.0.2.1]". The limit is the 256 bytes
// of a path in RFC 5321 without the angle brackets.
func isMailbox(s string) bool {
	if !utf8.ValidString(s) || len(s) > 254 {
		return false
	}
	at := strings.LastIndexByte(s, '@')
	if at <= 0 {
		return false
	}
	local, domain := s[:at], s[at+1:]
	return (isDotString(local) || isQuotedString(local)) && (isDomain(domain) || isAddressLiteral(domain))
}

// isDotString reports whether s is atoms with 1 dot between 2 atoms.
func isDotString(s string) bool {
	for atom := range strings.SplitSeq(s, ".") {
		if atom == "" || strings.IndexFunc(atom, func(r rune) bool { return !isAtext(r) }) >= 0 {
			return false
		}
	}
	return true
}

func isAtext(r rune) bool {
	return r >= 0x80 || 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9' ||
		strings.ContainsRune("!#$%&'*+-/=?^_`{|}~", r)
}

// isQuotedString reports whether s is a quoted string, in which a backslash
// quotes the next character.
func isQuotedString(s string) bool {
	if len(s) < 2 || s[0] != '"' || s[len(s)-1] != '"' {
		return false
	}
	inner := s[1 : len(s)-1]
	for i := 0; i < len(inner); i++ {
		c := inner[i]
		switch {
		case c == '\\':
			i++
			if i == len(inner) || inner[i] < ' ' || inner[i] > '~' {
				return false
			}
		case c == '"' || c < ' ' || c == 0x7f:
			return false
		}
	}
	return true
}

// isDomain reports whether s is labels of letters, digits, and hyphens with
// 1 dot between 2 labels.
func isDomain(s string) bool {
	for label := range strings.SplitSeq(s, ".") {
		if label == "" || label[0] == '-' || label[len(label)-1] == '-' ||
			strings.IndexFunc(label, func(r rune) bool { return !isLetDig(r) && r != '-' }) >= 0 {
			return false
		}
	}
	return true
}

func isLetDig(r rune) bool {
	return r >= 0x80 || 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9'
}

// isAddressLiteral reports whether s is an address in brackets, for example
// "[192.0.2.1]" or "[IPv6:2001:db8::1]".
func isAddressLiteral(s string) bool {
	if len(s) < 3 || s[0] != '[' || s[len(s)-1] != ']' {
		return false
	}
	inner := s[1 : len(s)-1]
	if tag, addr, ok := strings.Cut(inner, ":"); ok {
		if !strings.EqualFold(tag, "IPv6") || !strings.Contains(addr, ":") {
			return false
		}
		inner = addr
	}
	if strings.Contains(inner, ".") {
		// RFC 5321 permits 1–3 decimal digits per IPv4 octet, including
		// in an IPv6 literal's dotted tail. ParseIP rejects leading zeros.
		start := strings.LastIndexByte(inner, ':') + 1
		octets := strings.Split(inner[start:], ".")
		for i, octet := range octets {
			if len(octet) > 3 {
				return false
			}
			for len(octet) > 1 && octet[0] == '0' {
				octet = octet[1:]
			}
			octets[i] = octet
		}
		inner = inner[:start] + strings.Join(octets, ".")
	}
	return net.ParseIP(inner) != nil
}

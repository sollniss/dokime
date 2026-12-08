// This file contains the record of 1 message attempt: [Delivery] and the
// types of its envelope and its result.

package mailenv

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Delivery is the record of 1 attempt of the application to send a message.
// Every transport creates the same record. A [dokime.Call] of a mail upstream
// holds the Delivery as its exchange.
//
// An attempt that ends before the message content has a Message with no
// headers and no parts.
type Delivery struct {
	// ID is the queue ID that the upstream gave the attempt. It is unique in
	// the upstream of 1 top-level test.
	ID string
	// Transport is the name of the transport, for example "smtp" or "direct".
	Transport string
	// Envelope holds the sender and the recipients of the transport.
	Envelope Envelope
	// Message is the content of the message. It is never nil.
	Message *Message
	// Result is the answer of the upstream.
	Result Result
	// Conn describes the connection of the attempt. Only the SMTP transport
	// sets it.
	Conn ConnInfo
	// Received is the time at which the upstream recorded the attempt. In a
	// bubble, it is the fake time.
	Received time.Time
	// Extra holds data of a transport. Read it with [ExtraOf].
	Extra any
}

// ExtraOf returns the transport data of d as T. If d has no data of the type
// T, ExtraOf returns false.
func ExtraOf[T any](d *Delivery) (T, bool) {
	v, ok := d.Extra.(T)
	return v, ok
}

// Bcc returns the envelope recipients that are not in the To header or the Cc
// header.
func (d *Delivery) Bcc() []string {
	visible := make(map[string]bool)
	for _, a := range slices.Concat(d.Message.To(), d.Message.Cc()) {
		visible[strings.ToLower(a.Address)] = true
	}
	var bcc []string
	for _, rcpt := range d.Envelope.To {
		if !visible[strings.ToLower(rcpt)] {
			bcc = append(bcc, rcpt)
		}
	}
	return bcc
}

// Accepted reports whether the upstream accepted the message for at least 1
// recipient.
func (d *Delivery) Accepted() bool { return d.Result.Reply.Accepted() }

// Envelope is the sender and the recipients of a message, as the transport
// gives them. For SMTP, the envelope holds the addresses of MAIL FROM and
// RCPT TO.
type Envelope struct {
	// From is the address of the sender. For SMTP, it is the address of MAIL
	// FROM, which is "" for a bounce.
	From string
	// To holds the addresses of the recipients in the order of the
	// transport, also the rejected recipients.
	To []string
}

// ConnInfo describes the connection of an SMTP attempt.
type ConnInfo struct {
	// TLS is true if the connection used TLS when the message arrived.
	TLS bool
	// AuthUser is the user name of a successful AUTH, or "".
	AuthUser string
	// HELO is the name that the client sent with EHLO or HELO.
	HELO string
}

// Result is the answer of the upstream to an attempt.
type Result struct {
	// Reply is the final answer: the reply to the message content, or the
	// reply that rejected the attempt before the content.
	Reply Reply
	// Recipients holds the reply to each recipient, in the order of the
	// envelope.
	Recipients []RecipientResult
}

// RecipientResult is the reply of the upstream to 1 recipient.
type RecipientResult struct {
	Addr  string
	Reply Reply
}

// Reply is an SMTP reply. A transport without SMTP translates its answers to
// SMTP replies.
type Reply struct {
	// Code is the 3-digit reply code, for example 250 or 550.
	Code int
	// Enhanced is the enhanced status code, for example "5.1.1", or "".
	Enhanced string
	// Text is the text of the reply.
	Text string
}

// Accepted reports whether the code is a 2xx code.
func (r Reply) Accepted() bool { return r.Code >= 200 && r.Code < 300 }

// Temporary reports whether the code is a 4xx code.
func (r Reply) Temporary() bool { return r.Code >= 400 && r.Code < 500 }

// String returns the reply as 1 line, for example
// "550 5.1.1 mailbox unavailable".
func (r Reply) String() string {
	parts := make([]string, 0, 3)
	parts = append(parts, strconv.Itoa(r.Code))
	if r.Enhanced != "" {
		parts = append(parts, r.Enhanced)
	}
	if r.Text != "" {
		parts = append(parts, r.Text)
	}
	return strings.Join(parts, " ")
}

// status returns the code and the enhanced code, for example "550 5.1.1".
func (r Reply) status() string {
	if r.Enhanced == "" {
		return strconv.Itoa(r.Code)
	}
	return strconv.Itoa(r.Code) + " " + r.Enhanced
}

// CallStatus implements [dokime.CallStatuser].
func (d *Delivery) CallStatus() string { return d.Result.Reply.status() }

// DescribeDetail implements [dokime.CallDetail]. It shows these items:
//
//   - the envelope
//   - the result
//   - the main headers
//   - the part tree
//   - the start of the text
func (d *Delivery) DescribeDetail(bool) string {
	var sb strings.Builder
	sb.WriteString("\n--- mail ---")
	fmt.Fprintf(&sb, "\ntransport: %s", d.Transport)
	if d.Conn.TLS {
		sb.WriteString(", TLS")
	}
	if d.Conn.AuthUser != "" {
		fmt.Fprintf(&sb, ", auth %s", d.Conn.AuthUser)
	}
	fmt.Fprintf(&sb, "\nenvelope: from <%s> to %s", d.Envelope.From, angleList(d.Envelope.To))
	fmt.Fprintf(&sb, "\nresult: %s", d.Result.Reply)
	for _, r := range d.Result.Recipients {
		if !r.Reply.Accepted() {
			fmt.Fprintf(&sb, "\n  <%s>: %s", r.Addr, r.Reply)
		}
	}
	m := d.Message
	if m.ParseErr != nil {
		fmt.Fprintf(&sb, "\nparse error: %v", m.ParseErr)
	}
	for _, key := range []string{"From", "To", "Cc", "Reply-To", "Subject"} {
		if v := m.Header.Get(key); v != "" {
			fmt.Fprintf(&sb, "\n%s: %s", key, v)
		}
	}
	if m.Root != nil {
		sb.WriteString("\nparts:")
		describePart(&sb, m.Root, 1)
	}
	// A mail without a text part shows its HTML part.
	label, p := "text", m.Text()
	if p == nil {
		label, p = "html", m.HTML()
	}
	if p != nil {
		sb.WriteString("\n" + label + ":")
		lines := strings.Split(strings.TrimRight(string(p.Body), "\r\n"), "\n")
		for i, line := range lines {
			if i == maxDetailLines {
				fmt.Fprintf(&sb, "\n  ... %d more lines", len(lines)-i)
				break
			}
			sb.WriteString("\n  ")
			sb.WriteString(strings.TrimRight(line, "\r"))
		}
	}
	return sb.String()
}

// maxDetailLines is the number of lines of the text part that a failure
// message shows.
const maxDetailLines = 20

// display returns the place of the delivery in the call log, for example:
//
//	alice@example.com "Welcome" (+2)
func (d *Delivery) display() string {
	var sb strings.Builder
	if len(d.Envelope.To) > 0 {
		sb.WriteString(d.Envelope.To[0])
	} else {
		sb.WriteString("<no recipient>")
	}
	if subject := d.Message.Subject(); subject != "" {
		sb.WriteString(" ")
		sb.WriteString(strconv.Quote(subject))
	}
	if n := len(d.Envelope.To) - 1; n > 0 {
		sb.WriteString(" (+")
		sb.WriteString(strconv.Itoa(n))
		sb.WriteString(")")
	}
	return sb.String()
}

func describePart(sb *strings.Builder, p *Part, depth int) {
	sb.WriteString("\n")
	sb.WriteString(strings.Repeat("  ", depth))
	sb.WriteString(p.ContentType)
	if p.Filename != "" {
		sb.WriteString(" ")
		sb.WriteString(strconv.Quote(p.Filename))
	}
	if len(p.Parts) == 0 {
		fmt.Fprintf(sb, " (%d bytes)", len(p.Body))
	}
	for _, c := range p.Parts {
		describePart(sb, c, depth+1)
	}
}

func angleList(addrs []string) string {
	if len(addrs) == 0 {
		return "(none)"
	}
	out := make([]string, len(addrs))
	for i, a := range addrs {
		out[i] = "<" + a + ">"
	}
	return strings.Join(out, ", ")
}

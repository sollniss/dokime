// This file contains the assertion types of a message and of its parts.

package mailenv

import (
	"fmt"
	"net/mail"
	"slices"
	"strconv"
	"strings"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/assertion"
	"github.com/sollniss/dokime/ext"
	"github.com/sollniss/dokime/x/htmlq"
)

// MessageMixin is the type constraint for the message types of this package.
// Only a type that embeds [MessageBase] implements it.
type MessageMixin interface {
	messageSource() (*Delivery, *assertion.Chain, dokime.TestingT)
}

// MessageBase has the assertion methods that all message types share. Each
// message struct must embed MessageBase[*Self]. After an assertion on a
// message fails, the later assertions on the same message do nothing.
//
// The assertions on the content are on the parts: [MessageBase.Text],
// [MessageBase.HTML], and [MessageBase.Attachments]. To give the parts a
// type with your own mixins, embed [PartsAs]. For data without an assertion,
// read the Delivery field.
type MessageBase[Self MessageMixin] struct {
	// defaultParts gives MessageBase the methods Text, HTML, and Attachments.
	// The methods of a PartsAs mixin replace them.
	defaultParts

	// Delivery is the record of the attempt.
	Delivery *Delivery

	Owner Self
	Chain *assertion.Chain

	t     dokime.TestingT
	mixin ext.MixinBase[Self]
}

func (b *MessageBase[Self]) messageSource() (*Delivery, *assertion.Chain, dokime.TestingT) {
	return b.Delivery, b.Chain, b.t
}

// DefaultMessage is the message without extensions.
type DefaultMessage struct {
	MessageBase[*DefaultMessage]
}

func bindMessage[M MessageMixin](d *Delivery, chain *assertion.Chain, t dokime.TestingT) M {
	payload := &assertion.Payload{T: t, Body: d.Message.Raw}
	return ext.Compose(func(b *MessageBase[M], self M) *ext.MixinBase[M] {
		b.Delivery, b.Owner, b.Chain, b.t = d, self, chain, t
		b.defaultParts = defaultParts{d: d, chain: chain, t: t}
		b.mixin = ext.MixinBase[M]{Payload: payload, Owner: self, Chain: chain}
		return &b.mixin
	})
}

// failf fails the step name with the message.
func (b *MessageBase[Self]) failf(name, format string, args ...any) {
	b.t.Helper()
	b.Chain.Derive(name).Failf("assert", format, args...)
}

func (b *MessageBase[Self]) addresses(name string, got []string, want []string) Self {
	b.t.Helper()
	if b.Chain.Failed() {
		return b.Owner
	}
	if !sameAddresses(got, want) {
		b.failf(name, "got %s, want %s", angleList(got), angleList(want))
	}
	return b.Owner
}

// From checks that the From header has exactly these addresses, in any order.
func (b *MessageBase[Self]) From(addrs ...string) Self {
	b.t.Helper()
	return b.addresses("From", addressStrings(b.Delivery.Message.From()), addrs)
}

// To checks that the To header has exactly these addresses, in any order.
func (b *MessageBase[Self]) To(addrs ...string) Self {
	b.t.Helper()
	return b.addresses("To", addressStrings(b.Delivery.Message.To()), addrs)
}

// Cc checks that the Cc header has exactly these addresses, in any order.
func (b *MessageBase[Self]) Cc(addrs ...string) Self {
	b.t.Helper()
	return b.addresses("Cc", addressStrings(b.Delivery.Message.Cc()), addrs)
}

// Bcc checks that the message has exactly these Bcc recipients, in any
// order. A Bcc recipient gets the message, but is not in the To header or the
// Cc header.
func (b *MessageBase[Self]) Bcc(addrs ...string) Self {
	b.t.Helper()
	return b.addresses("Bcc", b.Delivery.Bcc(), addrs)
}

// Subject checks the subject.
func (b *MessageBase[Self]) Subject(want string) Self {
	b.t.Helper()
	if b.Chain.Failed() {
		return b.Owner
	}
	if got := b.Delivery.Message.Subject(); got != want {
		b.failf("Subject", "got %q, want %q", got, want)
	}
	return b.Owner
}

// Header checks that the header key has exactly these values, in this order.
// Without values, Header checks that the message has no such header.
func (b *MessageBase[Self]) Header(key string, values ...string) Self {
	b.t.Helper()
	if b.Chain.Failed() {
		return b.Owner
	}
	raw := b.Delivery.Message.Header.Values(key)
	got := make([]string, len(raw))
	for i, v := range raw {
		got[i] = b.Delivery.Message.DecodeHeader(v)
	}
	if !slices.Equal(got, values) {
		b.failf("Header("+key+")", "got %q, want %q", got, values)
	}
	return b.Owner
}

// Accepted checks that the upstream accepted the message.
func (b *MessageBase[Self]) Accepted() Self {
	b.t.Helper()
	if b.Chain.Failed() {
		return b.Owner
	}
	if r := b.Delivery.Result.Reply; !r.Accepted() {
		b.failf("Accepted", "the upstream rejected the message: %s", r)
	}
	return b.Owner
}

// Rejected checks that the upstream rejected the message.
func (b *MessageBase[Self]) Rejected() Self {
	b.t.Helper()
	if b.Chain.Failed() {
		return b.Owner
	}
	if r := b.Delivery.Result.Reply; r.Accepted() {
		b.failf("Rejected", "the upstream accepted the message: %s", r)
	}
	return b.Owner
}

// Check calls each function with the delivery. If a function returns an
// error, Check fails the test with the message of the error and calls no more
// functions.
func (b *MessageBase[Self]) Check(fns ...func(d *Delivery) error) Self {
	b.t.Helper()
	b.Chain.Check(b.Delivery, fns...)
	return b.Owner
}

// defaultParts gives [MessageBase] the part methods with the part type
// [*DefaultPart].
type defaultParts struct {
	d     *Delivery
	chain *assertion.Chain
	t     dokime.TestingT
}

// Text returns the first text/plain part that is not an attachment. If the
// message has no such part, Text fails the test.
func (p defaultParts) Text() *DefaultPart {
	p.t.Helper()
	return partOf[*DefaultPart](p.d, p.chain, p.t, "Text", (*Message).Text, "text/plain part")
}

// HTML finds the elements of the HTML part that match the CSS selector. It
// returns the [htmlq.HTMLAsserter] for them:
//
//	msg.HTML("a.confirm").
//		Attr("href", "https://app.example/confirm")
//	href, _ := msg.HTML("a.confirm").Get().
//		Attr("href")
//
// The HTML part is the first text/html part that is not an attachment. If the
// message has no such part, HTML fails the test.
func (p defaultParts) HTML(selector string) *htmlq.HTMLAsserter[*DefaultPart] {
	p.t.Helper()
	return partOf[*DefaultPart](p.d, p.chain, p.t, "HTML", (*Message).HTML, "text/html part").HTML(selector)
}

// Attachments returns the attached files of the message.
func (p defaultParts) Attachments() *AttachmentSetOf[*DefaultPart] {
	return newAttachmentSet[*DefaultPart](p.d, p.chain, p.t)
}

// PartsAs is a message mixin. With it, the part methods of the message type
// return the parts as the type P, so the parts have the mixins of P.
type PartsAs[Self MessageMixin, P PartMixin] struct {
	*ext.MixinBase[Self]
}

// Text returns the first text/plain part that is not an attachment as the
// type P. If the message has no such part, Text fails the test.
func (m *PartsAs[Self, P]) Text() P {
	d, chain, t := m.Owner.messageSource()
	t.Helper()
	return partOf[P](d, chain, t, "Text", (*Message).Text, "text/plain part")
}

// HTML returns the first text/html part that is not an attachment as the type
// P. If the message has no such part, HTML fails the test. Without PartsAs,
// the HTML method of a message takes a CSS selector.
func (m *PartsAs[Self, P]) HTML() P {
	d, chain, t := m.Owner.messageSource()
	t.Helper()
	return partOf[P](d, chain, t, "HTML", (*Message).HTML, "text/html part")
}

// Attachments returns the attached files of the message, each as the type P.
func (m *PartsAs[Self, P]) Attachments() *AttachmentSetOf[P] {
	d, chain, t := m.Owner.messageSource()
	return newAttachmentSet[P](d, chain, t)
}

// PartsOf returns the part of a message as the type P, for a message type
// without [PartsAs]. find selects the part. If find returns nil, PartsOf fails
// the test.
func PartsOf[P PartMixin, M MessageMixin](msg M, find func(*Message) *Part) P {
	d, chain, t := msg.messageSource()
	t.Helper()
	return partOf[P](d, chain, t, "Part", find, "matching part")
}

func partOf[P PartMixin](
	d *Delivery, chain *assertion.Chain, t dokime.TestingT,
	name string, find func(*Message) *Part, missing string,
) P {
	t.Helper()
	c := chain.Derive(name)
	p := find(d.Message)
	if p == nil {
		if !chain.Failed() {
			c.Failf("assert", "the message has no %s", missing)
		}
		p = &Part{}
	}
	return bindPart[P](p, c, t)
}

// AttachmentSetOf is the set of the attached files of a message. P is the
// part type. [AttachmentSet] is the set with the part type [*DefaultPart].
// After an assertion on the message fails, the later assertions on the set do
// nothing.
//
// The embedded [assertion.Set] has the assertions on the number of files, for
// example Count and None. It also has the access to the files, for example At
// and All.
type AttachmentSetOf[P PartMixin] struct {
	assertion.Set[*AttachmentSetOf[P], P]

	parts []*Part
	chain *assertion.Chain
	t     dokime.TestingT
}

// AttachmentSet is the attachment set with the part type [*DefaultPart].
type AttachmentSet = AttachmentSetOf[*DefaultPart]

func newAttachmentSet[P PartMixin](d *Delivery, chain *assertion.Chain, t dokime.TestingT) *AttachmentSetOf[P] {
	s := &AttachmentSetOf[P]{parts: d.Message.Attachments(), chain: chain.Derive("Attachments"), t: t}
	s.Set = assertion.NewSet(assertion.SetConfig[*AttachmentSetOf[P], P]{
		Owner: s,
		Chain: s.chain,
		Len:   len(s.parts),
		At: func(i int) P {
			return bindPart[P](s.parts[i], s.chain.Derive("At("+strconv.Itoa(i)+")"), t)
		},
		Empty:   func() P { return bindPart[P](&Part{}, s.chain, t) },
		Noun:    "attachment",
		Summary: s.summary,
	})
	return s
}

// summary lists the file names of the set for a failure message.
func (s *AttachmentSetOf[P]) summary() string {
	names := make([]string, len(s.parts))
	for i, p := range s.parts {
		names[i] = p.Filename
	}
	return fmt.Sprintf("\nattachments: %q", names)
}

// Named returns the attached file with the name. If the message has no such
// file, Named fails the test and returns an empty file.
func (s *AttachmentSetOf[P]) Named(filename string) P {
	s.t.Helper()
	c := s.chain.Derive("Named(" + filename + ")")
	for _, p := range s.parts {
		if p.Filename == filename {
			return bindPart[P](p, c, s.t)
		}
	}
	if !s.chain.Failed() {
		c.Failf("assert", "no attachment %q%s", filename, s.summary())
	}
	return bindPart[P](&Part{}, c, s.t)
}

// PartMixin is the type constraint for the part types of this package. Only a
// type that embeds [PartBase] implements it.
type PartMixin interface {
	isPartMixin()
}

// PartBase has the assertion methods that all part types share. Each part
// struct must embed PartBase[*Self]. The payload of the mixins for every
// protocol is [Part.Body], so the assertions of x/jsonq and x/htmlq work on a
// part. The part shares the failure chain of its message.
type PartBase[Self PartMixin] struct {
	// Part is the MIME part.
	Part *Part

	Owner Self
	Chain *assertion.Chain

	t     dokime.TestingT
	mixin ext.MixinBase[Self]
}

func (b *PartBase[Self]) isPartMixin() {}

// DefaultPart is the part without extensions of your own. It has the HTML
// assertions of package htmlq, for an HTML part or an attached HTML file.
type DefaultPart struct {
	PartBase[*DefaultPart]
	htmlq.HTMLExt[*DefaultPart]
}

func bindPart[P PartMixin](p *Part, chain *assertion.Chain, t dokime.TestingT) P {
	payload := &assertion.Payload{T: t, Body: p.Body}
	return ext.Compose(func(b *PartBase[P], self P) *ext.MixinBase[P] {
		b.Part, b.Owner, b.Chain, b.t = p, self, chain, t
		b.mixin = ext.MixinBase[P]{Payload: payload, Owner: self, Chain: chain}
		return &b.mixin
	})
}

func (b *PartBase[Self]) failf(name, format string, args ...any) {
	b.t.Helper()
	b.Chain.Derive(name).Failf("assert", format, args...)
}

// String returns the content as a string.
func (b *PartBase[Self]) String() string { return string(b.Part.Body) }

// Content returns the content of the part, with the transfer encoding
// decoded. Do not change the slice.
func (b *PartBase[Self]) Content() []byte { return b.Part.Body }

// Size returns the number of bytes of the content.
func (b *PartBase[Self]) Size() int { return len(b.Part.Body) }

// ContentType checks the media type without parameters, for example
// "text/plain".
func (b *PartBase[Self]) ContentType(want string) Self {
	b.t.Helper()
	if b.Chain.Failed() {
		return b.Owner
	}
	if got := b.Part.ContentType; !strings.EqualFold(got, want) {
		b.failf("ContentType", "got %q, want %q", got, want)
	}
	return b.Owner
}

// Filename checks the name of the attached file.
func (b *PartBase[Self]) Filename(want string) Self {
	b.t.Helper()
	if b.Chain.Failed() {
		return b.Owner
	}
	if got := b.Part.Filename; got != want {
		b.failf("Filename", "got %q, want %q", got, want)
	}
	return b.Owner
}

// Equal checks that the content is exactly the text.
func (b *PartBase[Self]) Equal(want string) Self {
	b.t.Helper()
	if b.Chain.Failed() {
		return b.Owner
	}
	if got := string(b.Part.Body); got != want {
		b.failf("Equal", "got %q, want %q", got, want)
	}
	return b.Owner
}

// Contains checks that the content contains the text.
func (b *PartBase[Self]) Contains(sub string) Self {
	b.t.Helper()
	if b.Chain.Failed() {
		return b.Owner
	}
	if !strings.Contains(string(b.Part.Body), sub) {
		b.failf("Contains", "the content does not contain %q:\n%s", sub, b.Part.Body)
	}
	return b.Owner
}

// Match returns the matches of the regular expression in the content, as a
// [assertion.MatchSet]. Its assertions return the part:
//
//	msg.Text().Match(`Order #\d+`).Exists()
//	token := msg.Text().Match(`token=(\w+)`).
//		First().Group(1)
//
// If the expression is not valid, Match panics.
func (b *PartBase[Self]) Match(expr string) *assertion.MatchSet[Self] {
	return assertion.NewMatchSet(b.Owner, b.Chain, b.Part.Body, expr)
}

// Check calls each [assertion.PayloadCheck] with the content of the part. If a
// function returns an error, Check fails the test with the message of the
// error and calls no more functions.
func (b *PartBase[Self]) Check(fns ...assertion.PayloadCheck) Self {
	b.t.Helper()
	b.Chain.Check(b.mixin.Payload, fns...)
	return b.Owner
}

func addressStrings(list []*mail.Address) []string {
	out := make([]string, len(list))
	for i, a := range list {
		out[i] = a.Address
	}
	return out
}

func sameAddresses(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	norm := func(s []string) []string {
		out := make([]string, len(s))
		for i, a := range s {
			out[i] = strings.ToLower(a)
		}
		slices.Sort(out)
		return out
	}
	return slices.Equal(norm(got), norm(want))
}

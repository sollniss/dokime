// This file contains the parsed content of a message: [Message] and [Part].

package mailenv

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"iter"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"net/textproto"
	"strings"
	"time"
	"unicode/utf8"

	htmlcharset "golang.org/x/net/html/charset"

	"github.com/sollniss/dokime"
)

// Message is the content of a message.
type Message struct {
	// Header is the header of the message.
	Header textproto.MIMEHeader
	// Raw is the message as the transport received it. It is nil if the
	// transport received no MIME message.
	Raw []byte
	// Root is the top part of the message, or nil for a message without
	// content.
	Root *Part
	// ParseErr is the error of the parse of Raw, or nil. The other fields
	// hold the data before the error.
	ParseErr error

	// charsets converts the charsets of the header words, or is nil.
	charsets CharsetReader
}

// Part is 1 part of a MIME message. A multipart part has child parts and no
// body.
type Part struct {
	Header textproto.MIMEHeader
	// ContentType is the media type without parameters, for example
	// "text/plain".
	ContentType string
	// Params holds the parameters of the Content-Type header.
	Params map[string]string
	// Disposition is "attachment", "inline", or "".
	Disposition string
	// Filename is the name of an attached file, or "".
	Filename string
	// ContentID is the Content-ID without angle brackets, or "".
	ContentID string
	// Body is the content with the transfer encoding decoded. The text of a
	// text part is UTF-8.
	Body []byte
	// Parts holds the child parts of a multipart part.
	Parts []*Part
}

// IsAttachment reports whether the part is an attachment. An attachment is a
// part with the disposition "attachment", or a part with a file name that is
// not inline.
func (p *Part) IsAttachment() bool {
	return p.Disposition == "attachment" || (p.Filename != "" && p.Disposition != "inline")
}

// CharsetReader returns a reader that converts the text of input from the
// charset to UTF-8. It has the type of the CharsetReader field of
// [mime.WordDecoder].
type CharsetReader func(charset string, input io.Reader) (io.Reader, error)

// WithCharsetReader is an option of [WithUpstream]. It replaces the function
// that converts the text of a message to UTF-8, for the bodies and for the
// header words. Without it, the upstream knows the charsets of package
// golang.org/x/net/html/charset.
func WithCharsetReader(fn CharsetReader) dokime.UpstreamOption { return charsetOption{fn: fn} }

type charsetOption struct{ fn CharsetReader }

// ApplyUpstream implements [dokime.UpstreamOption]. It returns an error,
// because [WithUpstream] never calls it: a call means that the option is on
// an upstream that is not a mail upstream.
func (charsetOption) ApplyUpstream(*dokime.UpstreamConfig) error {
	return errors.New("mailenv: WithCharsetReader works only with mailenv.WithUpstream")
}

func (o charsetOption) applyMail(c *TransportConfig) error {
	if o.fn == nil {
		return errors.New("mailenv: WithCharsetReader: the function must not be nil")
	}
	c.charsets = o.fn
	return nil
}

// ParseMessage parses an RFC 5322 message. It always returns a message. If
// the message is not valid, ParseErr holds the error. The returned message
// holds the data before the error. A transport parses with
// [TransportContext.ParseMessage], which also uses the charsets of the
// upstream.
func ParseMessage(raw []byte) *Message { return parser{}.parse(raw) }

// parser parses messages with the charsets of 1 upstream.
type parser struct {
	charsets CharsetReader
}

func (ps parser) parse(raw []byte) *Message {
	m := &Message{Raw: raw, Header: textproto.MIMEHeader{}, charsets: ps.charsets}
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		m.ParseErr = fmt.Errorf("mailenv: read message: %w", err)
		return m
	}
	m.Header = textproto.MIMEHeader(msg.Header)
	body, err := io.ReadAll(msg.Body)
	if err != nil {
		m.ParseErr = fmt.Errorf("mailenv: read body: %w", err)
		return m
	}
	m.Root, m.ParseErr = ps.parsePart(m.Header, body, 0)
	return m
}

// maxPartDepth limits the depth of nested multipart parts.
const maxPartDepth = 32

func (ps parser) parsePart(h textproto.MIMEHeader, body []byte, depth int) (*Part, error) {
	p, errs := ps.partHeader(h)
	if strings.HasPrefix(p.ContentType, "multipart/") {
		return p, errors.Join(append(errs, ps.parseChildren(p, body, depth))...)
	}
	decoded, err := decodeTransfer(h.Get("Content-Transfer-Encoding"), body)
	if err != nil {
		errs = append(errs, err)
	}
	if strings.HasPrefix(p.ContentType, "text/") {
		if decoded, err = toUTF8(ps.charsets, p.Params["charset"], decoded); err != nil {
			errs = append(errs, err)
		}
	}
	p.Body = decoded
	return p, errors.Join(errs...)
}

// partHeader returns a part with the values of the header. A header value that
// does not parse keeps the default of the part and returns an error. If only
// a parameter does not parse, the part has the media type without parameters.
func (ps parser) partHeader(h textproto.MIMEHeader) (*Part, []error) {
	p := &Part{Header: h, ContentType: "text/plain", Params: map[string]string{"charset": "us-ascii"}}
	var errs []error
	if ct := h.Get("Content-Type"); ct != "" {
		mt, params, err := mime.ParseMediaType(ct)
		if err != nil {
			errs = append(errs, fmt.Errorf("mailenv: Content-Type %q: %w", ct, err))
		}
		if mt != "" {
			if params == nil {
				params = map[string]string{}
			}
			p.ContentType, p.Params = mt, params
		}
	}
	if cd := h.Get("Content-Disposition"); cd != "" {
		disp, params, err := mime.ParseMediaType(cd)
		if err != nil {
			errs = append(errs, fmt.Errorf("mailenv: Content-Disposition %q: %w", cd, err))
		}
		if disp != "" {
			p.Disposition = disp
			p.Filename = decodeWords(ps.charsets, params["filename"])
			if p.Filename == "" {
				p.Filename = extendedParam(ps.charsets, cd, "filename")
			}
		}
	}
	if p.Filename == "" {
		p.Filename = decodeWords(ps.charsets, p.Params["name"])
		if ct := h.Get("Content-Type"); p.Filename == "" && ct != "" {
			p.Filename = extendedParam(ps.charsets, ct, "name")
		}
	}
	p.ContentID = strings.Trim(strings.TrimSpace(h.Get("Content-Id")), "<>")
	return p, errs
}

// parseChildren parses the body of the multipart part p into its child parts.
func (ps parser) parseChildren(p *Part, body []byte, depth int) error {
	if depth >= maxPartDepth {
		return errors.New("mailenv: multipart nesting is too deep")
	}
	boundary := p.Params["boundary"]
	if boundary == "" {
		return errors.New("mailenv: multipart part without boundary")
	}
	var errs []error
	r := multipart.NewReader(bytes.NewReader(body), boundary)
	for {
		// NextRawPart keeps the transfer encoding, so the header stays as the
		// application sent it.
		raw, err := r.NextRawPart()
		if errors.Is(err, io.EOF) {
			return errors.Join(errs...)
		}
		if err != nil {
			return errors.Join(append(errs, fmt.Errorf("mailenv: multipart: %w", err))...)
		}
		data, err := io.ReadAll(raw)
		if err != nil {
			return errors.Join(append(errs, fmt.Errorf("mailenv: multipart: %w", err))...)
		}
		child, err := ps.parsePart(raw.Header, data, depth+1)
		p.Parts = append(p.Parts, child)
		if err != nil {
			errs = append(errs, err)
		}
	}
}

func decodeTransfer(encoding string, body []byte) ([]byte, error) {
	switch strings.ToLower(strings.TrimSpace(encoding)) {
	case "base64":
		// Base64 lines end with CRLF. The decoder of the standard library
		// ignores the line endings only through a reader.
		out, err := io.ReadAll(base64.NewDecoder(base64.StdEncoding, newlineStripper{bytes.NewReader(body)}))
		if err != nil {
			return body, fmt.Errorf("mailenv: base64 body: %w", err)
		}
		return out, nil
	case "quoted-printable":
		out, err := io.ReadAll(quotedprintable.NewReader(bytes.NewReader(body)))
		if err != nil {
			return body, fmt.Errorf("mailenv: quoted-printable body: %w", err)
		}
		return out, nil
	default:
		return body, nil
	}
}

// newlineStripper removes CR, LF, and spaces from the bytes of a reader.
type newlineStripper struct{ r io.Reader }

func (s newlineStripper) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	j := 0
	for _, b := range p[:n] {
		if b != '\r' && b != '\n' && b != ' ' && b != '\t' {
			p[j] = b
			j++
		}
	}
	return j, err
}

// toUTF8 converts text in the charset to UTF-8. The function charsets
// converts the text. Without charsets, toUTF8 knows the charsets of package
// golang.org/x/net/html/charset. If the function fails, toUTF8 returns the
// text unchanged and an error.
//
// A 7-bit charset, for example ISO-2022-JP, writes text outside ASCII with
// ASCII bytes, so toUTF8 converts text of only ASCII bytes too. For an unknown
// charset, such text stays as it is without an error.
func toUTF8(charsets CharsetReader, charset string, b []byte) ([]byte, error) {
	switch strings.ToLower(strings.TrimSpace(charset)) {
	case "", "utf-8", "utf8", "us-ascii", "ascii":
		return b, nil
	}
	if charsets == nil {
		charsets = htmlcharset.NewReaderLabel
	}
	r, err := charsets(charset, bytes.NewReader(b))
	if err != nil {
		if isASCII(b) {
			return b, nil
		}
		return b, fmt.Errorf("mailenv: charset %q: %w", charset, err)
	}
	out, err := io.ReadAll(r)
	if err != nil {
		return b, fmt.Errorf("mailenv: charset %q: %w", charset, err)
	}
	return out, nil
}

func isASCII(b []byte) bool {
	for _, c := range b {
		if c >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// wordDecoder returns a decoder of RFC 2047 words with the charsets of
// [toUTF8].
func wordDecoder(charsets CharsetReader) *mime.WordDecoder {
	return &mime.WordDecoder{
		CharsetReader: func(charset string, input io.Reader) (io.Reader, error) {
			b, err := io.ReadAll(input)
			if err != nil {
				return nil, err
			}
			if b, err = toUTF8(charsets, charset, b); err != nil {
				return nil, err
			}
			return bytes.NewReader(b), nil
		},
	}
}

// decodeWords decodes the RFC 2047 words of a header value, with the charsets
// of [toUTF8]. If a word does not decode, decodeWords returns the value
// unchanged.
func decodeWords(charsets CharsetReader, s string) string {
	out, err := wordDecoder(charsets).DecodeHeader(s)
	if err != nil {
		return s
	}
	return out
}

// DecodeHeader decodes the RFC 2047 words of a header value of the message. If
// a word does not decode, DecodeHeader returns the value unchanged.
func (m *Message) DecodeHeader(value string) string { return decodeWords(m.charsets, value) }

// From returns the addresses of the From header.
func (m *Message) From() []*mail.Address { return m.addressList("From") }

// To returns the addresses of the To header.
func (m *Message) To() []*mail.Address { return m.addressList("To") }

// Cc returns the addresses of the Cc header.
func (m *Message) Cc() []*mail.Address { return m.addressList("Cc") }

// ReplyTo returns the addresses of the Reply-To header.
func (m *Message) ReplyTo() []*mail.Address { return m.addressList("Reply-To") }

// Subject returns the subject with the RFC 2047 words decoded.
func (m *Message) Subject() string { return m.DecodeHeader(m.Header.Get("Subject")) }

// MessageID returns the value of the Message-ID header.
func (m *Message) MessageID() string { return strings.TrimSpace(m.Header.Get("Message-Id")) }

// Date returns the time of the Date header. If the header is missing or not
// valid, Date returns the zero time.
func (m *Message) Date() time.Time {
	t, err := mail.ParseDate(m.Header.Get("Date"))
	if err != nil {
		return time.Time{}
	}
	return t
}

// Parts returns an iterator over all parts of the message, depth first. The
// first part is Root.
func (m *Message) Parts() iter.Seq[*Part] {
	return func(yield func(*Part) bool) {
		if m.Root != nil {
			walkParts(m.Root, yield)
		}
	}
}

// Text returns the first text/plain part that is not an attachment, or nil.
func (m *Message) Text() *Part { return m.firstBody("text/plain") }

func walkParts(p *Part, yield func(*Part) bool) bool {
	if !yield(p) {
		return false
	}
	for _, c := range p.Parts {
		if !walkParts(c, yield) {
			return false
		}
	}
	return true
}

// HTML returns the first text/html part that is not an attachment, or nil.
func (m *Message) HTML() *Part { return m.firstBody("text/html") }

// Attachments returns the attached files of the message, see
// [Part.IsAttachment].
func (m *Message) Attachments() []*Part {
	var out []*Part
	for p := range m.Parts() {
		if len(p.Parts) == 0 && p.IsAttachment() {
			out = append(out, p)
		}
	}
	return out
}

// Attachment returns the attached file with the name, or nil.
func (m *Message) Attachment(filename string) *Part {
	for _, p := range m.Attachments() {
		if p.Filename == filename {
			return p
		}
	}
	return nil
}

// addressList parses the addresses of the header key. It decodes the display
// names with the charsets of [toUTF8].
func (m *Message) addressList(key string) []*mail.Address {
	value := m.Header.Get(key)
	if value == "" {
		return nil
	}
	parser := mail.AddressParser{WordDecoder: wordDecoder(m.charsets)}
	list, err := parser.ParseList(value)
	if err != nil {
		return nil
	}
	return list
}

// firstBody returns the first part with the media type that has no child parts
// and is not an attachment, or nil.
func (m *Message) firstBody(contentType string) *Part {
	for p := range m.Parts() {
		if len(p.Parts) == 0 && p.ContentType == contentType && !p.IsAttachment() {
			return p
		}
	}
	return nil
}

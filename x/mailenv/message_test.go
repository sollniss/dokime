package mailenv_test

import (
	"encoding/base64"
	"io"
	"strings"
	"testing"

	"github.com/sollniss/dokime/x/mailenv"
)

const multipartMessage = "From: =?utf-8?q?J=C3=BCrgen?= <j@example.com>\r\n" +
	"To: a@example.com, \"B\" <b@example.com>\r\n" +
	"Cc: c@example.com\r\n" +
	"Subject: =?iso-8859-1?q?Gr=FC=DFe?=\r\n" +
	"Message-ID: <1@example.com>\r\n" +
	"Date: Wed, 18 Nov 2026 10:00:00 +0000\r\n" +
	"MIME-Version: 1.0\r\n" +
	"Content-Type: multipart/mixed; boundary=outer\r\n" +
	"\r\n" +
	"--outer\r\n" +
	"Content-Type: multipart/alternative; boundary=inner\r\n" +
	"\r\n" +
	"--inner\r\n" +
	"Content-Type: text/plain; charset=iso-8859-1\r\n" +
	"Content-Transfer-Encoding: quoted-printable\r\n" +
	"\r\n" +
	"Gr=FC=DFe=\r\n aus Berlin\r\n" +
	"--inner\r\n" +
	"Content-Type: text/html; charset=utf-8\r\n" +
	"\r\n" +
	"<p>Hallo</p>\r\n" +
	"--inner--\r\n" +
	"--outer\r\n" +
	"Content-Type: application/pdf; name=\"invoice.pdf\"\r\n" +
	"Content-Disposition: attachment; filename=\"invoice.pdf\"\r\n" +
	"Content-Transfer-Encoding: base64\r\n" +
	"\r\n" +
	"JVBERi0x\r\nLjQK\r\n" +
	"--outer\r\n" +
	"Content-Type: image/png\r\n" +
	"Content-Disposition: inline; filename=\"logo.png\"\r\n" +
	"Content-ID: <logo@example.com>\r\n" +
	"\r\n" +
	"PNG\r\n" +
	"--outer--\r\n"

func TestParseMessage_Multipart(t *testing.T) {
	m := mailenv.ParseMessage([]byte(multipartMessage))
	if m.ParseErr != nil {
		t.Fatal(m.ParseErr)
	}
	if got := m.Subject(); got != "Grüße" {
		t.Errorf("Subject = %q", got)
	}
	if from := m.From(); len(from) != 1 || from[0].Name != "Jürgen" || from[0].Address != "j@example.com" {
		t.Errorf("From = %v", from)
	}
	if to := m.To(); len(to) != 2 || to[1].Address != "b@example.com" {
		t.Errorf("To = %v", to)
	}
	if got := m.MessageID(); got != "<1@example.com>" {
		t.Errorf("MessageID = %q", got)
	}
	if m.Date().IsZero() {
		t.Error("Date is zero")
	}
	if got := string(m.Text().Body); got != "Grüße aus Berlin" {
		t.Errorf("Text = %q", got)
	}
	if got := string(m.HTML().Body); got != "<p>Hallo</p>" {
		t.Errorf("HTML = %q", got)
	}
	atts := m.Attachments()
	if len(atts) != 1 || atts[0].Filename != "invoice.pdf" || string(atts[0].Body) != "%PDF-1.4\n" {
		t.Fatalf("Attachments = %+v", atts)
	}
	n := 0
	for p := range m.Parts() {
		n++
		if p.ContentID == "logo@example.com" && p.IsAttachment() {
			t.Error("an inline part is not an attachment")
		}
	}
	if n != 6 {
		t.Errorf("Parts yields %d parts, want 6", n)
	}
}

func TestParseMessage_InvalidKeepsRaw(t *testing.T) {
	raw := []byte("no header separator")
	m := mailenv.ParseMessage(raw)
	if m.ParseErr == nil {
		t.Fatal("want a parse error")
	}
	if string(m.Raw) != string(raw) || m.Root != nil {
		t.Errorf("message = %+v", m)
	}
}

func TestParseMessage_MissingBoundary(t *testing.T) {
	m := mailenv.ParseMessage([]byte("Content-Type: multipart/mixed\r\n\r\nbody"))
	if m.ParseErr == nil || !strings.Contains(m.ParseErr.Error(), "boundary") {
		t.Errorf("ParseErr = %v", m.ParseErr)
	}
	if m.Root == nil || m.Root.ContentType != "multipart/mixed" {
		t.Errorf("Root = %+v", m.Root)
	}
}

func TestParseMessage_InvalidParameterKeepsMediaType(t *testing.T) {
	m := mailenv.ParseMessage([]byte("Content-Type: text/html; charset\r\n\r\n<p>hi</p>\r\n"))
	if m.ParseErr == nil || !strings.Contains(m.ParseErr.Error(), "Content-Type") {
		t.Errorf("ParseErr = %v", m.ParseErr)
	}
	if p := m.HTML(); p == nil || !strings.Contains(string(p.Body), "<p>hi</p>") {
		t.Errorf("HTML = %+v, want the body as an HTML part", p)
	}
}

// win1252ToMessage is a message whose To header has a display name in the
// charset windows-1252, which the upstream knows without WithCharsetReader.
const win1252ToMessage = "From: no-reply@acme.example\r\n" +
	"To: =?windows-1252?Q?J=F6rg?= <joerg@example.com>\r\n" +
	"Subject: =?windows-1252?Q?Gr=FC=DFe?=\r\n" +
	"Content-Type: text/plain; charset=utf-8\r\n\r\nhi\r\n"

func TestMessage_AddressHeaderDecodesKnownCharsets(t *testing.T) {
	m := mailenv.ParseMessage([]byte(win1252ToMessage))
	if got := m.Subject(); got != "Grüße" {
		t.Fatalf("Subject = %q, want Grüße", got)
	}
	to := m.To()
	if len(to) != 1 || to[0].Address != "joerg@example.com" || to[0].Name != "Jörg" {
		t.Errorf("To() = %v, want [Jörg <joerg@example.com>]", to)
	}
}

func TestBcc_RecipientInToHeaderWithEncodedNameIsNotBcc(t *testing.T) {
	plainEnv(t).Run(t, func(s *session) {
		srv := s.MailUpstream("mailer").Server()
		err := srv.SendMail(
			s.Context(), "no-reply@acme.example", []string{"joerg@example.com"}, []byte(win1252ToMessage),
		)
		if err != nil {
			t.Fatal(err)
		}
		d := s.MailUpstream("mailer").Messages().Count(1).Last().Delivery
		if bcc := d.Bcc(); len(bcc) != 0 {
			t.Errorf("Bcc() = %q, want none: the recipient is in the To header", bcc)
		}
		s.MailUpstream("mailer").Messages(mailenv.To("joerg@example.com")).Count(1)
	})
}

// iso2022JPText is the text "日本語" in the charset ISO-2022-JP, the usual
// charset of mails in Japan. Each byte of it is an ASCII byte.
const iso2022JPText = "\x1b$BF|K\\8l\x1b(B"

func TestCharset_ConvertsSevenBitCharsets(t *testing.T) {
	raw := []byte("Subject: =?ISO-2022-JP?B?" + base64.StdEncoding.EncodeToString([]byte(iso2022JPText)) + "?=\r\n" +
		"Content-Type: text/plain; charset=ISO-2022-JP\r\n\r\n" + iso2022JPText + "\r\n")
	m := mailenv.ParseMessage(raw)
	if m.ParseErr != nil {
		t.Fatalf("ParseErr = %v", m.ParseErr)
	}
	if got := m.Subject(); got != "日本語" {
		t.Errorf("Subject = %q, want %q", got, "日本語")
	}
	if got := string(m.Text().Body); got != "日本語\r\n" {
		t.Errorf("Body = %q, want %q", got, "日本語\r\n")
	}
}

func TestCharsetReader_GetsSevenBitText(t *testing.T) {
	called := false
	reader := func(_ string, input io.Reader) (io.Reader, error) {
		called = true
		return input, nil
	}
	env := newEnv(t, mailenv.WithUpstream("mailer",
		mailenv.SMTP("smtp.example.com:25", mailenv.PlainText()), mailenv.WithCharsetReader(reader)))
	env.Run(t, func(s *session) {
		raw := []byte("Content-Type: text/plain; charset=ISO-2022-JP\r\n\r\n" + iso2022JPText + "\r\n")
		err := s.MailUpstream("mailer").Server().SendMail(s.Context(), "a@example.com", []string{"b@example.com"}, raw)
		if err != nil {
			t.Fatal(err)
		}
		s.MailUpstream("mailer").Messages().Count(1)
		if !called {
			t.Error("the CharsetReader of the upstream was not called for the ISO-2022-JP body")
		}
	})
}

func TestAttachment_FilenameInRFC2231WithKnownCharset(t *testing.T) {
	// The file name "été.txt" in ISO-8859-1, encoded as in RFC 2231.
	raw := []byte("Content-Type: multipart/mixed; boundary=b\r\n\r\n" +
		"--b\r\nContent-Type: text/plain\r\n\r\nhi\r\n" +
		"--b\r\nContent-Type: text/plain\r\n" +
		"Content-Disposition: attachment; filename*=iso-8859-1''%E9t%E9.txt\r\n\r\nfile\r\n" +
		"--b--\r\n")
	m := mailenv.ParseMessage(raw)
	if m.ParseErr != nil {
		t.Fatalf("ParseErr = %v", m.ParseErr)
	}
	atts := m.Attachments()
	if len(atts) != 1 || atts[0].Filename != "été.txt" {
		names := make([]string, len(atts))
		for i, a := range atts {
			names[i] = a.Filename
		}
		t.Errorf("attachment names = %q, want [\"été.txt\"]", names)
	}
}

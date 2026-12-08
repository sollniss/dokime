package mailenv_test

import (
	"crypto/tls"
	"net"
	"net/smtp"
	"strconv"
	"strings"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/ext"
	"github.com/sollniss/dokime/x/mailenv"
)

func newTCPEnv(t *testing.T) *dokime.EnvironmentOf[*session] {
	t.Helper()
	return newEnv(t, mailenv.WithUpstream("mailer",
		mailenv.SMTP("127.0.0.1:0", mailenv.ListenTCP(), mailenv.PlainText(),
			mailenv.RequireAuth(smtpUser, smtpPassword), mailenv.AllowInsecureAuth()),
	))
}

func TestListenTCP_ServesNetSMTPSendMail(t *testing.T) {
	newTCPEnv(t).Run(t, func(s *session) {
		srv := s.MailUpstream("mailer").Server()
		if srv.Host() != "127.0.0.1" || srv.Port() == 0 {
			t.Fatalf("Addr = %q, want a real loopback address", srv.Addr())
		}
		// net/smtp.SendMail dials the address itself. PlainAuth sends the
		// password without TLS only to localhost.
		addr := net.JoinHostPort(srv.Host(), strconv.Itoa(srv.Port()))
		auth := smtp.PlainAuth("", smtpUser, smtpPassword, srv.Host())
		err := smtp.SendMail(addr, auth, "a@example.com", []string{"b@example.com"},
			[]byte("Subject: over tcp\r\n\r\nhello\r\n"))
		if err != nil {
			t.Fatal(err)
		}
		msg := s.MailUpstream("mailer").Messages().Count(1).Last().Subject("over tcp").Accepted()
		if msg.Delivery.Conn.AuthUser != smtpUser {
			t.Errorf("AuthUser = %q", msg.Delivery.Conn.AuthUser)
		}
	})
}

func TestListenTCP_KeepsTheConfiguredHost(t *testing.T) {
	env := newEnv(t, mailenv.WithUpstream("mailer",
		mailenv.SMTP("localhost:0", mailenv.ListenTCP(), mailenv.ImplicitTLS())))
	env.Run(t, func(s *session) {
		srv := s.MailUpstream("mailer").Server()
		if srv.Host() != "localhost" || srv.Port() == 0 {
			t.Fatalf("Addr = %q, want localhost with a real port", srv.Addr())
		}
		d := tls.Dialer{
			Config: &tls.Config{ServerName: "localhost", RootCAs: ext.TestCertPool(), MinVersion: tls.VersionTLS12},
		}
		conn, err := d.DialContext(s.Context(), "tcp", srv.Addr())
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.Close()
	})
}

func TestListenTCP_CertificateNameHasNoZone(t *testing.T) {
	host := "::1%" + ipv6LoopbackInterface(t)
	env := newEnv(t, mailenv.WithUpstream("mailer",
		mailenv.SMTP(net.JoinHostPort(host, "0"), mailenv.ListenTCP(), mailenv.ImplicitTLS())))
	env.Run(t, func(s *session) {
		srv := s.MailUpstream("mailer").Server()
		if srv.Host() != host {
			t.Fatalf("Addr = %q, want the host with its zone for the dial", srv.Addr())
		}
		d := tls.Dialer{Config: srv.TLSConfig()}
		conn, err := d.DialContext(s.Context(), "tcp", srv.Addr())
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.Close()
	})
}

// ipv6LoopbackInterface returns the name of the loopback interface with the
// address ::1, for example "lo" on Linux and "lo0" on macOS. Without such an
// interface, it skips the test.
func ipv6LoopbackInterface(t *testing.T) string {
	t.Helper()
	ifaces, err := net.Interfaces()
	if err != nil {
		t.Skipf("no network interfaces: %v", err)
	}
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagLoopback == 0 || ifc.Flags&net.FlagUp == 0 {
			continue
		}
		addrs, addrErr := ifc.Addrs()
		if addrErr != nil {
			continue
		}
		for _, addr := range addrs {
			if ipnet, ok := addr.(*net.IPNet); ok && ipnet.IP.Equal(net.IPv6loopback) {
				return ifc.Name
			}
		}
	}
	t.Skip("no loopback interface has the address ::1")
	return ""
}

func TestListenTCP_EachTestGetsItsOwnPort(t *testing.T) {
	env := newTCPEnv(t)
	var addrs []string
	for range 2 {
		env.Run(t, func(s *session) { addrs = append(addrs, s.MailUpstream("mailer").Server().Addr()) })
	}
	if addrs[0] == addrs[1] {
		t.Errorf("2 tests share the address %s", addrs[0])
	}
}

func TestListenTCP_FailsInBubble(t *testing.T) {
	env := newTCPEnv(t)
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		env.RunInBubble(t, func(s *session) { s.MailUpstream("mailer").Server() })
	})
	if !failed || !strings.Contains(out, "ListenTCP does not work in a bubble") {
		t.Errorf("want a failure in the bubble:\n%s", out)
	}
}

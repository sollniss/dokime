// Package trusttest_test tests [dokime.TrustTestCertificate]. The function
// changes the roots of the whole process, so the test has its own test binary.
package trusttest_test

import (
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/ext"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/internal/engine"
)

func TestMain(m *testing.M) {
	if err := os.Setenv("GODEBUG", "http2debug=0"); err != nil {
		panic(err)
	}
	if err := dokime.TrustTestCertificate("smtp.sendgrid.net", "payments.example"); err != nil {
		panic(err)
	}
	os.Exit(m.Run())
}

// handshake runs a TLS handshake between a server of dokime and a client with
// the default configuration and the server name.
func handshake(t *testing.T, serverName string) error {
	t.Helper()
	var lc net.ListenConfig
	// The server listens on the IP address that the client dials.
	listenHost := "127.0.0.1"
	if ip := net.ParseIP(serverName); ip != nil {
		listenHost = serverName
	}
	ctx := t.Context()
	ln, err := lc.Listen(ctx, "tcp", net.JoinHostPort(listenHost, "0"))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, acceptErr := ln.Accept()
		if acceptErr != nil {
			return
		}
		server := tls.Server(conn, &tls.Config{GetCertificate: ext.GetTestCertificate, SessionTicketsDisabled: true})
		_ = server.HandshakeContext(ctx)
		_ = server.Close()
	}()
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	// The client has no RootCAs, as the client of a library that builds
	// its own configuration.
	client := tls.Client(conn, &tls.Config{ServerName: serverName})
	err = client.HandshakeContext(ctx)
	_ = client.Close()
	<-done
	return err
}

func TestDefaultClientTrustsTheListedHosts(t *testing.T) {
	for _, name := range []string{
		"smtp.sendgrid.net",
		"api.payments.example", // A name also covers its subdomains.
		"localhost", "127.0.0.1", "::1",
	} {
		if err := handshake(t, name); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestDefaultClientRejectsOtherHosts(t *testing.T) {
	for _, name := range []string{"api.stripe.com", "sendgrid.net.evil.example"} {
		err := handshake(t, name)
		if err == nil || !strings.Contains(err.Error(), "not permitted") {
			t.Errorf("%s: err = %v, want a rejection by the name constraints", name, err)
		}
	}
	// A client that dials an IP address checks the IP address.
	cert, err := engine.TestCertificateFor("10.1.2.3")
	if err != nil {
		t.Fatal(err)
	}
	if _, verr := cert.Leaf.Verify(x509.VerifyOptions{DNSName: "10.1.2.3"}); verr == nil {
		t.Error("the default roots must reject an IP address that is not listed")
	}
}

func TestDefaultClientStillRejectsOtherCertificates(t *testing.T) {
	// httptest signs its certificate with its own CA, which the process
	// does not trust.
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	client := &http.Client{Transport: &http.Transport{}}
	resp, err := client.Get(srv.URL)
	if err == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		t.Fatal("a certificate that dokime did not sign must fail the check")
	}
}

func TestTrustTestCertificate_RestoresGODEBUG(t *testing.T) {
	if got := os.Getenv("GODEBUG"); got != "http2debug=0" {
		t.Errorf("GODEBUG = %q, want the value before the call", got)
	}
}

func TestTrustTestCertificate_SecondCall(t *testing.T) {
	// The same hosts in another form do nothing.
	if err := dokime.TrustTestCertificate("PAYMENTS.example.", "smtp.sendgrid.net"); err != nil {
		t.Errorf("a second call with the same hosts: %v", err)
	}
	// The binary already trusts a part of the hosts, a subdomain of a host,
	// and the loopback addresses.
	for _, hosts := range [][]string{
		{"smtp.sendgrid.net"}, {"api.payments.example"}, {"localhost", "127.0.0.5", "::1"}, {},
	} {
		if err := dokime.TrustTestCertificate(hosts...); err != nil {
			t.Errorf("a second call with the trusted hosts %q: %v", hosts, err)
		}
	}
	for _, host := range []string{"sendgrid.net", "10.1.2.3"} {
		if err := dokime.TrustTestCertificate(host); err == nil || !strings.Contains(err.Error(), "already trusts") {
			t.Errorf("a second call with the host %q: err = %v", host, err)
		}
	}
	if err := dokime.TrustTestCertificate("smtp.sendgrid.net", "api.stripe.com"); err == nil ||
		!strings.Contains(err.Error(), "already trusts") {
		t.Errorf("a second call with other hosts: err = %v", err)
	}
}

func TestDefaultClientTrustsAppWithTLSByIPAddress(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	httpenv.Run(t, handler, func(s *httpenv.Session) {
		// The URL of the app has a loopback IP address, so the client sends
		// no server name.
		host := strings.TrimPrefix(s.App.BaseURL(), "https://")
		if h, _, err := net.SplitHostPort(host); err != nil || net.ParseIP(h) == nil {
			t.Fatalf("BaseURL = %s, want an IP address", s.App.BaseURL())
		}
		// The client has no RootCAs, as the client of a library that builds
		// its own configuration.
		tr := &http.Transport{}
		defer tr.CloseIdleConnections()
		resp, err := (&http.Client{Transport: tr}).Get(s.App.BaseURL())
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent {
			t.Errorf("status = %d, want %d", resp.StatusCode, http.StatusNoContent)
		}
	}, httpenv.WithTLS())
}

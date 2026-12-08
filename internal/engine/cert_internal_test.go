package engine

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"net"
	"testing"
	"time"
)

func TestTestCertificateFor_VerifiesWithTestCertPool(t *testing.T) {
	for _, host := range []string{"smtp.sendgrid.net", "api.payments.example", "127.0.0.1", "::1"} {
		cert, err := TestCertificateFor(host)
		if err != nil {
			t.Fatal(err)
		}
		for _, now := range []time.Time{
			time.Now(),
			// The fake clock of a bubble starts at this time.
			time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC),
		} {
			_, verifyErr := cert.Leaf.Verify(x509.VerifyOptions{
				DNSName:     host,
				Roots:       TestCertPool(),
				CurrentTime: now,
				KeyUsages:   []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
			})
			if verifyErr != nil {
				t.Errorf("%s at %s: %v", host, now.Format(time.DateOnly), verifyErr)
			}
		}
	}
}

func TestTestCertificateFor_IsTheSameInEachRun(t *testing.T) {
	const host = "same.example"
	first, err := TestCertificateFor(host)
	if err != nil {
		t.Fatal(err)
	}
	// A new run of the process has an empty cache.
	testLeaves.Delete(host)
	second, err := TestCertificateFor(host)
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatal("the second call must create the certificate again")
	}
	if !bytes.Equal(first.Certificate[0], second.Certificate[0]) {
		t.Error("the certificate of a host must have the same bytes in each run")
	}
}

func TestTestCertificateFor_NormalizesHost(t *testing.T) {
	a, err := TestCertificateFor("Mail.Example.com.")
	if err != nil {
		t.Fatal(err)
	}
	b, err := TestCertificateFor("mail.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if a != b {
		t.Error("the host must match without case and without the final dot")
	}
}

// addrConn is a connection with a fixed local address.
type addrConn struct {
	net.Conn

	local net.Addr
}

func (c addrConn) LocalAddr() net.Addr { return c.local }

func verify(cert *tls.Certificate, roots *x509.CertPool, host string) error {
	_, err := cert.Leaf.Verify(x509.VerifyOptions{
		DNSName:   host,
		Roots:     roots,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	})
	return err
}

func TestGetTestCertificate_WithoutSNIUsesLocalIP(t *testing.T) {
	for _, ip := range []string{"10.1.2.3", "127.0.0.1", "::1"} {
		hello := &tls.ClientHelloInfo{Conn: addrConn{local: &net.TCPAddr{IP: net.ParseIP(ip), Port: 25}}}
		cert, err := GetTestCertificate(hello)
		if err != nil {
			t.Fatal(err)
		}
		if verr := verify(cert, TestCertPool(), ip); verr != nil {
			t.Errorf("%s: %v", ip, verr)
		}
	}
}

// hostAddr is an address with a host as its text, as the addresses of the
// in-process network.
type hostAddr string

func (a hostAddr) Network() string { return "tcp" }
func (a hostAddr) String() string  { return string(a) }

func TestGetTestCertificate_WithoutSNIUsesIPOfHostAddress(t *testing.T) {
	for addr, ip := range map[string]string{
		"10.1.2.3:587": "10.1.2.3",
		"10.1.2.3":     "10.1.2.3",
		"[::1]:587":    "::1",
	} {
		cert, err := GetTestCertificate(&tls.ClientHelloInfo{Conn: addrConn{local: hostAddr(addr)}})
		if err != nil {
			t.Fatal(err)
		}
		if verr := verify(cert, TestCertPool(), ip); verr != nil {
			t.Errorf("%s: %v", addr, verr)
		}
	}
}

func TestGetTestCertificate_HostAddressWithNameUsesLoopback(t *testing.T) {
	cert, err := GetTestCertificate(&tls.ClientHelloInfo{Conn: addrConn{local: hostAddr("smtp.example.com:587")}})
	if err != nil {
		t.Fatal(err)
	}
	if verr := verify(cert, TestCertPool(), "localhost"); verr != nil {
		t.Error(verr)
	}
}

func TestGetTestCertificate_WithoutAddressUsesLoopback(t *testing.T) {
	cert, err := GetTestCertificate(&tls.ClientHelloInfo{})
	if err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"127.0.0.1", "::1", "localhost"} {
		if verr := verify(cert, TestCertPool(), host); verr != nil {
			t.Errorf("%s: %v", host, verr)
		}
	}
}

func TestConstrainedTestCA(t *testing.T) {
	loopback := []*net.IPNet{
		{IP: net.IPv4(127, 0, 0, 0), Mask: net.CIDRMask(8, 32)},
		{IP: net.IPv6loopback, Mask: net.CIDRMask(128, 128)},
	}
	// TrustTestCertificate always allows localhost with the loopback ranges.
	ca, err := ConstrainedTestCA([]string{"sendgrid.net", "localhost"}, loopback)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)

	for _, tc := range []struct {
		host string
		ok   bool
	}{
		{"sendgrid.net", true},
		{"smtp.sendgrid.net", true}, // A name allows its subdomains.
		{"api.payments.example", false},
		{"notsendgrid.net", false},
		{"127.0.0.1", true},
		{"::1", true},
		{"10.1.2.3", false},
	} {
		cert, certErr := TestCertificateFor(tc.host)
		if certErr != nil {
			t.Fatal(certErr)
		}
		if verr := verify(cert, roots, tc.host); (verr == nil) != tc.ok {
			t.Errorf("%s: err = %v, want ok = %v", tc.host, verr, tc.ok)
		}
	}
	loop, err := loopbackCertificate()
	if err != nil {
		t.Fatal(err)
	}
	if verr := verify(loop, roots, "localhost"); verr != nil {
		t.Errorf("the loopback certificate: %v", verr)
	}
	// The test CA without constraints names example.com, so the constrained
	// variant rejects it as a server certificate.
	plain := TestCertificate()
	if verr := verify(&plain, roots, "127.0.0.1"); verr == nil {
		t.Error("the constrained CA must reject the certificate of testCA, which names example.com")
	}
}

func TestConstrainedTestCA_WithoutNamesPermitsNoDNSName(t *testing.T) {
	ca, err := ConstrainedTestCA(nil, []*net.IPNet{{IP: net.IPv4(127, 0, 0, 0), Mask: net.CIDRMask(8, 32)}})
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	cert, err := TestCertificateFor("smtp.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if verr := verify(cert, roots, "smtp.example.com"); verr == nil {
		t.Error("without names, the constrained CA must reject each DNS name")
	}
	if _, caErr := ConstrainedTestCA(nil, nil); caErr == nil {
		t.Error("without IP ranges, ConstrainedTestCA must fail")
	}
}

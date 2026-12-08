package engine

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"strings"
	"sync"
)

// TestCertificate returns the certificate of the TLS servers of dokime.
//
// The certificate has the same names as the test certificate of
// [net/http/httptest]. The key is an ECDSA P-256 key, because the handshake
// takes about 1 ms less than with the RSA key of httptest. The key is a
// constant, so dokime.WithDeterministicCrypto gives the same values in each run.
//
// The command that created the certificate, in the directory of
// crypto/tls in GOROOT:
//
//	go run generate_cert.go --ecdsa-curve P256 \
//		--host 127.0.0.1,::1,example.com,*.example.com --ca \
//		--start-date "Jan 1 00:00:00 1970" --duration=1000000h
func TestCertificate() tls.Certificate { return testCertificate() }

//nolint:gochecknoglobals // A parsed constant has no state of a test.
var testCertificate = sync.OnceValue(func() tls.Certificate {
	cert, err := tls.X509KeyPair(testCertPEM, []byte(strings.ReplaceAll(testKeyPEM, "TESTING KEY", "PRIVATE KEY")))
	if err != nil {
		panic("dokime: parse the test certificate: " + err.Error())
	}
	return cert
})

//nolint:gochecknoglobals // A constant certificate.
var testCertPEM = []byte(`-----BEGIN CERTIFICATE-----
MIIBvjCCAWOgAwIBAgIRAKMYf387lS8l9oYtQVhs9DMwCgYIKoZIzj0EAwIwEjEQ
MA4GA1UEChMHQWNtZSBDbzAgFw03MDAxMDEwMDAwMDBaGA8yMDg0MDEyOTE2MDAw
MFowEjEQMA4GA1UEChMHQWNtZSBDbzBZMBMGByqGSM49AgEGCCqGSM49AwEHA0IA
BKaTyLCnAxX2XK+Bx2XXQVLAEt4+JXR4mrJ9jI3KbEmnLEn00Vmk6s86QJF965VK
xd99HxyqiS+exh/W5YXl3hajgZcwgZQwDgYDVR0PAQH/BAQDAgKEMBMGA1UdJQQM
MAoGCCsGAQUFBwMBMA8GA1UdEwEB/wQFMAMBAf8wHQYDVR0OBBYEFHjT7EVmLAI8
ntFZv/fYbiuXizPuMD0GA1UdEQQ2MDSCC2V4YW1wbGUuY29tgg0qLmV4YW1wbGUu
Y29thwR/AAABhxAAAAAAAAAAAAAAAAAAAAABMAoGCCqGSM49BAMCA0kAMEYCIQCa
1SaTwb2Uhm0hPp6XXLFZcFDYrd2KNAetASNZQLJQJwIhANZ7A07+bnQSgb6AfXfy
rEBnLG6ZaY+OFk76Ojy/nyYU
-----END CERTIFICATE-----`)

// testKeyPEM is the key of testCertPEM. The PEM type says "TESTING KEY", as
// in net/http/httptest, so secret scanners do not report the key.
const testKeyPEM = `-----BEGIN TESTING KEY-----
MIGHAgEAMBMGByqGSM49AgEGCCqGSM49AwEHBG0wawIBAQQgZRk/e/ykfMFdBzmu
Eo5I5ogdUh9VpuJXuZZaM4kO8aChRANCAASmk8iwpwMV9lyvgcdl10FSwBLePiV0
eJqyfYyNymxJpyxJ9NFZpOrPOkCRfeuVSsXffR8cqokvnsYf1uWF5d4W
-----END TESTING KEY-----`

// testLeafKeyPEM is the key of each certificate of [TestCertificateFor]. All
// hosts share the key, so a new host needs no key generation and no
// randomness.
const testLeafKeyPEM = `-----BEGIN TESTING KEY-----
MIGHAgEAMBMGByqGSM49AgEGCCqGSM49AwEHBG0wawIBAQQgNnkiVb2svoSF1pYW
iJH955X8DkZHuwwXwczOG5qP6SmhRANCAASNw7qaIQYw+t2wSmGA3jDTKV9Qu3GW
mQ1hVoF7d4F3PjrFmiWIIlBzn2UwZBY9C847b9d9LvKzfjhuzy/CnVwl
-----END TESTING KEY-----`

// testCA returns the parsed form of [TestCertificate]. The certificate is a
// CA, so it signs the certificates of [TestCertificateFor].
//
//nolint:gochecknoglobals // A parsed constant has no state of a test.
var testCA = sync.OnceValue(func() *x509.Certificate {
	cert := testCertificate()
	if cert.Leaf != nil {
		return cert.Leaf
	}
	// A GODEBUG setting can turn off the Leaf of X509KeyPair.
	ca, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		panic("dokime: parse the test certificate: " + err.Error())
	}
	return ca
})

// TestCertPool returns a new pool with [testCA]. A client with this pool as
// its RootCAs accepts the certificates of the TLS servers of dokime.
func TestCertPool() *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AddCert(testCA())
	return pool
}

//nolint:gochecknoglobals // A parsed constant has no state of a test.
var testLeafKey = sync.OnceValue(func() *ecdsa.PrivateKey {
	block, _ := pem.Decode([]byte(strings.ReplaceAll(testLeafKeyPEM, "TESTING KEY", "PRIVATE KEY")))
	if block == nil {
		panic("dokime: decode the test leaf key")
	}
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		panic("dokime: parse the test leaf key: " + err.Error())
	}
	return key.(*ecdsa.PrivateKey) //nolint:errcheck // The constant is an ECDSA key.
})

// testLeaves caches the certificate of each host for the process.
//
//nolint:gochecknoglobals // A cache of values that depend only on the host.
var testLeaves sync.Map

// loopbackKey is the cache key of the certificate for the loopback addresses.
// A host name cannot contain the NUL byte, so the key never names a host.
const loopbackKey = "\x00loopback"

// TestCertificateFor returns a certificate for the host that [testCA]
// signed. The host is a DNS name or an IP address. The certificate is the
// same in each run. It has a constant key, a serial number from the host, and
// a deterministic signature, so the call reads no randomness. The certificate
// has the validity of testCA, so it also holds for the fake clock of a bubble.
func TestCertificateFor(host string) (*tls.Certificate, error) {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if ip := net.ParseIP(host); ip != nil {
		return issueTestCertificate(host, nil, []net.IP{ip})
	}
	return issueTestCertificate(host, []string{host}, nil)
}

// loopbackCertificate returns the certificate for "localhost" and the
// loopback addresses.
func loopbackCertificate() (*tls.Certificate, error) {
	return issueTestCertificate(loopbackKey, []string{"localhost"},
		[]net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback})
}

func issueTestCertificate(key string, dnsNames []string, ips []net.IP) (*tls.Certificate, error) {
	if v, ok := testLeaves.Load(key); ok {
		return v.(*tls.Certificate), nil //nolint:errcheck // The map holds only certificates.
	}
	ca, leafKey := testCA(), testLeafKey()
	sum := sha256.Sum256([]byte(key))
	tmpl := &x509.Certificate{
		SerialNumber: new(big.Int).SetBytes(sum[:16]),
		Subject:      pkix.Name{Organization: []string{"dokime test"}},
		NotBefore:    ca.NotBefore,
		NotAfter:     ca.NotAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     dnsNames,
		IPAddresses:  ips,
	}
	der, err := signWithTestCA(tmpl, ca, &leafKey.PublicKey)
	if err != nil {
		return nil, fmt.Errorf("dokime: create the test certificate for %q: %w", key, err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, fmt.Errorf("dokime: parse the test certificate for %q: %w", key, err)
	}
	cert := &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: leafKey, Leaf: leaf}
	v, _ := testLeaves.LoadOrStore(key, cert)
	return v.(*tls.Certificate), nil //nolint:errcheck // The map holds only certificates.
}

// signWithTestCA creates the certificate of tmpl for the public key pub,
// signed with the key of [testCA]. A nil reader gives a deterministic ECDSA
// signature (RFC 6979), so the call reads no randomness.
func signWithTestCA(tmpl, parent *x509.Certificate, pub any) ([]byte, error) {
	caKey, ok := testCertificate().PrivateKey.(crypto.Signer)
	if !ok {
		return nil, errors.New("dokime: the key of the test CA cannot sign")
	}
	return x509.CreateCertificate(nil, tmpl, parent, pub, caKey)
}

// GetTestCertificate selects the certificate of a TLS server of dokime: the
// certificate of [TestCertificateFor] for the name that the client asks for
// with SNI. A client that dials an IP address sends no name. If the server
// end of the connection has an IP address, the client gets a certificate for
// that IP address. If not, the client gets the certificate for the loopback
// addresses.
func GetTestCertificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	if hello.ServerName != "" {
		return TestCertificateFor(hello.ServerName)
	}
	if hello.Conn != nil {
		if ip := addrIP(hello.Conn.LocalAddr()); ip != nil {
			return TestCertificateFor(ip.String())
		}
	}
	return loopbackCertificate()
}

// addrIP returns the IP address of a. If a has no IP address, addrIP returns
// nil. An address of the in-process network is not a [net.TCPAddr]. Its text
// is the host of the endpoint, with or without a port.
func addrIP(a net.Addr) net.IP {
	if a == nil {
		return nil
	}
	if tcp, ok := a.(*net.TCPAddr); ok {
		return tcp.IP
	}
	host := a.String()
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return net.ParseIP(host)
}

// ConstrainedTestCA returns a variant of [testCA] that can sign only
// certificates for the allowed names and IP ranges. A name also allows its
// subdomains. The variant has the subject and the key of testCA. So a client
// that trusts the variant accepts each certificate of testCA within the
// constraints, and no other certificate. Without names, the variant allows no
// DNS name. It allows no URI and no email address.
func ConstrainedTestCA(dnsNames []string, ipRanges []*net.IPNet) (*x509.Certificate, error) {
	// An empty list puts no constraint on IP addresses.
	if len(ipRanges) == 0 {
		return nil, errors.New("dokime: ConstrainedTestCA needs at least 1 IP range")
	}
	ca := testCA()
	if len(dnsNames) == 0 {
		// An empty list puts no constraint on DNS names. A name in the
		// reserved domain "invalid" matches no real host.
		dnsNames = []string{noHostDomain}
	}
	// The serial number differs from the serial number of testCA, because
	// the certificate differs.
	h := sha256.New()
	h.Write([]byte("constrained"))
	for _, n := range dnsNames {
		h.Write([]byte("\x00" + n))
	}
	for _, r := range ipRanges {
		h.Write([]byte("\x00" + r.String()))
	}
	tmpl := &x509.Certificate{
		SerialNumber:                new(big.Int).SetBytes(h.Sum(nil)[:16]),
		RawSubject:                  ca.RawSubject,
		SubjectKeyId:                ca.SubjectKeyId,
		NotBefore:                   ca.NotBefore,
		NotAfter:                    ca.NotAfter,
		KeyUsage:                    ca.KeyUsage,
		ExtKeyUsage:                 ca.ExtKeyUsage,
		BasicConstraintsValid:       true,
		IsCA:                        true,
		PermittedDNSDomainsCritical: true,
		PermittedDNSDomains:         dnsNames,
		PermittedIPRanges:           ipRanges,
		PermittedURIDomains:         []string{noHostDomain},
		PermittedEmailAddresses:     []string{noHostDomain},
	}
	der, err := signWithTestCA(tmpl, tmpl, ca.PublicKey)
	if err != nil {
		return nil, fmt.Errorf("dokime: create the constrained test CA: %w", err)
	}
	return x509.ParseCertificate(der)
}

// noHostDomain is a domain that names no host: RFC 2606 reserves "invalid".
const noHostDomain = "dokime.invalid"

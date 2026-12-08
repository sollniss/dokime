// This file contains [TrustTestCertificate]. The function adds the test
// certificate to the default roots of the test binary, for the fake hosts.

package dokime

import (
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sollniss/dokime/internal/engine"
)

// TrustTestCertificate adds the test certificate of dokime to the default
// roots of the test binary, for the hosts. Each TLS client of the binary then
// accepts the TLS servers of dokime for these hosts, also a client that builds
// its own [tls.Config]. Use the function for a client that takes no TLS
// configuration from the test. Call it in TestMain, before the first TLS
// connection:
//
//	func TestMain(m *testing.M) {
//		if err := dokime.TrustTestCertificate("smtp.sendgrid.net"); err != nil {
//			log.Fatal(err)
//		}
//		os.Exit(m.Run())
//	}
//
// A host is a DNS name or an IP address. A name also covers its subdomains.
// The trust always covers "localhost" and the loopback addresses. For every
// other host, the clients accept only the certificates of their usual roots.
// So a test that connects to a real service keeps the protection of TLS.
//
// The trust has an effect only in the test binary. In a binary that "go test"
// did not build, TrustTestCertificate changes nothing and returns an error. A
// later call for hosts that the binary already trusts does nothing. A later
// call with another host returns an error, so give all hosts in the first
// call.
//
// On Linux and the other Unix systems, the clients also trust the system
// roots. On macOS and Windows, the clients trust only the test certificate.
func TrustTestCertificate(hosts ...string) error {
	return trustTestCertificate(testing.Testing(), hosts)
}

//nolint:gochecknoglobals // The trust is a setting of the process.
var (
	trustMu sync.Mutex
	// trusted holds the names and the ranges of the first successful call,
	// or nil before it.
	trusted *trustSet
)

// trustSet holds the DNS names and the IP ranges that the default roots
// accept the test certificate for.
type trustSet struct {
	names  []string
	ranges []*net.IPNet
}

// covers reports whether the set allows each of the names and the ranges. A
// name of the set also allows its subdomains.
func (s *trustSet) covers(names []string, ranges []*net.IPNet) bool {
	for _, n := range names {
		if !slices.ContainsFunc(s.names, func(t string) bool { return n == t || strings.HasSuffix(n, "."+t) }) {
			return false
		}
	}
	for _, r := range ranges {
		bits, _ := r.Mask.Size()
		if !slices.ContainsFunc(s.ranges, func(t *net.IPNet) bool {
			tBits, _ := t.Mask.Size()
			return tBits <= bits && t.Contains(r.IP)
		}) {
			return false
		}
	}
	return true
}

// hosts returns the names and the ranges of the set for a message.
func (s *trustSet) hosts() []string {
	return slices.Concat(s.names, rangeStrings(s.ranges))
}

func trustTestCertificate(isTest bool, hosts []string) error {
	if !isTest {
		return errors.New("dokime: TrustTestCertificate works only in a test binary that \"go test\" built")
	}
	names, ranges, err := trustConstraints(hosts)
	if err != nil {
		return err
	}

	trustMu.Lock()
	defer trustMu.Unlock()
	if trusted != nil {
		if trusted.covers(names, ranges) {
			return nil
		}
		return fmt.Errorf("dokime: TrustTestCertificate: the test binary already trusts the hosts %q, "+
			"and crypto/x509 sets its roots only once; give all hosts in the first call", trusted.hosts())
	}
	ca, err := engine.ConstrainedTestCA(names, ranges)
	if err != nil {
		return err
	}
	if err = setFallbackRoots(ca); err != nil {
		return err
	}
	trusted = &trustSet{names: names, ranges: ranges}
	return nil
}

// trustConstraints returns the allowed DNS names and IP ranges for the hosts:
//
//   - the names and the addresses of the hosts
//   - "localhost"
//   - the loopback ranges
//
// Each result has its values in order, and each value only once.
func trustConstraints(hosts []string) ([]string, []*net.IPNet, error) {
	names := []string{"localhost"}
	ranges := []*net.IPNet{
		{IP: net.IPv4(127, 0, 0, 0).To4(), Mask: net.CIDRMask(8, 32)},
		{IP: net.IPv6loopback, Mask: net.CIDRMask(128, 128)},
	}
	for _, h := range hosts {
		host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(h), "."))
		switch {
		case host == "":
			return nil, nil, errors.New("dokime: TrustTestCertificate: a host must not be empty")
		case strings.Contains(host, "*"):
			return nil, nil, fmt.Errorf("dokime: TrustTestCertificate: %q has a wildcard; "+
				"give the name, which also covers its subdomains", h)
		}
		if ip := net.ParseIP(host); ip != nil {
			bits := 128
			if v4 := ip.To4(); v4 != nil {
				ip, bits = v4, 32
			}
			ranges = append(ranges, &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)})
			continue
		}
		if strings.ContainsAny(host, ":/ ") {
			return nil, nil, fmt.Errorf("dokime: TrustTestCertificate: %q is not a host name; "+
				"give the host without a port or a scheme", h)
		}
		names = append(names, host)
	}
	slices.Sort(names)
	names = slices.Compact(names)
	slices.SortFunc(ranges, func(a, b *net.IPNet) int { return strings.Compare(a.String(), b.String()) })
	ranges = slices.CompactFunc(ranges, func(a, b *net.IPNet) bool { return a.String() == b.String() })
	return names, ranges, nil
}

func rangeStrings(ranges []*net.IPNet) []string {
	out := make([]string, len(ranges))
	for i, r := range ranges {
		out[i] = r.String()
	}
	return out
}

// setFallbackRoots sets the default roots of the process to the system roots
// and the CA.
func setFallbackRoots(ca *x509.Certificate) (err error) {
	pool := x509.NewCertPool()
	// On macOS and Windows, the platform checks the certificates of the
	// system pool. Go then ignores the certificates that a test adds to the
	// system pool.
	if runtime.GOOS != "darwin" && runtime.GOOS != "ios" && runtime.GOOS != "windows" {
		if sys, sysErr := x509.SystemCertPool(); sysErr == nil {
			pool = sys
		}
	}
	pool.AddCert(ca)

	// Without the GODEBUG setting that [x509.SetFallbackRoots] documents, the
	// fallback roots replace only a missing system pool. SetFallbackRoots
	// reads the setting only once. So the function restores the previous value
	// after the call. Child processes then do not get the setting.
	prev, had := os.LookupEnv("GODEBUG")
	if err = os.Setenv("GODEBUG", withGODEBUG(prev, "x509usefallbackroots=1")); err != nil {
		return fmt.Errorf("dokime: TrustTestCertificate: %w", err)
	}
	defer func() {
		if had {
			_ = os.Setenv("GODEBUG", prev)
		} else {
			_ = os.Unsetenv("GODEBUG")
		}
	}()
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("dokime: TrustTestCertificate: %v; another package set the fallback roots "+
				"of crypto/x509 before, for example golang.org/x/crypto/x509roots/fallback", r)
		}
	}()
	x509.SetFallbackRoots(pool)
	return nil
}

// withGODEBUG appends the setting to the GODEBUG value. A later setting of
// GODEBUG wins over an earlier one.
func withGODEBUG(value, setting string) string {
	if strings.TrimSpace(value) == "" {
		return setting
	}
	return value + "," + setting
}

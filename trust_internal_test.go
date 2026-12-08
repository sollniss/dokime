package dokime

import (
	"strings"
	"testing"
)

func TestTrustTestCertificate_RefusesOutsideTestBinary(t *testing.T) {
	// The check runs before any change to the process.
	err := trustTestCertificate(false, []string{"smtp.example.com"})
	if err == nil || !strings.Contains(err.Error(), `"go test"`) {
		t.Fatalf("err = %v, want the refusal outside a test binary", err)
	}
	if trusted != nil {
		t.Error("the refusal must not change the trust")
	}
}

func TestTrustConstraints(t *testing.T) {
	names, ranges, err := trustConstraints([]string{"SMTP.Sendgrid.net.", "10.0.0.5", "smtp.sendgrid.net", "::2"})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(names, ","), "localhost,smtp.sendgrid.net"; got != want {
		t.Errorf("names = %s, want %s", got, want)
	}
	if got, want := strings.Join(rangeStrings(ranges), ","), "10.0.0.5/32,127.0.0.0/8,::1/128,::2/128"; got != want {
		t.Errorf("ranges = %s, want %s", got, want)
	}
}

func TestTrustConstraints_RejectsBadHosts(t *testing.T) {
	for _, h := range []string{"", "*.example.com", "smtp.example.com:587", "https://example.com"} {
		if _, _, err := trustConstraints([]string{h}); err == nil {
			t.Errorf("%q: want an error", h)
		}
	}
}

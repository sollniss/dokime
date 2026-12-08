// lifecycle_test.go shows helpers with BeforeEach and AfterEach methods. It
// also shows typed request hooks, typed sessions in fake upstreams, and egress
// rules that wrap a fake.

package examples_test

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
)

const chargesURL = "https://api.payments.example/v1/charges"

// #region session_helpers
// checkoutSession is the session of a checkout application that sends charges
// to a payments upstream.
type checkoutSession struct {
	dokime.SessionBase[*checkoutSession]
	httpenv.CallsAs[*httpenv.DefaultResponse]

	App      httpenv.App
	Tenant   tenant
	Payments payments
}

// tenant gives every test its own tenant. A typed request hook sends the tenant
// with every request. The fake of the payments upstream checks that the
// application forwarded the tenant.
type tenant struct {
	dokime.Self[*checkoutSession]

	ID string
}

// BeforeEach selects the tenant with the seeded random generator of the
// session, so the tenant is the same on every run.
func (tn *tenant) BeforeEach() {
	tn.ID = fmt.Sprintf("tenant-%d", tn.Owner.Rand().IntRange(1000, 9999))
}

// #endregion

// #region helper_hooks
// payments sets egress rules for the payments upstream. When the test ends,
// payments checks that the application got every failure that the test set.
type payments struct {
	dokime.Self[*checkoutSession]

	failures int
}

// FailNext fails the next n charges at the transport level. Later charges reach
// the fake.
func (p *payments) FailNext(n int) {
	p.failures += n
	p.Owner.Egress().On("POST " + chargesURL).Times(n).ReturnError(io.ErrUnexpectedEOF)
}

// AfterEach checks that the application sent more charges than the number of
// failures that the test set. Without this check, a test with too few charges
// passes but does not test the retry path.
func (p *payments) AfterEach() {
	attempts := p.Owner.Upstream[string]("payments").Calls("POST /v1/charges").Len()
	if p.failures > 0 && attempts <= p.failures {
		p.Owner.T().Errorf(
			"payments: %d failure(s) programmed, but only %d charge(s) attempted: the retry path was not exercised",
			p.failures, attempts,
		)
	}
}

// #endregion

// #region egress_wrap
// Decline lets the charges reach the fake, which still checks them. Then
// Decline changes the response of the fake to 402 Payment Required.
func (p *payments) Decline() {
	p.Owner.Egress().On("POST " + chargesURL).Wrap(
		func(r *http.Request, next httpenv.RoundTripFunc) (*http.Response, error) {
			resp, err := next(r)
			if err != nil {
				return nil, err
			}
			resp.StatusCode, resp.Status = http.StatusPaymentRequired, "402 Payment Required"
			return resp, nil
		},
	)
}

// #endregion

// newRetryingCheckoutHandler returns a checkout application that forwards the
// tenant of the caller to the payments upstream. If a charge fails at the
// transport level, the application sends the charge again, up to 3 times.
func newRetryingCheckoutHandler(client *http.Client) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /checkout", func(w http.ResponseWriter, r *http.Request) {
		for range 3 {
			req, err := http.NewRequestWithContext(
				r.Context(), http.MethodPost, chargesURL, strings.NewReader(`{"amount":100}`),
			)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			req.Header.Set("X-Tenant", r.Header.Get("X-Tenant"))
			resp, err := client.Do(req)
			if err != nil {
				continue
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			w.WriteHeader(http.StatusAccepted)
			return
		}
		http.Error(w, "payments unreachable", http.StatusBadGateway)
	})
	return mux
}

// #region session_from_context_as
// newTenantCheckingPaymentsStub returns the fake of the payments upstream. The
// fake finds the test or sub-test that caused the charge. If the application
// did not forward the tenant of that test, the fake fails exactly that test.
func newTenantCheckingPaymentsStub() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s, ok := dokime.SessionFromContextAs[*checkoutSession](r.Context())
		if !ok {
			http.Error(w, "charge carries no test session", http.StatusInternalServerError)
			return
		}
		if got := r.Header.Get("X-Tenant"); got != s.Tenant.ID {
			s.T().Errorf("payments: charge for tenant %q, want %q", got, s.Tenant.ID)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"ch_1"}`)
	})
}

// #endregion

func newCheckoutEnv(t *testing.T) *dokime.EnvironmentOf[*checkoutSession] {
	t.Helper()
	env, err := dokime.NewCustomEnvironment(
		func(_ *testing.T, s *dokime.FactoryContext) *checkoutSession {
			return &checkoutSession{App: httpenv.NewApp(s, newRetryingCheckoutHandler(httpenv.EgressClientFor(s)))}
		},
		httpenv.WithUpstream("api.payments.example", newTenantCheckingPaymentsStub(),
			dokime.WithName("payments")),
		// #region typed_before_request
		// Every request contains the tenant of the session that sends it.
		httpenv.WithBeforeRequest(func(s *checkoutSession, r *http.Request) {
			r.Header.Set("X-Tenant", s.Tenant.ID)
		}),
		// #endregion
	)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestLifecycle_TenantReachesUpstream(t *testing.T) {
	newCheckoutEnv(t).Run(t, func(s *checkoutSession) {
		if !strings.HasPrefix(s.Tenant.ID, "tenant-") {
			t.Fatalf("BeforeEach must pick a tenant, got %q", s.Tenant.ID)
		}
		s.App.POST("/checkout").Expect().Status(http.StatusAccepted)

		s.Run("sub-tests keep the tenant", func(_ *testing.T, s *checkoutSession) {
			s.App.POST("/checkout").Expect().Status(http.StatusAccepted)
		})
	})
}

func TestLifecycle_RetriesTransientFailures(t *testing.T) {
	newCheckoutEnv(t).Run(t, func(s *checkoutSession) {
		s.Payments.FailNext(2)

		s.App.POST("/checkout").Expect().Status(http.StatusAccepted)
		s.HTTPUpstream("payments").Calls("POST /v1/charges").Count(3)
	})
}

func TestLifecycle_DeclinePassesThroughFake(t *testing.T) {
	newCheckoutEnv(t).Run(t, func(s *checkoutSession) {
		s.Payments.Decline()

		s.App.POST("/checkout").Expect().Status(http.StatusBadGateway)
		s.HTTPUpstream("payments").Calls("POST /v1/charges").
			Count(1).
			Last().Status(http.StatusPaymentRequired)
	})
}

func TestLifecycle_UnusedFailureFailsTest(t *testing.T) {
	env := newCheckoutEnv(t)
	if !dokimetest.Failed(func(t *testing.T) {
		env.Run(t, func(s *checkoutSession) {
			s.Payments.FailNext(2) // The test sends no checkout request.
		})
	}) {
		t.Fatal("payments.AfterEach must fail a test whose programmed failures were never hit")
	}
}

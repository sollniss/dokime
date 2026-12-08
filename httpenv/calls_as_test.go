package httpenv_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
)

// callsSession is a custom session whose recorded calls have the response
// type *tResp.
type callsSession struct {
	dokime.SessionBase[*callsSession]
	httpenv.CallsAs[*tResp]

	App httpenv.AppOf[*httpenv.DefaultRequest[*tResp], *tResp]
}

func newCallsEnv(t *testing.T) *dokime.EnvironmentOf[*callsSession] {
	t.Helper()
	env, err := dokime.NewCustomEnvironment(
		func(_ *testing.T, s *dokime.FactoryContext) *callsSession {
			handler := newCallerApp(httpenv.EgressClientFor(s)).handler()
			return &callsSession{
				App: httpenv.NewAppOf[*httpenv.DefaultRequest[*tResp], *tResp](s, handler),
			}
		},
		httpenv.WithUpstream("api.payments.example", chargesStub(), dokime.WithName("payments")),
	)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestCallsAs_CallsHaveSessionResponseType(t *testing.T) {
	// BodyEq is a method of tResp. A line with BodyEq compiles only if the
	// call has the response type of the session.
	t.Run("custom session", func(t *testing.T) {
		newCallsEnv(t).Run(t, func(s *callsSession) {
			s.App.POST("/charge").Expect().Status(http.StatusOK)

			body := string(s.HTTPUpstream("payments").Calls("POST /v1/charges").Last().Body())
			if !strings.Contains(body, `"id":"ch_1"`) {
				t.Fatalf("unexpected body %q", body)
			}

			s.HTTPUpstream("payments").Calls("POST /v1/charges").
				Count(1).
				Last().
				Status(http.StatusOK).
				BodyEq(body)

			s.Egress().Calls("POST /v1/charges").
				Count(1).
				At(0).
				BodyEq(body)

			s.Invoke("charge", func(ctx context.Context) error {
				req, err := http.NewRequestWithContext(ctx, http.MethodPost,
					"https://api.payments.example/v1/charges", strings.NewReader(`{}`))
				if err != nil {
					return err
				}
				resp, err := s.EgressClient().Do(req)
				if err != nil {
					return err
				}
				return resp.Body.Close()
			}).
				OK().
				Calls("POST /v1/charges").
				Count(1).
				Last().
				Status(http.StatusOK)
		})
	})

	t.Run("ResponseSession", func(t *testing.T) {
		// ResponseSession embeds CallsAs, so the calls have the response type
		// of the app.
		env, err := httpenv.NewWithResponse[*tResp](
			func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
				return newCallerApp(httpenv.EgressClientFor(s)).handler()
			},
			httpenv.WithUpstream("api.payments.example", chargesStub(), dokime.WithName("payments")),
		)
		if err != nil {
			t.Fatal(err)
		}
		env.Run(t, func(s *httpenv.ResponseSession[*tResp]) {
			s.App.POST("/charge").Expect().Status(http.StatusOK)

			body := string(s.HTTPUpstream("payments").Calls("POST /v1/charges").Last().Body())
			s.HTTPUpstream("payments").Calls("POST /v1/charges").Count(1).Last().BodyEq(body)
			s.Egress().Calls("POST /v1/charges").Count(1).At(0).BodyEq(body)
		})
	})
}

func TestCallsAs_BindsToSubTestAndWorker(t *testing.T) {
	newCallsEnv(t).Run(t, func(s *callsSession) {
		s.Run("child", func(_ *testing.T, s *callsSession) {
			s.App.POST("/charge").Expect().Status(http.StatusOK)
			s.HTTPUpstream("payments").Calls("POST /v1/charges").Count(1).Last().Status(http.StatusOK)
		})
		lens := s.Concurrent(3, func(_ dokime.TestingT, s *callsSession, _ int) int {
			return s.HTTPUpstream("payments").Calls("GET /none").Len()
		})
		if !slices.Equal(lens, []int{0, 0, 0}) {
			t.Errorf("workers saw %v calls, want none", lens)
		}
	})
}

func TestCallsAs_ExtensionFailureStopsLaterAssertions(t *testing.T) {
	env := newCallsEnv(t)
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		env.Run(t, func(s *callsSession) {
			s.App.POST("/charge").Expect().Status(http.StatusOK)
			s.HTTPUpstream("payments").Calls("POST /v1/charges").
				Last().
				BodyEq("wrong").
				Status(http.StatusTeapot)
		})
	})
	if !failed {
		t.Fatal("BodyEq must fail the test")
	}
	if n := strings.Count(out, "expected"); n != 1 {
		t.Errorf("want exactly 1 failure, got %d:\n%s", n, out)
	}
}

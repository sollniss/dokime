// egress_test.go holds the examples of the guide for outbound requests to
// upstreams.

package examples_test

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/x/jsonq"
)

// newPaymentsCallerHandler returns a handler that sends a request to the
// payments upstream for each "POST /checkout" request.
func newPaymentsCallerHandler(client *http.Client) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /checkout", func(w http.ResponseWriter, r *http.Request) {
		req, err := http.NewRequestWithContext(
			r.Context(), http.MethodPost,
			"https://api.payments.example/v1/charges",
			strings.NewReader(`{"amount":100}`),
		)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		req.Header.Set("Idempotency-Key", "order-1")
		resp, err := client.Do(req)
		if err != nil {
			http.Error(w, "payments unreachable", http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		var charge struct {
			ID string `json:"id"`
		}
		if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&charge) != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	})
	return mux
}

func newPaymentsStub() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/charges", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"id": "ch_1"})
	})
	return mux
}

func newPaymentsEnv(t *testing.T) *httpenv.Environment {
	t.Helper()
	env, err := httpenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			return newPaymentsCallerHandler(httpenv.EgressClientFor(s))
		},
		httpenv.WithUpstream("api.payments.example", newPaymentsStub(),
			dokime.WithName("payments")),
	)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestHTTPUpstream_RecordsCalls(t *testing.T) {
	// #region egress
	env, err := httpenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			// Give the application the HTTP client of dokime. This client
			// intercepts outbound requests.
			return newPaymentsCallerHandler(httpenv.EgressClientFor(s))
		},
		httpenv.WithUpstream("api.payments.example", newPaymentsStub(),
			dokime.WithName("payments")),
	)
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		s.App.POST("/checkout").Expect().Status(http.StatusAccepted)

		s.HTTPUpstream("payments").Calls("POST /v1/charges").
			Count(1).
			Last().Status(http.StatusOK)
	})
	// #endregion
}

func TestHTTPUpstream_ExposesSentRequest(t *testing.T) {
	newPaymentsEnv(t).Run(t, func(s *httpenv.Session) {
		s.App.POST("/checkout").Expect().Status(http.StatusAccepted)

		// #region egress_assertions
		up := s.HTTPUpstream("payments")
		up.Calls("POST /v1/charges").Count(1)
		up.Calls("DELETE /v1/charges/*").None()

		call := up.Calls("POST /v1/charges").Last() // The Last method returns a *DefaultResponse.
		call.Status(http.StatusOK)
		// Sent returns the request that the application sent.
		sent := call.Sent().Header("Idempotency-Key", "order-1")
		if sent.String() != `{"amount":100}` {
			t.Errorf("sent body = %q", sent.Body())
		}
		// #endregion
	})
}

func TestSentAs_ChecksRequestBodyWithMixin(t *testing.T) {
	newPaymentsEnv(t).Run(t, func(s *httpenv.Session) {
		s.App.POST("/checkout").Expect().Status(http.StatusAccepted)

		// #region egress_sent_as
		// The type of the sent request has the JSON assertions of jsonq.
		type ChargeRequest struct {
			httpenv.SentRequestBase[*ChargeRequest]
			jsonq.JSONExt[*ChargeRequest]
		}

		call := s.HTTPUpstream("payments").Calls("POST /v1/charges").Last()
		httpenv.SentAs[*ChargeRequest](call).
			Header("Idempotency-Key", "order-1").
			JSON("amount").Int(100)
		// #endregion
	})
}

func TestSpan_ScopesCallsToRequest(t *testing.T) {
	newPaymentsEnv(t).Run(t, func(s *httpenv.Session) {
		// #region span_request
		first := s.App.POST("/checkout").Expect().Status(http.StatusAccepted)
		second := s.App.POST("/checkout").Expect().Status(http.StatusAccepted)

		// Each request caused 1 charge. The session saw 2.
		first.Calls("POST /v1/charges").Count(1)
		second.Calls("POST /v1/charges").Count(1)
		s.HTTPUpstream("payments").Calls("POST /v1/charges").Count(2)
		// #endregion
	})
}

func TestEgressOn_RespondsForPattern(t *testing.T) {
	newPaymentsEnv(t).Run(t, func(s *httpenv.Session) {
		// #region egress_rule
		s.Egress().On("POST https://api.payments.example/v1/charges").
			Respond(http.StatusTooManyRequests, `{"error":"rate_limited"}`)

		s.App.POST("/checkout").Expect().Status(http.StatusBadGateway)
		// #endregion
	})
}

func TestEgressOn_ReturnsTransportError(t *testing.T) {
	newPaymentsEnv(t).Run(t, func(s *httpenv.Session) {
		// #region egress_failure
		s.Egress().On("POST https://api.payments.example/v1/charges").
			ReturnError(io.ErrUnexpectedEOF)

		s.App.POST("/checkout").Expect().Status(http.StatusBadGateway)
		// #endregion
	})
}

func TestCallsAs_TypesRecordedCalls(t *testing.T) {
	// #region egress_calls_as
	// SentReq is the type of the sent requests, with the JSON assertions of jsonq.
	type SentReq struct {
		httpenv.SentRequestBase[*SentReq]
		jsonq.JSONExt[*SentReq]
	}
	type MyResp struct {
		httpenv.ResponseBase[*MyResp]
		// With SentRequestsAs, the Sent method returns *SentReq.
		httpenv.SentRequestsAs[*MyResp, *SentReq]

		jsonq.JSONExt[*MyResp]
	}
	// The recorded calls of this session have the type *MyResp.
	type Session = httpenv.ResponseSession[*MyResp]

	env, err := httpenv.NewWithResponse[*MyResp](
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			return newPaymentsCallerHandler(httpenv.EgressClientFor(s))
		},
		httpenv.WithUpstream("api.payments.example", newPaymentsStub(),
			dokime.WithName("payments")),
	)
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *Session) {
		s.App.POST("/checkout").Expect().Status(http.StatusAccepted)

		s.HTTPUpstream("payments").Calls("POST /v1/charges").
			Count(1).
			Last().
			Status(http.StatusOK).
			JSON("id").String("ch_1"). // The response of the fake.
			Sent().
			JSON("amount").Int(100) // The request of the application.
	})
	// #endregion
}

func TestEgress_AwaitWaitsForBackgroundCall(t *testing.T) {
	env, err := httpenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			client := httpenv.EgressClientFor(s)
			// The handler answers first and charges in the background.
			return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusAccepted)
				go func() {
					req, _ := http.NewRequestWithContext(s.Context(), http.MethodPost,
						"https://api.payments.example/v1/charges", strings.NewReader(`{"amount":100}`))
					if resp, err := client.Do(req); err == nil {
						_ = resp.Body.Close()
					}
				}()
			})
		},
		httpenv.WithUpstream("api.payments.example", newPaymentsStub(),
			dokime.WithName("payments")),
	)
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *httpenv.Session) {
		// #region egress_await
		s.App.POST("/checkout").Expect().Status(http.StatusAccepted)

		// Await waits for the call and returns it, as Last does.
		s.HTTPUpstream("payments").Await("POST /v1/charges").Status(http.StatusOK)
		// #endregion
	})
}

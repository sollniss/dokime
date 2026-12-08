// inbound_test.go holds the examples for invocations: work that no request
// starts, for example a message from a queue or a job of a scheduler.

package examples_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
)

// orders is the application of the invocation examples. OnOrderCreated is the
// consumer of "orders.created" messages: it keeps the order and sends a
// charge to the payments upstream.
type orders struct {
	client *http.Client
	mu     sync.Mutex
	ids    map[string]bool
}

func newOrders(client *http.Client) *orders {
	return &orders{client: client, ids: map[string]bool{}}
}

func (o *orders) OnOrderCreated(ctx context.Context, payload []byte) error {
	var msg struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(payload, &msg); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(
		ctx, http.MethodPost, "https://pay.example/v1/charges", strings.NewReader(`{}`),
	)
	if err != nil {
		return err
	}
	resp, err := o.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	o.mu.Lock()
	o.ids[msg.ID] = true
	o.mu.Unlock()
	return nil
}

func (o *orders) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /orders/{id}", func(w http.ResponseWriter, r *http.Request) {
		o.mu.Lock()
		known := o.ids[r.PathValue("id")]
		o.mu.Unlock()
		if !known {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	return mux
}

// OrderSession holds the application next to its HTTP app, so a test can
// call the methods of the application.
// #region invoke_session
type OrderSession struct {
	dokime.SessionBase[*OrderSession]
	// CallsAs gives the session Egress, HTTPUpstream,
	// and EgressClient.
	httpenv.CallsAs[*httpenv.DefaultResponse]

	App    httpenv.App
	Orders *orders // The application. Its methods are the consumers.
}

// #endregion

func newOrderEnvironment(t *testing.T) *dokime.EnvironmentOf[*OrderSession] {
	t.Helper()
	// #region invoke_env
	env, err := dokime.NewCustomEnvironment(
		func(_ *testing.T, s *dokime.FactoryContext) *OrderSession {
			app := newOrders(httpenv.EgressClientFor(s))
			return &OrderSession{
				App:    httpenv.NewApp(s, app.Handler()),
				Orders: app,
			}
		},
		httpenv.WithUpstream("pay.example", newPaymentsStub(),
			dokime.WithName("payments")),
	)
	// #endregion
	if err != nil {
		t.Fatal(err)
	}
	return env
}

// report replaces a job of the application in the example of the guide.
type report struct{}

func (report) Run(context.Context) error { return nil }

func TestInvoke_RunsJob(t *testing.T) {
	httpenv.Run(t, http.NewServeMux(), func(s *httpenv.Session) {
		var job report
		// #region invoke_job
		inv := s.Invoke("report", job.Run)
		inv.OK()
		inv.Calls("POST /v1/charges").None()
		// #endregion
	})
}

func TestInvoke_ScopesConsumerCalls(t *testing.T) {
	env := newOrderEnvironment(t)
	env.Run(t, func(s *OrderSession) {
		// #region invoke
		msg := []byte(`{"id":"42"}`)
		inv := s.Invoke("orders.created", func(ctx context.Context) error {
			return s.Orders.OnOrderCreated(ctx, msg)
		}, dokime.WithPayload(msg))
		inv.OK()

		// The invocation caused 1 call to the payments upstream.
		httpenv.SpanCalls(inv, "POST /v1/charges").Count(1)
		// The application kept the order.
		s.App.GET("/orders/42").Expect().Status(http.StatusOK)
		// #endregion
	})
}

func TestSessionContext_AttributesDirectCall(t *testing.T) {
	env := newOrderEnvironment(t)
	env.Run(t, func(s *OrderSession) {
		// #region invoke_direct
		msg := []byte(`{"id":"42"}`)
		// The context holds the session.
		callErr := s.Orders.OnOrderCreated(s.Context(), msg)
		if callErr != nil {
			t.Fatal(callErr)
		}

		// The calls of the session, not of this call only.
		s.HTTPUpstream("payments").Calls("POST /v1/charges").Count(1)
		s.App.GET("/orders/42").Expect().Status(http.StatusOK)
		// #endregion
	})
}

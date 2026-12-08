// upstream_test.go tests the busfake adapter of the guide. busfake uses only
// the exported API of dokime, so this file shows that the extension API is
// enough for an adapter.

package examples_test

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/examples/internal/busfake"
	"github.com/sollniss/dokime/httpenv"
)

// newOrderHandler returns an application that publishes the order ID to the
// bus for each "POST /orders" request.
func newOrderHandler(bus *busfake.Conn) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /orders", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ID string `json:"id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if _, err := bus.Publish(r.Context(), "orders.created", []byte(body.ID)); err != nil {
			http.Error(w, "bus unavailable", http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	})
	return mux
}

func TestAdapter_RecordsPublishedMessages(t *testing.T) {
	env, err := httpenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			// Give the application the handle of the adapter, as for any other
			// upstream.
			return newOrderHandler(busfake.Bus(s, "orders"))
		},
		busfake.WithUpstream("orders", busfake.Handlers{
			"orders.created": func(payload []byte) ([]byte, error) {
				return []byte("ack:" + string(payload)), nil
			},
		}),
	)
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		s.App.POST("/orders").JSON(map[string]string{"id": "o-1"}).
			Expect().Status(http.StatusAccepted)

		// The assertions use the subject syntax of the bus, not the pattern syntax
		// of dokime.
		busfake.Calls(s, "orders", "orders.>").Count(1)

		msg := busfake.Calls(s, "orders", "orders.created").Last()
		if string(msg.Payload) != "o-1" {
			t.Errorf("published payload: got %q", msg.Payload)
		}
	})
}

func TestUpstream_FindsAdapterByName(t *testing.T) {
	env, err := httpenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			return newOrderHandler(busfake.Bus(s, "orders"))
		},
		busfake.WithUpstream("orders", busfake.Handlers{
			"orders.created": func([]byte) ([]byte, error) { return nil, nil },
		}),
	)
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		// Upstream finds an upstream of any protocol by the upstream name. If the
		// handle type is wrong, Upstream panics.
		conn := s.Upstream[*busfake.Conn]("orders").Ref
		if _, err = conn.Publish(s.Context(), "orders.created", []byte("direct")); err != nil {
			t.Fatal(err)
		}

		s.Upstream[*busfake.Conn]("orders").Calls("orders.created").Count(1)
	})
}

// newOrderConsumer returns an application that reads "orders.created"
// messages from the bus. For each message, the application keeps the order
// and publishes "orders.accepted".
func newOrderConsumer(bus *busfake.Conn) http.Handler {
	var mu sync.Mutex
	ids := map[string]bool{}

	bus.Subscribe("orders.created", func(ctx context.Context, payload []byte) error {
		var msg struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(payload, &msg); err != nil {
			return err
		}
		mu.Lock()
		ids[msg.ID] = true
		mu.Unlock()
		_, err := bus.Publish(ctx, "orders.accepted", []byte(msg.ID))
		return err
	})

	mux := http.NewServeMux()
	mux.HandleFunc("GET /orders/{id}", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		known := ids[r.PathValue("id")]
		mu.Unlock()
		if !known {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	return mux
}

func TestAdapter_DeliversMessage(t *testing.T) {
	// The adapter is the peer for both directions of the bus.
	env, err := httpenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			// The application subscribes on the bus in the factory.
			return newOrderConsumer(busfake.Bus(s, "orders"))
		},
		busfake.WithUpstream("orders", busfake.Handlers{
			"orders.accepted": func(_ []byte) ([]byte, error) { return []byte("ok"), nil },
		}),
	)
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		// busfake.Deliver calls the consumer of the application through s.Invoke.
		msg := []byte(`{"id":"42"}`)
		inv := busfake.Deliver(s, "orders", "orders.created", msg).OK()

		s.App.GET("/orders/42").Expect().Status(http.StatusOK)
		// The consumer published 1 message for this invocation.
		busfake.SpanCalls(inv, "orders.accepted").Count(1)
	})
}

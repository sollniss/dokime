package redisstore_test

import (
	"net/http"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/x/redisstore"
)

// newCartHandler stores the cart of a user in Redis.
func newCartHandler(client *redis.Client) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /cart/{user}", addToCart(client))
	return mux
}

// addToCart adds an item to the cart of the user.
func addToCart(client *redis.Client) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		key := "cart:" + r.PathValue("user")
		err := client.HSet(r.Context(), key, "apple", 1).Err()
		if err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// TestExample_Store shows the Redis store with assertions and a rule. The
// guide in docs/extensions.md uses it.
func TestExample_Store(t *testing.T) {
	// #region redis_store
	env, err := httpenv.New(
		func(
			_ *testing.T, s *dokime.FactoryContext,
		) http.Handler {
			return newCartHandler(redisstore.Redis(s))
		},
		redisstore.WithFactory(func(t *testing.T) *redis.Client {
			mr := miniredis.RunT(t) // Each test gets its own server.
			return redis.NewClient(&redis.Options{Addr: mr.Addr()})
		}),
	)
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		cache := s.Store[*redis.Client]()
		resp := s.App.POST("/cart/alice").Expect().Status(http.StatusNoContent)
		cache.SpanCalls(resp.Span(), "write cart:*").Count(1)

		// The server is a replica after a failover.
		cache.On("HSET").Fail(dokime.FaultReadOnly)
		s.App.POST("/cart/alice").Expect().Status(http.StatusServiceUnavailable)
	})
	// #endregion
}

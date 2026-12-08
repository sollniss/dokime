// app_test.go holds the handlers and the request types for the examples of the
// guide.

package examples_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

type createUserRequest struct {
	Name  string `json:"name"`
	Email string `json:"email,omitempty"`
}

type transferRequest struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Amount int    `json:"amount"`
}

type createContractRequest struct {
	Plan string `json:"plan"`
}

// newHandler returns the application that most examples test. It is a small
// users API that keeps no state. "GET /users/{id}" returns a user for any ID.
func newHandler() http.Handler {
	mux := http.NewServeMux()

	// This handler creates a user. It returns 201 and a JSON body with the name
	// as "id".
	mux.HandleFunc("POST /users", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Name  string `json:"name"`
			Email string `json:"email"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Name == "" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]string{"id": body.Name})
	})

	mux.HandleFunc("GET /users/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if id == "" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"id": id, "name": id})
	})

	mux.HandleFunc("DELETE /users/{id}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})

	mux.HandleFunc("GET /html", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<!DOCTYPE html><html><body> // nolint
<h1>Hello dokime</h1>
<ul id="items">
  <li class="item">Alpha</li>
  <li class="item">Beta</li>
  <li class="item">Gamma</li>
</ul>
</body></html>`))
	})

	return mux
}

// newContractHandler returns a handler for contracts that end 1 year after
// [time.Now]. "GET /contracts/{id}" returns 200 before the contract ends and
// 410 after the contract ends.
func newContractHandler() http.Handler {
	type contract struct{ expiresAt time.Time }
	var mu sync.Mutex
	contracts := map[string]contract{}
	var seq int

	mux := http.NewServeMux()
	mux.HandleFunc("POST /contracts", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		seq++
		id := fmt.Sprintf("c%d", seq)
		contracts[id] = contract{expiresAt: time.Now().Add(365 * 24 * time.Hour)}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]string{"id": id})
	})
	mux.HandleFunc("GET /contracts/{id}", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		c, ok := contracts[r.PathValue("id")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if time.Now().After(c.expiresAt) {
			w.WriteHeader(http.StatusGone)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	return mux
}

// newTransferHandler returns a handler that controls access to a count with a
// mutex. The first "POST /transfer" request gets 200. Every later request gets
// 409.
func newTransferHandler() http.Handler {
	var mu sync.Mutex
	var done atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("POST /transfer", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if done.Add(1) == 1 {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusConflict)
	})
	return mux
}

// This file holds the example regions that godocsync copies into the code
// blocks of the doc comments.

package toxiproxy_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/x/toxiproxy"
)

func TestExamplePackage(t *testing.T) {
	payments := okServer(t)

	/* #example package */
	upstream := payments.Listener.Addr().String()
	env, err := httpenv.New(
		func(
			t *testing.T, s *dokime.FactoryContext,
		) http.Handler {
			addr := toxiproxy.AddrFor(s, "payments")
			return paymentCaller(t, addr)
		},
		toxiproxy.WithUpstream("payments", upstream),
	)
	if err != nil {
		t.Fatal(err)
	}

	env.Run(t, func(s *httpenv.Session) {
		p := toxiproxy.ProxyFor(s, "payments")
		p.WhileDown(func() {
			s.App.GET("/charge").Expect().
				Status(http.StatusServiceUnavailable)
		})
	})
	/* #endexample */
}

func TestExampleControlDialContext(t *testing.T) {
	var host string
	payments := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			host = r.Host
			w.WriteHeader(http.StatusOK)
		},
	))
	t.Cleanup(payments.Close)

	ctl, err := toxiproxy.NewControl(t, payments.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}

	transport := &http.Transport{
		DialContext: ctl.DialContext,
	}
	client := &http.Client{Transport: transport}

	// The dial goes to the proxy, not to the host of the URL.
	response, err := client.Get("http://payments.internal/charge")
	t.Cleanup(transport.CloseIdleConnections)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || host != "payments.internal" {
		t.Fatalf("status = %d, host = %q", response.StatusCode, host)
	}
}

func TestExampleToxic(t *testing.T) {
	payments := okServer(t)

	toxic := toxiproxy.Toxic{
		Type:     "latency",
		Stream:   toxiproxy.Upstream,
		Toxicity: 1,
		Attributes: map[string]any{
			"latency": 100, "jitter": 0,
		},
	}

	proxy := toxiproxy.New(t, payments.Listener.Addr().String())
	proxy.Add(toxic)
	start := time.Now()
	response, err := http.Get("http://" + proxy.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if elapsed := time.Since(start); elapsed < 100*time.Millisecond {
		t.Fatalf("request took %s, want at least 100ms", elapsed)
	}
}

func TestExampleNew(t *testing.T) {
	dependency := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, _ *http.Request) {
			io.WriteString(w, "upstream response")
		},
	))
	t.Cleanup(dependency.Close)

	// #region toxiproxy_new
	proxy := toxiproxy.New(t, dependency.Listener.Addr().String())
	// Give proxy.Addr() or proxy.DialContext to the client of the upstream.
	fault := proxy.Add(toxiproxy.Latency(100*time.Millisecond, 0))
	// Send requests through the proxy while the fault is active.
	fault.Remove()
	// #endregion

	response, err := http.Get("http://" + proxy.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || string(body) != "upstream response" {
		t.Fatalf("response through proxy = %q, %v", body, err)
	}
}

// okServer starts a server that answers every request with 200 OK.
func okServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		},
	))
	t.Cleanup(srv.Close)
	return srv
}

func paymentCaller(t *testing.T, address string) http.Handler {
	transport := &http.Transport{DisableKeepAlives: true}
	t.Cleanup(transport.CloseIdleConnections)
	return paymentCallerVia(transport, "http://"+address)
}

func paymentCallerVia(transport *http.Transport, url string) http.Handler {
	client := &http.Client{Transport: transport, Timeout: time.Second}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		resp, err := client.Do(req)
		if err != nil {
			http.Error(w, "payments unavailable", http.StatusServiceUnavailable)
			return
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		w.WriteHeader(resp.StatusCode)
	})
}

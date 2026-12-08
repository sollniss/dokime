package httpenv

import (
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/sollniss/dokime"
)

// nilBodyEnv returns an environment. The tests do not use the application of
// the environment.
// The tests send outbound requests with the client of the session.
func nilBodyEnv(t *testing.T) *Environment {
	t.Helper()
	env, err := New(func(*testing.T, *dokime.FactoryContext) http.Handler { return http.NotFoundHandler() })
	if err != nil {
		t.Fatal(err)
	}
	return env
}

// nilBodyResponse is a Wrap function that answers with a response
// without a Body, as a RoundTripper can do. The client of Go reads such a
// response as a response with an empty body.
func nilBodyResponse(contentLength int64) func(*http.Request, RoundTripFunc) (*http.Response, error) {
	return func(r *http.Request, _ RoundTripFunc) (*http.Response, error) {
		return &http.Response{
			StatusCode:    http.StatusServiceUnavailable,
			Status:        "503 Service Unavailable",
			Proto:         "HTTP/1.1",
			ProtoMajor:    1,
			ProtoMinor:    1,
			Header:        http.Header{},
			ContentLength: contentLength,
			Request:       r,
		}, nil
	}
}

func TestEgressWrapResponseWithoutBodyReadsAsEmptyBody(t *testing.T) {
	env := nilBodyEnv(t)
	env.Run(t, func(s *Session) {
		s.Egress().On("GET https://feed.example/x").Wrap(nilBodyResponse(0))
		req, _ := http.NewRequestWithContext(s.Context(), http.MethodGet, "https://feed.example/x", nil)
		resp, err := EgressClientFor(s).Do(req)
		if err != nil {
			t.Fatal(err)
		}

		type result struct {
			body []byte
			err  error
		}
		done := make(chan result, 1)
		go func() {
			b, readErr := io.ReadAll(resp.Body)
			done <- result{b, readErr}
		}()
		select {
		case res := <-done:
			if res.err != nil || len(res.body) != 0 {
				t.Errorf("ReadAll = %q, %v; want an empty body", res.body, res.err)
			}
		case <-time.After(2 * time.Second):
			t.Errorf("ReadAll of a response without a Body did not return within 2s")
			// Stop the read, so that it does not run until the end of the
			// test binary.
			if rr, ok := resp.Body.(*recordedReader); ok {
				rr.b.closed.Store(true)
			}
			<-done
		}
	})
}

func TestEgressWrapResponseWithoutBodyClosesWithoutPanic(t *testing.T) {
	env := nilBodyEnv(t)
	env.Run(t, func(s *Session) {
		s.Egress().On("GET https://feed.example/x").Wrap(nilBodyResponse(-1))
		req, _ := http.NewRequestWithContext(s.Context(), http.MethodGet, "https://feed.example/x", nil)
		resp, err := EgressClientFor(s).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if p := recover(); p != nil {
				t.Errorf("Close of a response without a Body panicked: %v", p)
			}
		}()
		_ = resp.Body.Close()
	})
}

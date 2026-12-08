package httpenv_test

import (
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
)

// feedHost is the host of the fake upstream of the tests in this file.
const feedHost = "feed.example"

func TestHTTPCallKeepsResponseHeadersOfTheUpstream(t *testing.T) {
	// The upstream sends X-Upstream. The application removes it from its
	// response and adds X-App, as a reverse proxy does. The recorded call
	// shows the headers that the upstream sent, as it shows the status.
	upstream := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Upstream", "1")
		_, _ = io.WriteString(w, "ok")
	})
	env, err := httpenv.New(func(_ *testing.T, c *dokime.FactoryContext) http.Handler {
		client := httpenv.EgressClientFor(c)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			req, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, "https://"+feedHost+"/x", nil)
			resp, doErr := client.Do(req)
			if doErr != nil {
				http.Error(w, doErr.Error(), http.StatusBadGateway)
				return
			}
			defer resp.Body.Close()
			resp.Header.Del("X-Upstream")
			resp.Header.Set("X-App", "1")
			_, _ = io.Copy(w, resp.Body)
		})
	}, httpenv.WithUpstream(feedHost, upstream))
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *httpenv.Session) {
		s.App.GET("/").Expect().Status(http.StatusOK)

		call := s.HTTPUpstream(feedHost).Calls("GET /x").Count(1).Last()
		if got := call.Raw().Header.Get("X-Upstream"); got != "1" {
			t.Errorf("recorded X-Upstream = %q, want %q (the header that the upstream sent)", got, "1")
		}
		if got := call.Raw().Header.Get("X-App"); got != "" {
			t.Errorf("recorded X-App = %q, want no such header (the upstream did not send it)", got)
		}
	})
}

func TestEgressZeroLengthReadReturnsWhenDataArrives(t *testing.T) {
	// A Read with an empty slice is valid. The read waits at most until the
	// next bytes of the upstream arrive, as the read of a real response body
	// does.
	more := make(chan struct{})
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		_, _ = io.WriteString(w, "a\n")
		_ = rc.Flush()
		select {
		case <-more:
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, "b\n")
		_ = rc.Flush()
		<-r.Context().Done()
	})
	env, err := httpenv.New(func(_ *testing.T, _ *dokime.FactoryContext) http.Handler {
		return http.NotFoundHandler()
	}, httpenv.WithUpstream(feedHost, upstream))
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *httpenv.Session) {
		req, _ := http.NewRequestWithContext(s.Context(), http.MethodGet, "https://"+feedHost+"/feed", nil)
		resp, doErr := httpenv.EgressClientFor(s).Do(req)
		if doErr != nil {
			t.Fatal(doErr)
		}
		// If the read below never returns by itself, the close of the body
		// ends the read.
		defer resp.Body.Close()
		first := make([]byte, 2)
		if _, readErr := io.ReadFull(resp.Body, first); readErr != nil {
			t.Fatal(readErr)
		}

		returned := make(chan struct{})
		go func() {
			defer close(returned)
			_, _ = resp.Body.Read(nil)
		}()
		close(more)
		select {
		case <-returned:
		case <-time.After(2 * time.Second):
			t.Errorf("a Read with an empty slice did not return within 2s after the upstream sent more bytes")
		}
	})
}

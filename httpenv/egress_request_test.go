package httpenv_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
)

type appCtxKey struct{}

// requestCheckApp stores the check of the request in the response in *got.
// After the call, it changes its request, as an application that reuses a
// request can do.
func requestCheckApp(client *http.Client, got *string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), appCtxKey{}, "app")
		req, _ := http.NewRequestWithContext(
			ctx,
			http.MethodPost,
			"https://api.payments.example/v1/charges",
			strings.NewReader(`{}`),
		)
		req.Header.Set("Idempotency-Key", "k1")
		resp, err := client.Do(req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		switch {
		case resp.Request != req:
			*got = "resp.Request is not the request of the application"
		case resp.Request.URL.String() != "https://api.payments.example/v1/charges":
			*got = "URL " + resp.Request.URL.String()
		case resp.Request.Header.Get("Dokime-Session") != "" || resp.Request.Header.Get("Dokime-Span") != "":
			*got = "resp.Request has the internal headers"
		default:
			*got = "ok"
		}
		req.Header.Set("Idempotency-Key", "changed-after-the-call")
	})
}

func TestEgress_ResponseHoldsApplicationRequest(t *testing.T) {
	fallback := httpenv.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		_ = r.Body.Close()
		// A transport of the fallback can answer with a copy of the request.
		return &http.Response{
			StatusCode: http.StatusOK, Header: http.Header{}, Body: http.NoBody,
			Request: r.Clone(r.Context()),
		}, nil
	})
	for _, tc := range []struct {
		name  string
		opts  []dokime.EnvironmentOption
		setup func(s *httpenv.Session)
	}{
		{
			name: "fake upstream",
			opts: []dokime.EnvironmentOption{httpenv.WithUpstream("api.payments.example", chargesStub())},
		},
		{
			name:  "rule",
			opts:  []dokime.EnvironmentOption{httpenv.WithUpstream("api.payments.example", chargesStub())},
			setup: func(s *httpenv.Session) { s.Egress().On("POST /v1/charges").Respond(http.StatusCreated, `{}`) },
		},
		{
			name: "fallback",
			opts: []dokime.EnvironmentOption{httpenv.WithEgressFallback(fallback)},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got string
			env, err := httpenv.New(
				func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
					return requestCheckApp(httpenv.EgressClientFor(s), &got)
				},
				tc.opts...,
			)
			if err != nil {
				t.Fatal(err)
			}
			env.Run(t, func(s *httpenv.Session) {
				if tc.setup != nil {
					tc.setup(s)
				}
				s.App.POST("/").Expect()
				if got != "ok" {
					t.Errorf("application: %s", got)
				}
				checkRecordedRequest(t, s)
			})
		})
	}
}

// checkRecordedRequest checks the request in the response of the recorded
// call: the URL and the context of the application.
func checkRecordedRequest(t *testing.T, s *httpenv.Session) {
	t.Helper()
	h := dokime.MustExchangeOf[*httpenv.HTTPCall](s.Egress().Calls("POST /v1/charges").Calls().At(0))
	r := h.Response.Request
	if r.URL.String() != "https://api.payments.example/v1/charges" {
		t.Errorf("recorded URL %s", r.URL)
	}
	if v, _ := r.Context().Value(appCtxKey{}).(string); v != "app" {
		t.Error("the recorded request has not the context of the application")
	}
	if h.Request.Method() != http.MethodPost {
		t.Errorf("the record of the request has the method %q", h.Request.Method())
	}
}

func TestEgress_CallFailureShowsHeadersAtCallTime(t *testing.T) {
	// The output has no internal headers of dokime and no change from the
	// application after the call.
	var got string
	env, err := httpenv.New(
		func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
			return requestCheckApp(httpenv.EgressClientFor(s), &got)
		},
		httpenv.WithUpstream("api.payments.example", chargesStub()),
	)
	if err != nil {
		t.Fatal(err)
	}
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		env.Run(t, func(s *httpenv.Session) {
			s.App.POST("/").Expect()
			s.HTTPUpstream("api.payments.example").Calls("POST /v1/charges").Last().Status(http.StatusTeapot)
		})
	})
	if !failed {
		t.Fatal("expected the assertion to fail")
	}
	if !strings.Contains(out, "header:   Idempotency-Key: k1") {
		t.Errorf("the output does not show the header at the time of the call:\n%s", out)
	}
	for _, internal := range []string{"Dokime-Session", "Dokime-Span", "changed-after-the-call"} {
		if strings.Contains(out, internal) {
			t.Errorf("the output shows %q:\n%s", internal, out)
		}
	}
}

// trailerReader sets the trailer of its request at the end of the body.
type trailerReader struct {
	io.Reader

	req *http.Request
}

func (r *trailerReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if err == io.EOF {
		r.req.Trailer.Set("X-Sum", "42")
	}
	return n, err
}

func TestEgress_SendsTrailerSetAtEndOfBody(t *testing.T) {
	var got string
	upstream := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		got = r.Trailer.Get("X-Sum")
	})
	httpenv.Run(t, nil, func(s *httpenv.Session) {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://api.payments.example/v1", nil)
		req.Body = io.NopCloser(&trailerReader{Reader: strings.NewReader("payload"), req: req})
		req.ContentLength = -1
		req.Trailer = http.Header{"X-Sum": nil}
		resp, err := httpenv.EgressClientFor(s).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if got != "42" {
			t.Errorf("trailer %q, want %q", got, "42")
		}
	}, httpenv.WithUpstream("api.payments.example", upstream))
}

func TestEgress_ExpectContinueSendsNoBodyToRejectingServer(t *testing.T) {
	upstream := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
	})
	httpenv.Run(t, nil, func(s *httpenv.Session) {
		body := strings.NewReader(strings.Repeat("x", 1<<20))
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://api.payments.example/v1", body)
		req.Header.Set("Expect", "100-continue")
		resp, err := httpenv.EgressClientFor(s).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if sent := body.Size() - int64(body.Len()); sent != 0 {
			t.Errorf("the transport read %d bytes of the body, want 0", sent)
		}
	}, httpenv.WithUpstream("api.payments.example", upstream))
}

package httpenv

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

func dumpFixture(t *testing.T, body []byte) *Response {
	t.Helper()
	return &Response{
		T:       t,
		Body:    body,
		Request: NewRequest().POST("/users").Query("v", "1").JSON(map[string]string{"name": "bob"}),
		Raw: &http.Response{
			Status:     "404 Not Found",
			StatusCode: http.StatusNotFound,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Request: &http.Request{
				Method: http.MethodPost,
				Header: http.Header{"X-Trace": []string{"abc"}},
			},
		},
	}
}

func TestDumpForFailure_ShowsRequestAndResponse(t *testing.T) {
	dump := dumpFixture(t, []byte(`{"error":"not found"}`)).dumpForFailure()
	for _, want := range []string{
		"request:  POST /users?v=1",                // the request line from the dokime request
		"header:   X-Trace: abc",                   // a request header from Raw.Request
		`"name": "bob"`,                            // the request body, with JSON indents
		"response: 404 Not Found",                  // the response part comes next
		"header:   Content-Type: application/json", // a response header
		`"error": "not found"`,                     // the response body, with JSON indents
	} {
		if !strings.Contains(dump, want) {
			t.Errorf("dump missing %q:\n%s", want, dump)
		}
	}
}

func TestDumpForFailure_TruncatesLargeBody(t *testing.T) {
	resp := dumpFixture(t, []byte(strings.Repeat("x", maxDumpBody+100)))
	dump := resp.dumpForFailure()
	if !strings.Contains(dump, "... (2148 bytes total)") {
		t.Errorf("dump missing truncation note:\n%s", dump[len(dump)-100:])
	}
}

func TestDumpForFailure_IsEmptyWithoutExchange(t *testing.T) {
	var nilResp *Response
	if got := nilResp.dumpForFailure(); got != "" {
		t.Errorf("nil response: expected empty dump, got %q", got)
	}

	// If Raw is nil, there was no real request, so the FailureRenderer must
	// not run.
	called := false
	resp := &Response{T: t, renderer: FailureRendererFunc(func(Request, *Response) string {
		called = true
		return "x"
	})}
	if got := resp.dumpForFailure(); got != "" || called {
		t.Errorf("nil Raw: got %q, renderer called = %v, want an empty dump and no call", got, called)
	}
}

func TestDumpForFailure_MarksEmptyBody(t *testing.T) {
	resp := dumpFixture(t, nil)
	if !strings.Contains(resp.dumpForFailure(), "body:     (empty)") {
		t.Errorf("expected empty-body marker:\n%s", resp.dumpForFailure())
	}
}

func TestWithFailureRenderer_ReplacesFailureDump(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /test", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	renderer := FailureRendererFunc(func(_ Request, r *Response) string { return "CUSTOM:" + r.Raw.Status })

	Run(t, mux, func(s *Session) {
		raw := s.App.GET("/test").Expect().Status(http.StatusOK).Response // the *Response behind the mixin
		if got := raw.dumpForFailure(); got != "CUSTOM:200 OK" {
			t.Errorf("dump = %q, want the output of the custom renderer", got)
		}
	}, WithFailureRenderer(renderer))
}

type cacheKeyA struct{}

func TestResponse_StreamingCachesNothing(t *testing.T) {
	resp := &Response{T: t}
	resp.setStreaming(true)
	builds := 0
	build := func() (int, error) {
		builds++
		return len(resp.Body), nil
	}
	if n, _ := resp.Cached(cacheKeyA{}, build); n != 0 {
		t.Errorf("n = %d", n)
	}
	resp.Body = []byte("more")
	if n, _ := resp.Cached(cacheKeyA{}, build); n != 4 || builds != 2 {
		t.Errorf("n = %d, builds = %d, want 4 and 2", n, builds)
	}

	// After the body is complete, the response keeps the value.
	resp.setStreaming(false)
	_, _ = resp.Cached(cacheKeyA{}, build)
	_, _ = resp.Cached(cacheKeyA{}, build)
	if builds != 3 {
		t.Errorf("builds = %d, want 3", builds)
	}
}

func TestReadBody_ReadsWholeBodyForAnyContentLength(t *testing.T) {
	errBroken := errors.New("broken")
	tests := []struct {
		name    string
		body    io.ReadCloser
		length  int64
		want    string
		wantErr error
	}{
		{name: "no body", body: http.NoBody, length: 0, want: ""},
		{name: "exact length", body: io.NopCloser(&chunkReader{data: "hello", err: io.EOF}), length: 5, want: "hello"},
		{
			name:   "unknown length",
			body:   io.NopCloser(&chunkReader{data: "hello", err: io.EOF}),
			length: -1,
			want:   "hello",
		},
		{
			name:   "longer than length",
			body:   io.NopCloser(&chunkReader{data: "hello world", err: io.EOF}),
			length: 3,
			want:   "hello world",
		},
		{
			name:   "shorter than length",
			body:   io.NopCloser(&chunkReader{data: "hi", err: io.EOF}),
			length: 10,
			want:   "hi",
		},
		{
			name:   "above presize limit",
			body:   io.NopCloser(strings.NewReader("abc")),
			length: maxPresize + 1,
			want:   "abc",
		},
		{
			name:    "read error",
			body:    io.NopCloser(&chunkReader{data: "par", err: errBroken}),
			length:  5,
			want:    "par",
			wantErr: errBroken,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := readBody(&http.Response{Body: tt.body, ContentLength: tt.length})
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("error = %v, want %v", err, tt.wantErr)
			}
			if string(got) != tt.want {
				t.Errorf("body = %q, want %q", got, tt.want)
			}
			if got == nil {
				t.Error("body is nil, want a non-nil slice as io.ReadAll returns")
			}
		})
	}
}

// chunkReader returns its data in chunks of 1 byte, then its error.
type chunkReader struct {
	data string
	err  error
}

func (r *chunkReader) Read(p []byte) (int, error) {
	if r.data == "" {
		return 0, r.err
	}
	if len(p) == 0 {
		return 0, nil
	}
	p[0] = r.data[0]
	r.data = r.data[1:]
	return 1, nil
}

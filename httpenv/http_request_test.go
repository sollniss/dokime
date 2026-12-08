package httpenv_test

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
)

// requestRecorder is a handler that keeps the last request that it got, so a
// test checks the request after the send. A route that does not match cannot
// skip the checks.
type requestRecorder struct {
	req  *http.Request
	body string
}

func (rec *requestRecorder) ServeHTTP(_ http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	rec.req = r.Clone(context.Background())
	rec.req.Body = io.NopCloser(strings.NewReader(string(body)))
	rec.body = string(body)
}

func (rec *requestRecorder) last(t *testing.T) *http.Request {
	t.Helper()
	if rec.req == nil {
		t.Fatal("the handler got no request")
	}
	return rec.req
}

func TestRequest_VerbMethodsSetMethodAndPath(t *testing.T) {
	verbs := []struct {
		method string
		req    func(httpenv.Request, string) httpenv.Request
		app    func(httpenv.App, string) *httpenv.DefaultRequest[*httpenv.DefaultResponse]
	}{
		{http.MethodGet, httpenv.Request.GET, httpenv.App.GET},
		{http.MethodPost, httpenv.Request.POST, httpenv.App.POST},
		{http.MethodPut, httpenv.Request.PUT, httpenv.App.PUT},
		{http.MethodPatch, httpenv.Request.PATCH, httpenv.App.PATCH},
		{http.MethodDelete, httpenv.Request.DELETE, httpenv.App.DELETE},
		{http.MethodHead, httpenv.Request.HEAD, httpenv.App.HEAD},
		{http.MethodOptions, httpenv.Request.OPTIONS, httpenv.App.OPTIONS},
	}
	for _, v := range verbs {
		sends := []struct {
			name string
			send func(s *httpenv.Session) *httpenv.DefaultResponse
		}{
			{"Request." + v.method, func(s *httpenv.Session) *httpenv.DefaultResponse {
				return s.App.Send(v.req(httpenv.NewRequest(), "/users/1")).Expect()
			}},
			{"App." + v.method, func(s *httpenv.Session) *httpenv.DefaultResponse {
				return v.app(s.App, "/users/1").Expect()
			}},
		}
		for _, send := range sends {
			t.Run(send.name, func(t *testing.T) {
				rec := &requestRecorder{}
				h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					rec.ServeHTTP(w, r)
					_, _ = w.Write([]byte("body"))
				})
				httpenv.Run(t, h, func(s *httpenv.Session) {
					resp := send.send(s).Status(http.StatusOK)
					if v.method == http.MethodHead && len(resp.Body()) != 0 {
						t.Errorf("HEAD response body = %q, want empty", resp.Body())
					}
				})
				got := rec.last(t)
				if got.Method != v.method || got.URL.Path != "/users/1" {
					t.Errorf("server saw %s %s, want %s /users/1", got.Method, got.URL.Path, v.method)
				}
			})
		}
	}
}

func TestRequest_AccessorsReturnMethodAndBody(t *testing.T) {
	req := httpenv.NewRequest().POST("/x").RawBody([]byte("payload"))
	if req.Method() != http.MethodPost {
		t.Errorf("Method() = %q, want POST", req.Method())
	}
	if got := string(req.BodyBytes()); got != "payload" {
		t.Errorf("BodyBytes() = %q, want %q", got, "payload")
	}
	if body := httpenv.NewRequest().GET("/x").BodyBytes(); body != nil {
		t.Errorf("BodyBytes() with no body = %v, want nil", body)
	}
}

func TestRequest_HeadersAreSent(t *testing.T) {
	rec := &requestRecorder{}
	httpenv.Run(t, rec, func(s *httpenv.Session) {
		s.App.GET("/x").
			Header("X-Custom", "hello").
			Headers(map[string]string{"X-A": "1", "X-B": "2"}).
			Expect().Status(http.StatusOK)
	})
	h := rec.last(t).Header
	if h.Get("X-Custom") != "hello" || h.Get("X-A") != "1" || h.Get("X-B") != "2" {
		t.Errorf("server saw headers %v", h)
	}
}

func TestRequest_BodyMethodsSetBodyAndContentType(t *testing.T) {
	type xmlPayload struct {
		XMLName xml.Name `xml:"payload"`
		Value   string   `xml:"value"`
	}
	cases := []struct {
		name     string
		req      httpenv.Request
		wantType string
		wantBody string
	}{
		{
			name:     "JSON",
			req:      httpenv.NewRequest().JSON(map[string]any{"name": "alice", "age": 30}),
			wantType: "application/json",
			wantBody: `{"age":30,"name":"alice"}`,
		},
		{
			name: "RawBody",
			req: httpenv.NewRequest().
				Header("Content-Type", "application/xml").
				RawBody([]byte("<xml>hello</xml>")),
			wantType: "application/xml",
			wantBody: "<xml>hello</xml>",
		},
		{
			name:     "Text",
			req:      httpenv.NewRequest().Text("hello world"),
			wantType: "text/plain; charset=utf-8",
			wantBody: "hello world",
		},
		{
			// Body sets no Content-Type.
			name:     "Body default marshaller",
			req:      httpenv.NewRequest().Body(map[string]string{"key": "val"}),
			wantBody: `{"key":"val"}`,
		},
		{
			name:     "Body string as it is",
			req:      httpenv.NewRequest().Body("my first message"),
			wantBody: "my first message",
		},
		{
			name:     "Body bytes as they are",
			req:      httpenv.NewRequest().Body([]byte("raw")),
			wantBody: "raw",
		},
		{
			name:     "Body string with a marshaller",
			req:      httpenv.NewRequest().Body("quoted", json.Marshal),
			wantBody: `"quoted"`,
		},
		{
			name: "Body custom marshaller",
			req: httpenv.NewRequest().
				Body(xmlPayload{Value: "hello"}, xml.Marshal).
				Header("Content-Type", "application/xml"),
			wantType: "application/xml",
			wantBody: `<payload><value>hello</value></payload>`,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := &requestRecorder{}
			httpenv.Run(t, rec, func(s *httpenv.Session) {
				s.App.Send(c.req.POST("/users")).Expect().Status(http.StatusOK)
			})
			if ct := rec.last(t).Header.Get("Content-Type"); ct != c.wantType {
				t.Errorf("Content-Type = %q, want %q", ct, c.wantType)
			}
			if rec.body != c.wantBody {
				t.Errorf("body = %q, want %q", rec.body, c.wantBody)
			}
		})
	}
}

func TestApp_GETSendsNoBodyAndNoQuery(t *testing.T) {
	rec := &requestRecorder{}
	httpenv.Run(t, rec, func(s *httpenv.Session) {
		s.App.GET("/ping").Expect().Status(http.StatusOK)
	})
	if got := rec.last(t); rec.body != "" || got.URL.RawQuery != "" {
		t.Errorf("server saw body %q and query %q, want both empty", rec.body, got.URL.RawQuery)
	}
}

func TestRequest_BuilderMethodsCombineInOneRequest(t *testing.T) {
	rec := &requestRecorder{}
	httpenv.Run(t, rec, func(s *httpenv.Session) {
		s.App.Send(
			httpenv.NewRequest().POST("/items").
				JSON(map[string]string{"key": "val"}).
				Header("X-Request-ID", "abc-123").
				Header("Authorization", "Bearer tok").
				Query("page", "1"),
		).Expect().Status(http.StatusOK)
	})
	got := rec.last(t)
	for key, want := range map[string]string{
		"Content-Type":  "application/json",
		"X-Request-ID":  "abc-123",
		"Authorization": "Bearer tok",
	} {
		if v := got.Header.Get(key); v != want {
			t.Errorf("header %s = %q, want %q", key, v, want)
		}
	}
	if got.URL.RawQuery != "page=1" {
		t.Errorf("query = %q, want page=1", got.URL.RawQuery)
	}
	if rec.body != `{"key":"val"}` {
		t.Errorf("body = %q", rec.body)
	}
}

func TestRequest_QueryParametersAreMerged(t *testing.T) {
	cases := []struct {
		name string
		send func(s *httpenv.Session) *httpenv.DefaultResponse
		want url.Values
	}{
		{
			name: "Query",
			send: func(s *httpenv.Session) *httpenv.DefaultResponse {
				return s.App.GET("/search").Query("q", "hello").Query("lang", "en").Expect()
			},
			want: url.Values{"q": {"hello"}, "lang": {"en"}},
		},
		{
			name: "QueryParams",
			send: func(s *httpenv.Session) *httpenv.DefaultResponse {
				return s.App.Send(httpenv.NewRequest().GET("/search").QueryParams(map[string]string{
					"q":    "hello",
					"lang": "en",
				})).Expect()
			},
			want: url.Values{"q": {"hello"}, "lang": {"en"}},
		},
		{
			// QueryString keeps the parameters that Query added before.
			name: "QueryString",
			send: func(s *httpenv.Session) *httpenv.DefaultResponse {
				return s.App.GET("/search").Query("extra", "1").QueryString("q=hello+world&lang=en").Expect()
			},
			want: url.Values{"q": {"hello world"}, "lang": {"en"}, "extra": {"1"}},
		},
		{
			name: "query in the path is kept",
			send: func(s *httpenv.Session) *httpenv.DefaultResponse {
				return s.App.GET("/items?existing=yes").Query("added", "true").Expect()
			},
			want: url.Values{"existing": {"yes"}, "added": {"true"}},
		},
		{
			name: "query in the path is overridden",
			send: func(s *httpenv.Session) *httpenv.DefaultResponse {
				return s.App.GET("/items?existing=yes&unaffected=yes").Query("existing", "true").Expect()
			},
			want: url.Values{"existing": {"true"}, "unaffected": {"yes"}},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := &requestRecorder{}
			httpenv.Run(t, rec, func(s *httpenv.Session) {
				c.send(s).Status(http.StatusOK)
			})
			if got := rec.last(t).URL.Query(); !reflect.DeepEqual(got, c.want) {
				t.Errorf("server saw query %v, want %v", got, c.want)
			}
		})
	}
}

func TestRequest_DerivedRequestLeavesTemplateUnchanged(t *testing.T) {
	type seen struct{ auth, variant, body string }
	var got []seen
	h := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, seen{r.Header.Get("Authorization"), r.Header.Get("X-Variant"), string(b)})
	})

	httpenv.Run(t, h, func(s *httpenv.Session) {
		// The template is a value. A change for 1 send does not reach the
		// next send.
		tpl := httpenv.NewRequest().POST("/items").
			JSON(map[string]any{"key": "val"}).
			Header("Authorization", "Bearer tok")
		s.App.Send(tpl.Header("X-Variant", "a")).Expect().Status(http.StatusOK)
		s.App.Send(tpl).Header("X-Variant", "b").Expect().Status(http.StatusOK)
		s.App.Send(tpl).Expect().Status(http.StatusOK)
	})

	body := `{"key":"val"}`
	want := []seen{{"Bearer tok", "a", body}, {"Bearer tok", "b", body}, {"Bearer tok", "", body}}
	if !slices.Equal(got, want) {
		t.Errorf("server saw %+v, want %+v", got, want)
	}
}

func TestApp_PathWithoutLeadingSlashPanics(t *testing.T) {
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("expected panic when path has no leading slash")
		}
	}()
	httpenv.Run(t, http.NewServeMux(), func(s *httpenv.Session) {
		s.App.GET("ok").Expect() // The path does not start with "/".
	})
}

func TestRequest_CookiesAreAppended(t *testing.T) {
	cases := []struct {
		name string
		send func(s *httpenv.Session) *httpenv.DefaultResponse
	}{
		{"Cookie and Cookies", func(s *httpenv.Session) *httpenv.DefaultResponse {
			return s.App.GET("/x").Cookie("a", "1").Cookies(map[string]string{"b": "2"}).Expect()
		}},
		{"Cookie after a lowercase header", func(s *httpenv.Session) *httpenv.DefaultResponse {
			return s.App.GET("/x").Header("cookie", "a=1").Cookie("b", "2").Expect()
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := &requestRecorder{}
			httpenv.Run(t, rec, func(s *httpenv.Session) {
				c.send(s).Status(http.StatusOK)
			})
			if got := rec.last(t).Header.Get("Cookie"); got != "a=1; b=2" {
				t.Errorf("Cookie header = %q, want %q", got, "a=1; b=2")
			}
		})
	}
}

func TestRequest_BasicAuthSetsCredentials(t *testing.T) {
	rec := &requestRecorder{}
	httpenv.Run(t, rec, func(s *httpenv.Session) {
		s.App.GET("/secure").BasicAuth("alice", "s3cr3t").Expect().Status(http.StatusOK)
	})
	user, pass, ok := rec.last(t).BasicAuth()
	if !ok || user != "alice" || pass != "s3cr3t" {
		t.Errorf("server saw %q/%q (ok=%v), want alice/s3cr3t", user, pass, ok)
	}
}

func TestRequest_HostOverridesHostHeader(t *testing.T) {
	var hosts []string
	mux := http.NewServeMux()
	mux.HandleFunc("/x", func(_ http.ResponseWriter, r *http.Request) {
		hosts = append(hosts, r.Host)
	})

	httpenv.Run(t, mux, func(s *httpenv.Session) {
		s.App.GET("/x").Host("custom.test").Expect()
		// dokime moves a Host header to the request authority. Otherwise the
		// transport ignores the header and gives no message.
		s.App.GET("/x").Header("Host", "via-header.test").Expect()
		// The value from Host overrides a Host header in any order of the
		// calls.
		s.App.GET("/x").Header("host", "loses.test").Host("wins.test").Expect()
		s.App.GET("/x").Host("wins.test").Header("host", "loses.test").Expect()
	})

	want := []string{"custom.test", "via-header.test", "wins.test", "wins.test"}
	if !slices.Equal(hosts, want) {
		t.Errorf("handler saw hosts %v, want %v", hosts, want)
	}
}

func TestRequest_FormBodyIsURLEncoded(t *testing.T) {
	cases := []struct {
		name string
		send func(s *httpenv.Session) *httpenv.DefaultResponse
		want string
	}{
		{
			// A chain of FormField calls adds all fields to 1 form body.
			name: "FormField",
			send: func(s *httpenv.Session) *httpenv.DefaultResponse {
				return s.App.POST("/submit").FormField("name", "alice").FormField("age", "30").Expect()
			},
			want: "age=30&name=alice",
		},
		{
			name: "FormData",
			send: func(s *httpenv.Session) *httpenv.DefaultResponse {
				return s.App.Send(httpenv.NewRequest().POST("/submit").FormData(url.Values{
					"name": {"alice"},
					"age":  {"30"},
				})).Expect()
			},
			want: "age=30&name=alice",
		},
		{
			// FormField reads Content-Type to decide whether it decodes the
			// existing body. The header name here is in small letters.
			name: "FormField after a lowercase content-type",
			send: func(s *httpenv.Session) *httpenv.DefaultResponse {
				return s.App.Send(httpenv.NewRequest().POST("/submit").
					Header("content-type", "application/x-www-form-urlencoded").
					RawBody([]byte("a=1")).
					FormField("b", "2"),
				).Expect()
			},
			want: "a=1&b=2",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := &requestRecorder{}
			httpenv.Run(t, rec, func(s *httpenv.Session) {
				c.send(s).Status(http.StatusOK)
			})
			if ct := rec.last(t).Header.Get("Content-Type"); ct != "application/x-www-form-urlencoded" {
				t.Errorf("Content-Type = %q, want the form type", ct)
			}
			if rec.body != c.want {
				t.Errorf("body = %q, want %q", rec.body, c.want)
			}
		})
	}
}

func TestRequestBase_ForwardsFormFieldBuilderMethods(t *testing.T) {
	// This test uses the builder methods of the app, not a Request value.
	rec := &requestRecorder{}
	httpenv.Run(t, rec, func(s *httpenv.Session) {
		s.App.POST("/users/{id}").
			PathParam("id", "7").
			BasicAuth("bob", "pw").
			Cookie("sid", "xyz").
			QueryString("page=2").
			QueryParams(map[string]string{"sort": "asc"}).
			FormField("field", "v").
			Expect().Status(http.StatusOK)
	})
	got := rec.last(t)
	if got.URL.Path != "/users/7" {
		t.Errorf("path = %q, want /users/7", got.URL.Path)
	}
	if user, pass, _ := got.BasicAuth(); user != "bob" || pass != "pw" {
		t.Errorf("basic auth = %s/%s, want bob/pw", user, pass)
	}
	if c, _ := got.Cookie("sid"); c == nil || c.Value != "xyz" {
		t.Errorf("cookie sid = %v, want xyz", c)
	}
	if q := got.URL.Query(); q.Get("page") != "2" || q.Get("sort") != "asc" {
		t.Errorf("query = %v, want page=2 and sort=asc", q)
	}
	if rec.body != "field=v" {
		t.Errorf("body = %q, want field=v", rec.body)
	}
}

func TestRequestBase_ForwardsFormData(t *testing.T) {
	// This test uses the builder methods of the app, not a Request value.
	rec := &requestRecorder{}
	httpenv.Run(t, rec, func(s *httpenv.Session) {
		s.App.POST("/submit").FormData(url.Values{"name": {"bob"}}).Expect().Status(http.StatusOK)
	})
	if got := rec.last(t); got.FormValue("name") != "bob" {
		t.Errorf("form field name = %q, want bob", got.FormValue("name"))
	}
}

func TestRequestBase_ForwardsMultipartForm(t *testing.T) {
	// This test uses the builder methods of the app, not a Request value.
	rec := &requestRecorder{}
	httpenv.Run(t, rec, func(s *httpenv.Session) {
		s.App.POST("/upload").MultipartForm(
			httpenv.Field("name", "alice"),
			httpenv.FileField("avatar", "photo.png", []byte("png-bytes")),
		).Expect().Status(http.StatusOK)
	})
	got := rec.last(t)
	if err := got.ParseMultipartForm(10 << 20); err != nil {
		t.Fatalf("parse multipart form: %v", err)
	}
	if got.FormValue("name") != "alice" {
		t.Errorf("field name = %q, want alice", got.FormValue("name"))
	}
	if fh := got.MultipartForm.File["avatar"]; len(fh) == 0 || fh[0].Filename != "photo.png" {
		t.Errorf("avatar file = %v, want photo.png", fh)
	}
}

func TestRequest_MultipartFormSendsFieldsAndFiles(t *testing.T) {
	rec := &requestRecorder{}
	httpenv.Run(t, rec, func(s *httpenv.Session) {
		s.App.Send(httpenv.NewRequest().POST("/upload").MultipartForm(
			httpenv.Field("name", "alice"),
			httpenv.Field("description", "profile photo"),
			httpenv.FileField("avatar", "photo.png", []byte("png-bytes")),
			httpenv.FileFieldWithType("document", "report.pdf", []byte("pdf-bytes"), "application/pdf"),
		)).Expect().Status(http.StatusOK)
	})

	got := rec.last(t)
	if err := got.ParseMultipartForm(10 << 20); err != nil {
		t.Fatalf("parse multipart form: %v", err)
	}
	if got.FormValue("name") != "alice" || got.FormValue("description") != "profile photo" {
		t.Errorf("fields = %v", got.MultipartForm.Value)
	}

	files := []struct{ field, filename, contentType, content string }{
		{"avatar", "photo.png", "", "png-bytes"},
		{"document", "report.pdf", "application/pdf", "pdf-bytes"},
	}
	for _, want := range files {
		fhs := got.MultipartForm.File[want.field]
		if len(fhs) != 1 {
			t.Errorf("field %s has %d files, want 1", want.field, len(fhs))
			continue
		}
		fh := fhs[0]
		if fh.Filename != want.filename {
			t.Errorf("field %s: filename = %q, want %q", want.field, fh.Filename, want.filename)
		}
		if want.contentType != "" && fh.Header.Get("Content-Type") != want.contentType {
			t.Errorf(
				"field %s: Content-Type = %q, want %q",
				want.field,
				fh.Header.Get("Content-Type"),
				want.contentType,
			)
		}
		f, err := fh.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(f)
		f.Close()
		if string(data) != want.content {
			t.Errorf("field %s: content = %q, want %q", want.field, data, want.content)
		}
	}
}

func TestRequest_WithMethodSendsCustomMethod(t *testing.T) {
	var seen []string
	mux := http.NewServeMux()
	mux.HandleFunc("/cache/users", func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method)
		w.WriteHeader(http.StatusNoContent)
	})
	httpenv.Run(t, mux, func(s *httpenv.Session) {
		tpl := s.Request().WithMethod("PURGE", "/cache/users")
		if tpl.Method() != "PURGE" {
			t.Errorf("Method() = %q, want PURGE", tpl.Method())
		}
		s.App.Send(tpl).Expect().Status(http.StatusNoContent)
		s.App.WithMethod("PROPFIND", "/cache/users").Expect().Status(http.StatusNoContent)
	})
	if want := []string{"PURGE", "PROPFIND"}; !slices.Equal(seen, want) {
		t.Errorf("server saw methods %v, want %v", seen, want)
	}
}

// uploadEcho answers with the request body, the Content-Length, and the
// TransferEncoding, so a test can see how the client sent the body.
func uploadEcho() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /upload", func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{
			"body":     string(body),
			"length":   r.ContentLength,
			"encoding": r.TransferEncoding,
		})
	})
	return mux
}

type uploadResult struct {
	Body     string   `json:"body"`
	Length   int64    `json:"length"`
	Encoding []string `json:"encoding"`
}

func TestRequest_BodyStreamOpensBodyForEachSend(t *testing.T) {
	var opens int
	tpl := httpenv.NewRequest().POST("/upload").BodyStream(func() (io.Reader, error) {
		opens++
		return strings.NewReader("streamed"), nil
	})
	if tpl.BodyBytes() != nil || !tpl.StreamsBody() {
		t.Errorf("BodyBytes() = %v, StreamsBody() = %v, want nil and true", tpl.BodyBytes(), tpl.StreamsBody())
	}

	httpenv.Run(t, uploadEcho(), func(s *httpenv.Session) {
		for range 2 {
			var got uploadResult
			s.App.Send(tpl).Expect().Status(http.StatusOK).As(&got)
			if got.Body != "streamed" {
				t.Errorf("server read %q, want %q", got.Body, "streamed")
			}
			// A strings.Reader has a known length, so the client sets
			// Content-Length.
			if got.Length != int64(len("streamed")) {
				t.Errorf("Content-Length = %d, want %d", got.Length, len("streamed"))
			}
		}
	})
	if opens != 2 {
		t.Errorf("open called %d times, want 2", opens)
	}
}

func TestRequest_BodyStreamOfUnknownLengthIsChunked(t *testing.T) {
	// The client cannot find the length of this reader. If the test gives no
	// size, the client sends the body chunked.
	open := func() (io.Reader, error) {
		return io.NopCloser(strings.NewReader("chunks")), nil
	}
	httpenv.Run(t, uploadEcho(), func(s *httpenv.Session) {
		var got uploadResult
		s.App.POST("/upload").BodyStream(open).Expect().Status(http.StatusOK).As(&got)
		if got.Body != "chunks" || got.Length != -1 || !slices.Equal(got.Encoding, []string{"chunked"}) {
			t.Errorf("chunked upload arrived as %+v", got)
		}

		got = uploadResult{}
		s.App.POST("/upload").BodyStream(open, int64(len("chunks"))).Expect().Status(http.StatusOK).As(&got)
		if got.Body != "chunks" || got.Length != int64(len("chunks")) || len(got.Encoding) != 0 {
			t.Errorf("sized upload arrived as %+v", got)
		}
	})
}

func TestRequest_BodyStreamReadsFromPipe(t *testing.T) {
	httpenv.Run(t, uploadEcho(), func(s *httpenv.Session) {
		pr, pw := io.Pipe()
		go func() {
			defer pw.Close()
			for _, chunk := range []string{"first ", "second"} {
				_, _ = io.WriteString(pw, chunk)
			}
		}()
		var got uploadResult
		s.App.POST("/upload").
			BodyStream(func() (io.Reader, error) { return pr, nil }).
			Expect().Status(http.StatusOK).As(&got)
		if got.Body != "first second" {
			t.Errorf("server read %q, want %q", got.Body, "first second")
		}
	})
}

func TestRequest_BodyStreamAndRawBodyReplaceEachOther(t *testing.T) {
	open := func() (io.Reader, error) { return strings.NewReader("stream"), nil }
	req := httpenv.NewRequest().POST("/upload").BodyStream(open).RawBody([]byte("bytes"))
	if req.StreamsBody() || string(req.BodyBytes()) != "bytes" {
		t.Errorf("RawBody after BodyStream: StreamsBody() = %v, BodyBytes() = %q", req.StreamsBody(), req.BodyBytes())
	}
	req = req.BodyStream(open)
	if !req.StreamsBody() || req.BodyBytes() != nil {
		t.Errorf("BodyStream after RawBody: StreamsBody() = %v, BodyBytes() = %q", req.StreamsBody(), req.BodyBytes())
	}
}

func TestRequest_BodyStreamIsMarkedInFailureDump(t *testing.T) {
	_, out := dokimetest.FailedOutput(func(t *testing.T) {
		httpenv.Run(t, uploadEcho(), func(s *httpenv.Session) {
			s.App.POST("/upload").
				BodyStream(func() (io.Reader, error) { return strings.NewReader("x"), nil }).
				Expect().Status(http.StatusTeapot)
		})
	})
	if !strings.Contains(out, "body:     (streaming)") {
		t.Errorf("failure dump does not mark the streaming request body:\n%s", out)
	}
}

func TestRequestBase_WithAppliesFunctionsInOrder(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /test", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(r.Header.Get("X-A") + r.Header.Get("X-B") + r.URL.RawQuery))
	})
	withA := func(r httpenv.Request) httpenv.Request { return r.Header("X-A", "a") }
	// The second function runs after the first function, so its X-A value wins.
	withB := func(r httpenv.Request) httpenv.Request {
		return r.Header("X-A", "b").Header("X-B", "b").Query("q", "1")
	}
	httpenv.Run(t, mux, func(s *httpenv.Session) {
		got := s.App.GET("/test").With(withA, withB).Expect().Status(http.StatusOK).String()
		if got != "bbq=1" {
			t.Errorf("body = %q, want %q", got, "bbq=1")
		}
		if empty := s.App.GET("/test").With().Expect().Status(http.StatusOK).String(); empty != "" {
			t.Errorf("body = %q, want empty", empty)
		}
	})
}

func TestRequest_InvalidInputFailsTest(t *testing.T) {
	cases := []struct {
		name  string
		build func(s *httpenv.Session)
		want  string
	}{
		{
			name:  "WithMethod with an invalid token",
			build: func(s *httpenv.Session) { s.App.WithMethod("NOT A TOKEN", "/x").Expect() },
			want:  `invalid method "NOT A TOKEN"`,
		},
		{
			name:  "BodyStream with a nil open function",
			build: func(s *httpenv.Session) { s.App.POST("/upload").BodyStream(nil).Expect() },
			want:  "BodyStream: open function must not be nil",
		},
		{
			name: "BodyStream open error",
			build: func(s *httpenv.Session) {
				s.App.POST("/upload").BodyStream(func() (io.Reader, error) { return nil, errors.New("boom") }).Expect()
			},
			want: "open body stream: boom",
		},
		{
			name: "BodyStream nil reader",
			build: func(s *httpenv.Session) {
				s.App.POST("/upload").BodyStream(func() (io.Reader, error) {
					return nil, nil //nolint:nilnil // The test needs nil, nil.
				}).Expect()
			},
			want: "BodyStream open returned a nil reader",
		},
		{
			name:  "With a nil function",
			build: func(s *httpenv.Session) { s.App.GET("/test").With(nil).Expect() },
			want:  "With: function must not be nil",
		},
		{
			name:  "Cookie with an invalid name",
			build: func(s *httpenv.Session) { s.App.GET("/test").Cookie("bad name", "v").Cookie("ok", "1").Expect() },
			want:  `Cookie "bad name"`,
		},
		{
			name: "Headers with 2 keys for one header",
			build: func(s *httpenv.Session) {
				s.App.GET("/test").Headers(map[string]string{"x-id": "1", "X-Id": "2"}).Expect()
			},
			want: `Headers: the keys "X-Id" and "x-id" name the same header X-Id`,
		},
		{
			name:  "path without a value for a parameter",
			build: func(s *httpenv.Session) { s.App.GET("/users/{id}").Expect() },
			want:  `the path "/users/{id}" has no value for {id}`,
		},
		{
			name: "PathParam without a part in the path",
			build: func(s *httpenv.Session) {
				s.App.GET("/users/{id}").PathParam("id", "1").PathParam("di", "2").Expect()
			},
			want: `PathParam "di": the path "/users/{id}" has no {di} part`,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sent, continued := false, false
			h := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { sent = true })
			failed, output := dokimetest.FailedOutput(func(t *testing.T) {
				httpenv.Run(t, h, func(s *httpenv.Session) {
					c.build(s)
					continued = true
				})
			})
			if !failed || !strings.Contains(output, c.want) {
				t.Errorf("failed = %v, want output with %q:\n%s", failed, c.want, output)
			}
			if sent {
				t.Error("dokime sent the request")
			}
			if continued {
				t.Error("the test continued after the send")
			}
		})
	}
}

func TestRequest_BracesInQueryAreNotPathParams(t *testing.T) {
	rec := &requestRecorder{}
	httpenv.Run(t, rec, func(s *httpenv.Session) {
		s.App.GET("/search?filter={x}").Expect().Status(http.StatusOK)
	})
	if got := rec.last(t).URL.Query().Get("filter"); got != "{x}" {
		t.Errorf("filter = %q, want {x}", got)
	}
}

func TestRequest_QueryKeepsPathPairs(t *testing.T) {
	// The query pairs of the path keep their order and form, also a pair with a
	// ";" or without a value. A builder parameter replaces only the pairs of the
	// path with its own name.
	for _, tc := range []struct {
		req  httpenv.Request
		want string
	}{
		{httpenv.NewRequest().GET("/search?filter=a;b").Query("page", "2"), "/search?filter=a;b&page=2"},
		{httpenv.NewRequest().GET("/s?z=1&flag&a=%2F").Query("page", "2"), "/s?z=1&flag&a=%2F&page=2"},
		{httpenv.NewRequest().GET("/s?tag=x&keep=1&tag=y").Query("tag", "a", "b"), "/s?keep=1&tag=a&tag=b"},
		// Query without a value removes only a builder parameter, not the path pair.
		{httpenv.NewRequest().GET("/s?tag=x&keep=1").Query("tag"), "/s?tag=x&keep=1"},
	} {
		got, err := tc.req.Path()
		if err != nil {
			t.Fatal(err)
		}
		if got != tc.want {
			t.Errorf("Path() = %q, want %q", got, tc.want)
		}
	}
}

func TestRequest_KeyedMethodsReplace(t *testing.T) {
	// A call replaces the values of that key. More than 1 value sends the key
	// more than once. No value removes the key.
	type seen struct {
		Accept []string
		Trace  []string
		Cookie string
		Query  string
		Form   string
	}
	var got seen
	mux := http.NewServeMux()
	mux.HandleFunc("POST /echo", func(_ http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got = seen{
			Accept: r.Header.Values("Accept"),
			Trace:  r.Header.Values("X-Trace"),
			Cookie: r.Header.Get("Cookie"),
			Query:  r.URL.RawQuery,
			Form:   string(body),
		}
	})

	tpl := httpenv.NewRequest().
		Header("X-Trace", "on").
		Header("Accept", "text/html").
		Query("page", "1").
		Query("drop", "x").
		Cookie("sid", "old").
		Cookie("theme", "dark").
		FormField("a", "1").
		FormField("gone", "x")

	httpenv.Run(t, mux, func(s *httpenv.Session) {
		s.App.Send(tpl.POST("/echo?page=0&keep=1")).
			Header("X-Trace").
			Header("accept", "application/json", "text/plain").
			Query("page", "2", "3").
			Query("drop").
			Cookie("sid", "new").
			FormField("a", "2", "3").
			FormField("gone").
			Expect().Status(http.StatusOK)
	})

	want := seen{
		Accept: []string{"application/json", "text/plain"},
		Trace:  nil,
		Cookie: "theme=dark; sid=new",
		Query:  "keep=1&page=2&page=3",
		Form:   "a=2&a=3",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("server saw\n%+v\nwant\n%+v", got, want)
	}

	if path, _ := tpl.GET("/x").Path(); path != "/x?drop=x&page=1" {
		t.Errorf("template path = %q", path)
	}
}

func TestRequest_PathParamEscapesValueInAnyOrder(t *testing.T) {
	var gotPath string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /users/{id}/posts/{slug}", func(_ http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.EscapedPath()
	})
	tpl := httpenv.NewRequest().PathParam("id", "42")
	httpenv.Run(t, mux, func(s *httpenv.Session) {
		s.App.Send(tpl.GET("/users/{id}/posts/{slug}")).PathParam("slug", "a/b").Expect().Status(http.StatusOK)
	})
	if gotPath != "/users/42/posts/a%2Fb" {
		t.Errorf("path = %q", gotPath)
	}
}

func TestRequestCookieKeepsCookiesOfEveryCookieHeaderValue(t *testing.T) {
	// Header sends the Cookie header once for each value. Cookie adds 1 more
	// cookie and replaces only a cookie with the same name, so the cookies of
	// the second header value stay.
	var got []string
	h := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = got[:0]
		for _, c := range r.Cookies() {
			got = append(got, c.Name+"="+c.Value)
		}
	})
	httpenv.Run(t, h, func(s *httpenv.Session) {
		s.App.GET("/").
			Header("Cookie", "a=1", "b=2").
			Cookie("c", "3").
			Expect().Status(http.StatusOK)
	})
	slices.Sort(got)
	if want := []string{"a=1", "b=2", "c=3"}; !slices.Equal(got, want) {
		t.Errorf("cookies at the handler = %q, want %q", got, want)
	}
}

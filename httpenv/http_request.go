package httpenv

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// Request is an HTTP request that the test sends to the application. A Request
// is an immutable value, so you can reuse it as a template across tests. Every
// builder method returns a new Request.
//
// A builder method that takes a key replaces the values that the request has
// for that key.
type Request struct {
	method    string
	path      string
	host      string
	bodyBytes []byte
	// sent is the copy of the body of a recorded outbound request, or nil.
	// It takes the place of bodyBytes.
	sent *sentBody
	// bodyOpen is nil for a buffered body. bodySize is -1 if the test gave no
	// length.
	bodyOpen   func() (io.Reader, error)
	bodySize   int64
	headers    http.Header
	params     url.Values
	pathParams map[string]string
	err        error // The deferred error from the builder methods.
}

// NewRequest creates an empty request template. To bind the request into a
// builder, use [AppOf.Send].
func NewRequest() Request { return Request{} }

// GET returns a copy of the request with method GET and the given path.
func (r Request) GET(path string) Request {
	r.method, r.path = "GET", path
	return r
}

// POST returns a copy of the request with method POST and the given path.
func (r Request) POST(path string) Request {
	r.method, r.path = "POST", path
	return r
}

// PUT returns a copy of the request with method PUT and the given path.
func (r Request) PUT(path string) Request {
	r.method, r.path = "PUT", path
	return r
}

// PATCH returns a copy of the request with method PATCH and the given path.
func (r Request) PATCH(path string) Request {
	r.method, r.path = "PATCH", path
	return r
}

// DELETE returns a copy of the request with method DELETE and the given path.
func (r Request) DELETE(path string) Request {
	r.method, r.path = "DELETE", path
	return r
}

// HEAD returns a copy of the request with method HEAD and the given path.
func (r Request) HEAD(path string) Request {
	r.method, r.path = "HEAD", path
	return r
}

// OPTIONS returns a copy of the request with method OPTIONS and the given
// path.
func (r Request) OPTIONS(path string) Request {
	r.method, r.path = "OPTIONS", path
	return r
}

// WithMethod returns a copy of the request with the given method and path. If
// the method token is invalid, the test fails when the app builds the request.
func (r Request) WithMethod(method, path string) Request {
	r.method, r.path = method, path
	return r
}

// Header returns a copy of the request with the given header set to the given
// values. The values replace all values that the request has for this header.
// With more than 1 value, the request sends the header once for each value.
// Without a value, Header removes the header.
func (r Request) Header(key string, values ...string) Request {
	h := copyHeader(r.headers, 1)
	key = textproto.CanonicalMIMEHeaderKey(key)
	if len(values) == 0 {
		delete(h, key)
	} else {
		h[key] = slices.Clone(values)
	}
	r.headers = h
	return r
}

// Headers returns a copy of the request with all given headers set. A given
// header overrides a header with the same name. If 2 keys of the map name the
// same header, for example "x-id" and "X-Id", the test fails when the app
// builds the request.
func (r Request) Headers(m map[string]string) Request {
	h := copyHeader(r.headers, len(m))
	given := make(map[string]string, len(m))
	for _, k := range slices.Sorted(maps.Keys(m)) {
		ck := textproto.CanonicalMIMEHeaderKey(k)
		if prev, ok := given[ck]; ok {
			r.err = errors.Join(
				r.err,
				fmt.Errorf("httpenv: Headers: the keys %q and %q name the same header %s", prev, k, ck),
			)
			continue
		}
		given[ck] = k
		h[ck] = []string{m[k]}
	}
	r.headers = h
	return r
}

// JSON returns a copy of the request with a JSON body and with Content-Type
// set to application/json. JSON encodes the given value into the body.
func (r Request) JSON(v any) Request {
	data, err := json.Marshal(v)
	if err != nil {
		r.err = errors.Join(r.err, fmt.Errorf("httpenv: JSON marshal failed: %w", err))
		return r
	}
	return r.Header("Content-Type", "application/json").RawBody(data)
}

// Body returns a copy of the request with a body from the given value.
// Without a marshaller, Body sends a string or a []byte as it is and encodes
// every other value with [json.Marshal]. With a marshaller, Body encodes every
// value with it. Body does not set Content-Type. For a JSON body with
// Content-Type, use [Request.JSON].
func (r Request) Body(v any, marshaller ...func(any) ([]byte, error)) Request {
	if len(marshaller) == 0 {
		switch b := v.(type) {
		case string:
			return r.RawBody([]byte(b))
		case []byte:
			return r.RawBody(b)
		}
	}
	m := json.Marshal
	if len(marshaller) > 0 {
		m = marshaller[0]
	}
	data, err := m(v)
	if err != nil {
		r.err = errors.Join(r.err, fmt.Errorf("httpenv: Body marshal failed: %w", err))
		return r
	}
	return r.RawBody(data)
}

// RawBody returns a copy of the request with the given bytes as the body.
// RawBody does not set Content-Type. RawBody replaces a stream body from an
// earlier [Request.BodyStream] call.
func (r Request) RawBody(data []byte) Request {
	r.bodyBytes = data
	r.sent = nil
	r.bodyOpen = nil
	r.bodySize = 0
	return r
}

// BodyStream returns a copy of the request with a stream body. The open
// function runs once per send and once per redirect. When the send completes,
// the send closes a reader that is also an [io.Closer]. Without a size, the
// send uses chunked encoding for the body. For a stream body,
// [Request.BodyBytes] returns nil.
func (r Request) BodyStream(open func() (io.Reader, error), size ...int64) Request {
	if open == nil {
		r.err = errors.Join(r.err, errors.New("httpenv: BodyStream: open function must not be nil"))
		return r
	}
	r.bodyBytes = nil
	r.sent = nil
	r.bodyOpen = open
	r.bodySize = -1
	if len(size) > 0 {
		r.bodySize = size[0]
	}
	return r
}

// Text returns a copy of the request with the given string as the body. Text
// sets Content-Type to "text/plain; charset=utf-8".
func (r Request) Text(s string) Request {
	return r.Header("Content-Type", "text/plain; charset=utf-8").RawBody([]byte(s))
}

// Cookie returns a copy of the request with the given cookie in the Cookie
// header. The cookie replaces a cookie with the same name that the request
// already has. If the name or the value is invalid for a cookie, the send
// fails the test and stops it.
func (r Request) Cookie(name, value string) Request {
	//nolint:gosec,exhaustruct // http.Cookie.Secure, HttpOnly, and SameSite are for responses.
	ck := &http.Cookie{Name: name, Value: value}
	if err := ck.Valid(); err != nil {
		r.err = errors.Join(r.err, fmt.Errorf("httpenv: Cookie %q: %w", name, err))
		return r
	}
	var cookies []string
	// A Header call with more than 1 value sends the header once per value.
	for c := range strings.SplitSeq(strings.Join(r.headers.Values("Cookie"), ";"), ";") {
		c = strings.TrimSpace(c)
		if n, _, _ := strings.Cut(c, "="); c == "" || n == name {
			continue
		}
		cookies = append(cookies, c)
	}
	cookies = append(cookies, ck.String())
	return r.Header("Cookie", strings.Join(cookies, "; "))
}

// Cookies returns a copy of the request with each given cookie in the Cookie
// header, as [Request.Cookie] does. The cookies are in the sorted order of
// their names.
func (r Request) Cookies(m map[string]string) Request {
	for _, k := range slices.Sorted(maps.Keys(m)) {
		r = r.Cookie(k, m[k])
	}
	return r
}

// BasicAuth returns a copy of the request with a Basic Authorization header
// that it creates from the given username and password.
func (r Request) BasicAuth(username, password string) Request {
	auth := base64.StdEncoding.EncodeToString([]byte(username + ":" + password))
	return r.Header("Authorization", "Basic "+auth)
}

// Host returns a copy of the request with a new value for the Host header and
// the request authority.
func (r Request) Host(host string) Request {
	r.host = host
	return r
}

// Query returns a copy of the request with the given query parameter set to
// the given values. The values replace all values that the request has for
// this parameter, also the values in the query string of the path. With more
// than 1 value, the request sends the parameter once for each value. Without
// a value, Query removes a parameter that a builder method set.
func (r Request) Query(key string, values ...string) Request {
	p := cloneValues(r.params, 1)
	if len(values) == 0 {
		delete(p, key)
	} else {
		p[key] = slices.Clone(values)
	}
	r.params = p
	return r
}

// cloneValues is [copyHeader] for query parameters.
func cloneValues(v url.Values, extra int) url.Values {
	c := make(url.Values, len(v)+extra)
	maps.Copy(c, v)
	return c
}

// copyHeader returns a copy of the map with room for extra keys. The copies
// share the value slices, because the methods of a Request replace a slice and
// never change it.
func copyHeader(h http.Header, extra int) http.Header {
	c := make(http.Header, len(h)+extra)
	maps.Copy(c, h)
	return c
}

// QueryParams returns a copy of the request with each given parameter set, as
// [Request.Query] does for 1 parameter. An empty slice of values removes the
// parameter. The other parameters stay.
func (r Request) QueryParams[M Values](m M) Request {
	values := valuesOf(m)
	p := cloneValues(r.params, len(values))
	for k, v := range values {
		if len(v) == 0 {
			delete(p, k)
			continue
		}
		p[k] = slices.Clone(v)
	}
	r.params = p
	return r
}

// QueryString returns a copy of the request with the parameters of the given
// query string. Each parameter of the string overrides all values of a
// parameter with the same name.
func (r Request) QueryString(query string) Request {
	parsed, err := url.ParseQuery(query)
	if err != nil {
		r.err = errors.Join(r.err, fmt.Errorf("httpenv: QueryString parse failed: %w", err))
		return r
	}
	p := cloneValues(r.params, len(parsed))
	maps.Copy(p, parsed)
	r.params = p
	return r
}

// PathParam returns a copy of the request with a value for the "{key}" parts
// of the path. The app encodes the value when it sends the request, so you can
// give the value before the path. If the path has a "{key}" part without a
// value, or a value has no "{key}" part, the send fails the test and stops it.
func (r Request) PathParam(key, value string) Request {
	p := make(map[string]string, len(r.pathParams)+1)
	maps.Copy(p, r.pathParams)
	p[key] = value
	r.pathParams = p
	return r
}

var pathPlaceholder = regexp.MustCompile(`\{[^/{}]*\}`)

// FormData returns a copy of the request with a URL-encoded form body and
// Content-Type set to application/x-www-form-urlencoded. The form has the
// given fields only.
func (r Request) FormData[M Values](values M) Request {
	return r.Header("Content-Type", "application/x-www-form-urlencoded").
		RawBody([]byte(valuesOf(values).Encode()))
}

// FormField returns a copy of the request with the given field set in a
// URL-encoded form body. With more than 1 value, the form has the field once
// for each value. Without a value, FormField removes the field. If the
// Content-Type of the request is not application/x-www-form-urlencoded,
// FormField replaces the body.
func (r Request) FormField(key string, values ...string) Request {
	form := url.Values{}
	// Read the body only for a form, because the body of a recorded request
	// can block.
	if r.headers.Get("Content-Type") == "application/x-www-form-urlencoded" {
		if body := r.body(); len(body) > 0 {
			parsed, err := url.ParseQuery(string(body))
			if err != nil {
				r.err = errors.Join(r.err, fmt.Errorf("httpenv: FormField parse failed: %w", err))
				return r
			}
			form = parsed
		}
	}
	if len(values) == 0 {
		delete(form, key)
	} else {
		form[key] = slices.Clone(values)
	}
	return r.FormData(form)
}

// MultipartForm returns a copy of the request with a multipart/form-data body
// that it creates from the given fields.
func (r Request) MultipartForm(fields ...MultipartField) Request {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)

	for _, f := range fields {
		h := make(textproto.MIMEHeader)
		var (
			part io.Writer
			err  error
		)
		if f.Filename != "" {
			h.Set("Content-Disposition", multipart.FileContentDisposition(f.Name, f.Filename))
			if f.ContentType != "" {
				h.Set("Content-Type", f.ContentType)
			}
			part, err = w.CreatePart(h)
		} else {
			part, err = w.CreateFormField(f.Name)
		}
		if err != nil {
			r.err = errors.Join(r.err, fmt.Errorf("httpenv: multipart CreatePart failed: %w", err))
			continue
		}
		if _, err = part.Write(f.Content); err != nil {
			r.err = errors.Join(r.err, fmt.Errorf("httpenv: multipart file write failed: %w", err))
		}
	}

	if err := w.Close(); err != nil {
		r.err = errors.Join(r.err, fmt.Errorf("httpenv: multipart close failed: %w", err))
	}

	return r.Header("Content-Type", w.FormDataContentType()).RawBody(buf.Bytes())
}

// Method returns the HTTP method of the request.
func (r Request) Method() string { return r.method }

// MultipartField is a field of a multipart form.
type MultipartField struct {
	// Name is the name of the form field.
	Name string
	// Content is the value of the field, or the file bytes for a file field.
	Content []byte
	// Filename is the file name of the part. If Filename is not empty, the
	// field is a file field.
	Filename string
	// ContentType is the Content-Type of a file field. If ContentType is
	// empty, the part has no Content-Type header.
	ContentType string
}

// Field creates a value MultipartField with the given name and value.
func Field(name, value string) MultipartField {
	return MultipartField{Name: name, Content: []byte(value)}
}

// FileField creates a file MultipartField with the given name, file name, and
// bytes. The default Content-Type is application/octet-stream.
func FileField(name, filename string, content []byte) MultipartField {
	return FileFieldWithType(name, filename, content, "application/octet-stream")
}

// FileFieldWithType creates a file MultipartField with the given Content-Type.
func FileFieldWithType(name, filename string, content []byte, contentType string) MultipartField {
	return MultipartField{Name: name, Filename: filename, Content: content, ContentType: contentType}
}

// BodyBytes returns the bytes of the request body. It returns nil for a
// request without a body and for a stream body from [Request.BodyStream].
//
// For the request of an [HTTPCall], BodyBytes waits for a reader to reach EOF
// or for all request bodies to end, not for the response.
func (r Request) BodyBytes() []byte { return r.body() }

// StreamsBody reports whether the body is a stream body from
// [Request.BodyStream].
func (r Request) StreamsBody() bool { return r.bodyOpen != nil }

// Path returns the full path, with the values from [Request.PathParam] and the
// query parameters.
func (r Request) Path() (string, error) {
	return r.pathWithQuery(r.resolvedPath())
}

// resolvedPath returns the path with the values from [Request.PathParam].
func (r Request) resolvedPath() string {
	path := r.path
	for k, v := range r.pathParams {
		path = strings.ReplaceAll(path, "{"+k+"}", url.PathEscape(v))
	}
	return path
}

// checkPathParams returns an error if the path has a "{key}" part without a
// value, or if a value from [Request.PathParam] has no "{key}" part.
func (r Request) checkPathParams(resolved string) error {
	if len(r.pathParams) == 0 && !strings.Contains(r.path, "{") {
		return nil
	}
	var errs []error
	for _, k := range slices.Sorted(maps.Keys(r.pathParams)) {
		if !strings.Contains(r.path, "{"+k+"}") {
			errs = append(errs, fmt.Errorf("httpenv: PathParam %q: the path %q has no {%s} part", k, r.path, k))
		}
	}
	// A "{" in the query string is not a part of the path.
	path, _, _ := strings.Cut(resolved, "?")
	if m := pathPlaceholder.FindString(path); m != "" {
		errs = append(errs, fmt.Errorf("httpenv: the path %q has no value for %s: use PathParam", r.path, m))
	}
	return errors.Join(errs...)
}

func (r Request) body() []byte {
	if r.sent != nil {
		return r.sent.wait()
	}
	return r.bodyBytes
}

// pathWithQuery is [Request.Path] for a resolved path.
func (r Request) pathWithQuery(path string) (string, error) {
	if len(r.params) == 0 {
		return path, nil
	}
	u, err := url.Parse(path)
	if err != nil {
		return path, fmt.Errorf("httpenv: url parse failed: %w", err)
	}
	// Keep each pair of the path as the test wrote it. These parts stay:
	//   - the order
	//   - the encoding
	//   - a pair without "="
	//   - a ";" in a value
	// url.Values changes all of them. Only the pairs of a parameter that a
	// builder method set go away, because the builder values replace them.
	var kept []string
	for pair := range strings.SplitSeq(u.RawQuery, "&") {
		if pair == "" {
			continue
		}
		key, _, _ := strings.Cut(pair, "=")
		if unescaped, unescErr := url.QueryUnescape(key); unescErr == nil {
			key = unescaped
		}
		if _, replaced := r.params[key]; !replaced {
			kept = append(kept, pair)
		}
	}
	if added := r.params.Encode(); added != "" {
		kept = append(kept, added)
	}
	u.RawQuery = strings.Join(kept, "&")
	return u.String(), nil
}

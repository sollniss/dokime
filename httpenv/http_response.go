package httpenv

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/assertion"
)

// Response is the record of a completed request: an immutable snapshot with
// the full body and the test handle. Hooks and interceptors receive this
// value. Response has no assertions. The assertions are on [ResponseBase].
//
// Use a Response only through its pointer. Do not copy the value, because a
// Response holds the values of [assertion.Payload.Cached].
type Response struct {
	assertion.Payload

	// Request is the [Request] value that the client sent to get this
	// response. The complete [http.Request] is in Raw.Request.
	Request Request
	// Raw is the completed [http.Response]. Its body is already in Body.
	Raw *http.Response

	// renderer is the failure renderer of the app. If renderer is nil, the
	// response uses [defaultFailureRenderer].
	renderer FailureRenderer
	// streaming is true if the value belongs to a [StreamResponse] and the body
	// is not complete.
	streaming bool
	// upgraded is true for the value of an [Upgraded] after the server
	// switched protocols. Then Body holds the transcript of the connection.
	upgraded bool
	// cut tells for the view of a recorded outbound call why the client hung
	// up before the end of the response body.
	cut cutReason
	// cutErr is the error that ended the body, for cutError.
	cutErr error
	// call is true for the view of a recorded outbound call. Then the headers
	// of Request are the headers at the time of the call, because the
	// application can change Raw.Request after the call.
	call bool
	// span is the span of the send that got this response, or nil.
	span *dokime.Span
	// serverAt is true for a response of an app of [ServerAt].
	serverAt bool
}

// Streaming reports whether the body is not complete. Then Body holds only the
// bytes that the test read so far. The value of a [StreamResponse] has this
// state until the body is complete. Of the hooks and the interceptor steps,
// only [SendSteps.OnHeaders] can get a value with this state.
func (r *Response) Streaming() bool { return r.streaming }

// Upgraded reports whether the server switched protocols for the request.
// Then Body holds the transcript of the connection: the bytes that the test
// sent, after ">>", and the bytes that the test received, after "<<".
func (r *Response) Upgraded() bool { return r.upgraded }

// newHeadResponse creates the value of a send when the head of the response
// arrives. It does not read the response body.
func newHeadResponse(t dokime.TestingT, req Request, res *http.Response, renderer FailureRenderer) *Response {
	r := &Response{
		T:        t,
		Request:  req,
		Raw:      res,
		renderer: renderer,
	}
	r.setStreaming(true)
	return r
}

// String returns the response body as a string.
func (r *Response) String() string {
	return string(r.Body)
}

// setStreaming sets the stream state of the response. A body that is not
// complete is partial, so [assertion.Payload.Cached] keeps nothing.
func (r *Response) setStreaming(v bool) {
	r.streaming = v
	r.Partial = r.streaming || r.upgraded
}

// setUpgraded marks the response of a protocol upgrade. The transcript of the
// connection changes, so the body is partial.
func (r *Response) setUpgraded() {
	r.streaming = false
	r.upgraded = true
	r.Partial = true
}

// maxPresize is the largest Content-Length for which readBody allocates the
// buffer before it reads, so a wrong Content-Length cannot cause a large
// allocation.
const maxPresize = 1 << 20

// readBody reads the full body of res, as [io.ReadAll] does. A body with a
// known length needs 1 allocation.
func readBody(res *http.Response) ([]byte, error) {
	if res.Body == http.NoBody {
		return []byte{}, nil
	}
	n := res.ContentLength
	if n <= 0 || n > maxPresize {
		return io.ReadAll(res.Body)
	}
	// The extra byte lets the last read see [io.EOF] without a new buffer.
	b := make([]byte, 0, n+1)
	for {
		m, err := res.Body.Read(b[len(b):cap(b)])
		b = b[:len(b)+m]
		if err != nil {
			if errors.Is(err, io.EOF) {
				err = nil
			}
			return b, err
		}
		if len(b) == cap(b) {
			// The body is longer than its Content-Length.
			b = append(b, 0)[:len(b)]
		}
	}
}

// readFullBody reads the full body into Body and closes it.
func (r *Response) readFullBody() {
	t := r.T
	t.Helper()
	b, err := readBody(r.Raw)
	if cerr := r.Raw.Body.Close(); cerr != nil {
		t.Logf("httpenv: close response body: %s", cerr.Error())
	}
	if err != nil {
		t.Fatalf("httpenv: read response body: %s", err.Error())
	}
	r.Body = b
	r.setStreaming(false)
}

// FailureRenderer renders the data of a failed request as the failure output.
// The [assertion.Chain] of the assertion appends the failure output to the
// failure message, after the message of the assertion.
type FailureRenderer interface {
	Render(req Request, resp *Response) string
}

// FailureRendererFunc creates a [FailureRenderer] from a function.
type FailureRendererFunc func(req Request, resp *Response) string

// Render calls the function.
func (f FailureRendererFunc) Render(req Request, resp *Response) string { return f(req, resp) }

const maxDumpBody = 2048

// dumpIndent is the indent of the lines of the dump after the first line of
// a body. It has the width of the labels, such as "body:     ".
const dumpIndent = "          "

// responseDetail gives a [Response] to a [assertion.Chain] as its
// [dokime.CallDetail]. The type has the size of a pointer, so its conversion
// into the interface allocates nothing. The chain reads the response at the
// time of the failure, so a stream shows the body that arrived until then.
type responseDetail struct{ r *Response }

// DescribeDetail implements [dokime.CallDetail].
func (d responseDetail) DescribeDetail(bool) string { return d.r.dumpForFailure() }

func detailOf(r *Response) dokime.CallDetail {
	if r == nil {
		return nil
	}
	return responseDetail{r: r}
}

// dumpForFailure creates the failure output that the assertion chain appends
// to assertion failure messages. If there was no request, the result is the empty string.
func (r *Response) dumpForFailure() string {
	if r == nil || r.Raw == nil {
		return ""
	}
	if r.renderer != nil {
		return r.renderer.Render(r.Request, r)
	}
	return defaultFailureRenderer{}.Render(r.Request, r)
}

// defaultFailureRenderer is the default [FailureRenderer]. It renders the
// request and the response with their headers and bodies.
type defaultFailureRenderer struct{}

func (defaultFailureRenderer) Render(req Request, r *Response) string {
	var sb strings.Builder
	sb.WriteString("\n--- failed exchange ---\n")

	// For a send of the test, the line and the headers come from Raw.Request,
	// so that the changes of the hooks show. A recorded call keeps the line and
	// the headers of the [Request] value, because the application can change
	// Raw.Request after the call.
	if sent := firstRequest(r.Raw); !r.call && sent != nil && sent.URL != nil {
		sb.WriteString("request:  ")
		sb.WriteString(sent.Method)
		sb.WriteByte(' ')
		sb.WriteString(sent.URL.RequestURI())
		sb.WriteByte('\n')
	} else if path, err := req.Path(); err == nil && req.Method() != "" {
		sb.WriteString("request:  ")
		sb.WriteString(req.Method())
		sb.WriteByte(' ')
		sb.WriteString(path)
		sb.WriteByte('\n')
	}
	switch {
	case r.call:
		writeDumpHeaders(&sb, req.headers)
	case firstRequest(r.Raw) != nil:
		writeDumpHeaders(&sb, firstRequest(r.Raw).Header)
	}
	// The failure output must not block, so it shows only the part of the
	// body of a recorded request that the egress copied so far.
	body, whole := req.bodyBytes, true
	if req.sent != nil {
		body, whole = req.sent.soFar()
	}
	switch {
	case len(body) > 0:
		writeDumpBody(&sb, body)
		sb.WriteByte('\n')
		if !whole {
			sb.WriteString("          (streaming, the application still sends the body)\n")
		}
	case req.StreamsBody() || !whole:
		sb.WriteString("body:     (streaming)\n")
	}

	sb.WriteString("response: ")
	sb.WriteString(r.Raw.Status)
	sb.WriteByte('\n')
	writeDumpHeaders(&sb, r.Raw.Header)
	writeDumpBody(&sb, r.Body)
	if r.streaming {
		sb.WriteString("\n          (streaming, ")
		sb.WriteString(strconv.Itoa(len(r.Body)))
		sb.WriteString(" bytes received so far)")
	}
	sb.WriteString(r.cutNote())
	if r.upgraded {
		sb.WriteString("\n          (upgraded connection: >> is what the test sent, << is what the test received)")
	}
	return sb.String()
}

// cutNote returns the note of the dump for a body that ended before its end,
// or "".
func (r *Response) cutNote() string {
	var what string
	switch r.cut {
	case cutNone:
		return ""
	case cutClosed:
		what = "the application closed the body"
	case cutContext:
		what = "the context of the request ended"
	case cutError:
		what = "the body failed"
	}
	note := "\n          (" + what + " after " + strconv.Itoa(len(r.Body))
	if r.Raw.ContentLength >= 0 {
		note += " of " + strconv.FormatInt(r.Raw.ContentLength, 10)
	}
	note += " bytes, before the end of the body"
	if r.cut == cutError && r.cutErr != nil {
		note += ": " + r.cutErr.Error()
	}
	return note + ")"
}

func writeDumpHeaders(sb *strings.Builder, h http.Header) {
	for _, k := range slices.Sorted(maps.Keys(h)) {
		for _, v := range h[k] {
			sb.WriteString("header:   ")
			sb.WriteString(k)
			sb.WriteString(": ")
			sb.WriteString(v)
			sb.WriteByte('\n')
		}
	}
}

// writeDumpBody appends a "body:" line with the first maxDumpBody bytes of the
// body. If the full body is valid JSON, writeDumpBody indents it. It indents
// each line of another body, so the body stays inside the block of the dump.
// The output does not end with "\n".
func writeDumpBody(sb *strings.Builder, b []byte) {
	if len(b) == 0 {
		sb.WriteString("body:     (empty)")
		return
	}
	body := b
	truncated := false
	if len(body) > maxDumpBody {
		body = body[:maxDumpBody]
		truncated = true
	}
	pretty := false
	if !truncated && json.Valid(body) {
		var buf bytes.Buffer
		if err := json.Indent(&buf, body, dumpIndent, "  "); err == nil {
			body, pretty = buf.Bytes(), true
		}
	}
	if !pretty {
		body = bytes.ReplaceAll(bytes.TrimSuffix(body, []byte("\n")), []byte("\n"), []byte("\n"+dumpIndent))
	}
	sb.WriteString("body:     ")
	sb.Write(body)
	if truncated {
		sb.WriteString("\n          ... (")
		sb.WriteString(strconv.Itoa(len(b)))
		sb.WriteString(" bytes total)")
	}
}

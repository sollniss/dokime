package httpenv

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/assertion"
	"github.com/sollniss/dokime/ext"
)

// SentRequestMixin is the type constraint for the types of [SentAs]. Only a
// type that embeds [SentRequestBase] implements it.
type SentRequestMixin interface {
	isSentRequestMixin()
}

// SentRequestBase has the assertion methods of a request as the test or the
// application sent it. Each sent request type must embed
// SentRequestBase[*Self]. The response mixins of the extension packages then
// check the body of the request. The assertions share the failure
// [assertion.Chain] of the response.
type SentRequestBase[Self SentRequestMixin] struct {
	// Request is the request value.
	Request Request

	// Owner is the composite request. The methods of a mixin return it.
	Owner Self
	// Chain is the failure chain that all assertions on the request share.
	Chain *assertion.Chain

	header http.Header
	// url is the URL of the request as it was sent, or nil.
	url *url.URL
	// query and form parse the query string and the form body on their first
	// use. Both keep the result for the later assertions.
	query func() url.Values
	form  func() (url.Values, error)
	// view is the request as a [Response]. Its Payload holds the body of the
	// request, for the mixins and for [SentRequestBase.Check].
	view  *Response
	mixin ext.MixinBase[Self]
}

func (b *SentRequestBase[Self]) isSentRequestMixin() {}

// SentRequest is the sent request without extensions. If the response type
// does not embed [SentRequestsAs], the Sent method of a response returns it.
type SentRequest struct {
	SentRequestBase[*SentRequest]
}

// defaultSent gives [ResponseBase] its Sent method. [ResponseBase] embeds
// defaultSent, so the method is 1 level deeper in a response type than the
// method of a [SentRequestsAs] mixin. The method of the mixin thus replaces
// it. The Go compiler then reports no ambiguous selector.
type defaultSent struct {
	resp  *Response
	chain *assertion.Chain
}

// Sent returns the request that got this response, as it was sent, with the
// headers of the hooks and the interceptors. For a request type with mixins,
// use [SentRequestsAs] or [SentAs].
func (d defaultSent) Sent() *SentRequest {
	return sentRequest[*SentRequest](d.resp, d.chain)
}

// SentRequestsAs is a response mixin. With it, the Sent method of the
// response type returns the sent request as the type Q.
type SentRequestsAs[Self ResponseMixin, Q SentRequestMixin] struct {
	*ext.MixinBase[Self]
}

// Sent returns the request that got this response as the type Q. See the
// Sent method of [ResponseBase] for the request that it returns.
func (m *SentRequestsAs[Self, Q]) Sent() Q { return SentAs[Q](m.Owner) }

// sentSource returns the values that [SentAs] needs.
func (b *ResponseBase[Self]) sentSource() (*Response, *assertion.Chain) { return b.Response, b.Chain }

// SentAs returns the sent request of a response as the type Q, as the Sent
// method of [ResponseBase] does.
func SentAs[Q SentRequestMixin, R ResponseMixin](resp R) Q {
	src, ok := any(resp).(interface {
		sentSource() (*Response, *assertion.Chain)
	})
	if !ok {
		panic(fmt.Sprintf("httpenv: SentAs: %T does not embed httpenv.ResponseBase", resp))
	}
	return sentRequest[Q](src.sentSource())
}

func sentRequest[Q SentRequestMixin](resp *Response, parent *assertion.Chain) Q {
	req := resp.Request
	// The headers come from the same place as in the failure output.
	header, u := req.headers, sentURL(resp)
	if sent := firstRequest(resp.Raw); !resp.call && sent != nil {
		header = sent.Header
	}
	view := &Response{
		T:        resp.T,
		Body:     req.body(),
		Partial:  req.StreamsBody(),
		Request:  req,
		Raw:      &http.Response{Header: header},
		renderer: resp.renderer,
		call:     resp.call,
	}
	chain := parent.DeriveCall("Sent", "")
	return ext.Compose(func(b *SentRequestBase[Q], self Q) *ext.MixinBase[Q] {
		b.Request, b.Owner, b.Chain, b.header, b.url, b.view = req, self, chain, header, u, view
		b.query = sync.OnceValue(func() url.Values {
			if u == nil {
				return url.Values{}
			}
			return u.Query()
		})
		b.form = sync.OnceValues(func() (url.Values, error) { return parseSentForm(header, view) })
		b.mixin = ext.MixinBase[Q]{Payload: &view.Payload, Owner: self, Chain: chain}
		return &b.mixin
	})
}

// sentURL returns the URL of the request as it was sent, with the changes of
// the hooks. If sentURL does not know the URL, it returns nil.
func sentURL(resp *Response) *url.URL {
	if sent := firstRequest(resp.Raw); !resp.call && sent != nil && sent.URL != nil {
		return sent.URL
	}
	target, err := resp.Request.Path()
	if err != nil {
		return nil
	}
	u, err := url.Parse(target)
	if err != nil {
		return nil
	}
	return u
}

// URL returns a copy of the URL of the request, as it was sent. For a response
// of the app, the URL has the changes of the [WithBeforeRequest] hooks.
func (b *SentRequestBase[Self]) URL() *url.URL {
	if b.url == nil {
		return &url.URL{}
	}
	u := *b.url
	return &u
}

// Query checks that the query parameter has exactly the given values, in the
// given order. A comma does not separate values. Without a value, Query checks
// that the URL has no such parameter.
func (b *SentRequestBase[Self]) Query(key string, want ...string) Self {
	if b.Chain.Failed() {
		return b.Owner
	}
	b.view.T.Helper()
	checkValues(b.view.T, b.Chain.Derive(fmt.Sprintf("Query(%s)", key)), "query parameter", b.query()[key], want)
	return b.Owner
}

// QueryParams checks that the query has exactly the given parameters and
// values, as [SentRequestBase.Query] does for 1 parameter. For a response of
// the app, the query has the parameters of the [WithBeforeRequest] hooks too.
func (b *SentRequestBase[Self]) QueryParams[M Values](want M) Self {
	if b.Chain.Failed() {
		return b.Owner
	}
	b.view.T.Helper()
	if diff := diffValues("parameter", valuesOf(want), b.query()); diff != "" {
		b.Chain.Derive("QueryParams").Failf("assert", "the query differs:%s", diff)
	}
	return b.Owner
}

// FormField checks a field of the URL-encoded form body, as
// [SentRequestBase.Query] does for a query parameter. A body that is not a
// URL-encoded form fails the test.
func (b *SentRequestBase[Self]) FormField(key string, want ...string) Self {
	if b.Chain.Failed() {
		return b.Owner
	}
	b.view.T.Helper()
	chain := b.Chain.Derive(fmt.Sprintf("FormField(%s)", key))
	form, err := b.form()
	if err != nil {
		chain.Failf("decode", "%v", err)
		return b.Owner
	}
	checkValues(b.view.T, chain, "form field", form[key], want)
	return b.Owner
}

// FormData checks that the URL-encoded form body has exactly the given fields
// and values, as [SentRequestBase.FormField] does for 1 field. A body that is
// not a URL-encoded form fails the test.
func (b *SentRequestBase[Self]) FormData[M Values](want M) Self {
	if b.Chain.Failed() {
		return b.Owner
	}
	b.view.T.Helper()
	chain := b.Chain.Derive("FormData")
	got, err := b.form()
	if err != nil {
		chain.Failf("decode", "%v", err)
		return b.Owner
	}
	if diff := diffValues("field", valuesOf(want), got); diff != "" {
		chain.Failf("assert", "the form differs:%s", diff)
	}
	return b.Owner
}

// diffValues returns 1 line for each key whose values differ, in the order of
// the keys, or "" if want and got are equal. noun names a key in the lines, for
// example "field".
func diffValues(noun string, want, got url.Values) string {
	keys := slices.Collect(maps.Keys(want))
	for k := range got {
		if _, ok := want[k]; !ok {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	var sb strings.Builder
	for _, k := range keys {
		// An empty slice means no key, as in the builder methods.
		w, g := want[k], got[k]
		inWant, inGot := len(w) > 0, len(g) > 0
		switch {
		case !inWant && !inGot:
		case !inGot:
			fmt.Fprintf(&sb, "\n  %s %q: expected %q, got no %s", noun, k, w, noun)
		case !inWant:
			fmt.Fprintf(&sb, "\n  %s %q: expected no %s, got %q", noun, k, noun, g)
		case !slices.Equal(w, g):
			fmt.Fprintf(&sb, "\n  %s %q: expected %q, got %q", noun, k, w, g)
		}
	}
	return sb.String()
}

// Form returns a copy of the URL-encoded form in the body of the request. If
// the body is not a URL-encoded form, or if an assertion failed before, Form
// fails the test and stops it.
func (b *SentRequestBase[Self]) Form() url.Values {
	b.view.T.Helper()
	var form url.Values
	b.Chain.Decode("Form", func() error {
		parsed, err := b.form()
		form = make(url.Values, len(parsed))
		for k, v := range parsed {
			form[k] = slices.Clone(v)
		}
		return err
	})
	return form
}

// parseSentForm parses the body of a sent request as a URL-encoded form.
func parseSentForm(header http.Header, view *Response) (url.Values, error) {
	if view.Partial {
		return nil, errors.New("the body of the sent request was a stream, so dokime has no copy of it")
	}
	if ct := header.Get("Content-Type"); ct != "" {
		if media, _, err := mime.ParseMediaType(ct); err != nil || media != "application/x-www-form-urlencoded" {
			return nil, fmt.Errorf("the sent request has Content-Type %q, not a URL-encoded form", ct)
		}
	}
	form, err := url.ParseQuery(string(view.Body))
	if err != nil {
		return nil, fmt.Errorf("the body of the sent request is not a URL-encoded form: %w", err)
	}
	return form, nil
}

func checkValues(t dokime.TestingT, chain *assertion.Chain, what string, got, want []string) {
	t.Helper()
	switch {
	case len(want) == 0 && len(got) > 0:
		chain.Failf("assert", "expected no %s, got %q", what, got)
	case len(want) > 0 && !slices.Equal(got, want):
		chain.Failf("assert", "expected %q, got %q", want, got)
	}
}

// Header checks that the header of the request has the given value.
func (b *SentRequestBase[Self]) Header(key, want string) Self {
	if b.Chain.Failed() {
		return b.Owner
	}
	if got := b.header.Get(key); got != want {
		b.view.T.Helper()
		b.Chain.Derive(fmt.Sprintf("Header(%s)", key)).Failf("assert", "expected %q, got %q", want, got)
	}
	return b.Owner
}

// ContentType checks that the Content-Type header of the request has the
// given media type, as [ResponseBase.ContentType] does for a response.
func (b *SentRequestBase[Self]) ContentType(mediaType string) Self {
	if b.Chain.Failed() {
		return b.Owner
	}
	header := b.header.Get("Content-Type")
	got, _, err := mime.ParseMediaType(header)
	if err != nil {
		got = header
	}
	if !strings.EqualFold(got, strings.TrimSpace(mediaType)) {
		b.view.T.Helper()
		b.Chain.Derive(fmt.Sprintf("ContentType(%s)", mediaType)).Failf(
			"assert", "expected media type %q, got Content-Type %q", mediaType, header,
		)
	}
	return b.Owner
}

// Body returns the body of the request. For a stream body from
// [Request.BodyStream], Body returns nil, because the send keeps no copy of
// it.
func (b *SentRequestBase[Self]) Body() []byte { return b.view.Body }

// String returns the body of the request as a string.
func (b *SentRequestBase[Self]) String() string { return string(b.view.Body) }

// Headers returns a copy of the header of the request, as it was sent.
func (b *SentRequestBase[Self]) Headers() http.Header { return b.header.Clone() }

// As decodes the body of the request into the given value, as
// [ResponseBase.As] does for a response. The default decode function is
// [json.Unmarshal].
//
// If the decode fails, if the body was a stream, or if an assertion failed
// before, As fails the test and stops it.
func (b *SentRequestBase[Self]) As(dest any, unmarshaller ...func([]byte, any) error) Self {
	b.view.T.Helper()
	b.Chain.Decode("As", func() error {
		if b.view.Partial {
			return errors.New("the body of the sent request was a stream, so dokime has no copy of it")
		}
		u := json.Unmarshal
		if len(unmarshaller) > 0 {
			u = unmarshaller[0]
		}
		if err := u(b.view.Body, dest); err != nil {
			return fmt.Errorf("failed to parse request body into %T: %w", dest, err)
		}
		return nil
	})
	return b.Owner
}

// Check calls each given [assertion.PayloadCheck] with the body of the request,
// as [ResponseBase.Check] does for a response. So the check functions of the
// extension packages, for example jsonq.String, also work on the request.
func (b *SentRequestBase[Self]) Check(fns ...assertion.PayloadCheck) Self {
	b.view.T.Helper()
	b.Chain.Check(&b.view.Payload, fns...)
	return b.Owner
}

// firstRequest returns the request that the client sent first to get resp,
// or nil. After a redirect, resp.Request is the request of the last redirect,
// and its Response field leads back to the earlier requests.
func firstRequest(resp *http.Response) *http.Request {
	if resp == nil || resp.Request == nil {
		return nil
	}
	req := resp.Request
	for req.Response != nil && req.Response.Request != nil {
		req = req.Response.Request
	}
	return req
}

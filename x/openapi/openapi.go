package openapi

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/gorillamux"

	"github.com/sollniss/dokime/httpenv"
)

// WithAppSpec validates the requests to every [httpenv.App] in the environment
// and the responses of the app against the OpenAPI document. It does not
// validate the calls of the app to upstreams. If the OpenAPI document is nil
// or invalid, the function that creates the environment returns an error. In
// the same case, [httpenv.NewApp] panics with the error.
func WithAppSpec(spec *openapi3.T, opts ...Option) httpenv.Option {
	v, err := newValidationOpt(spec, opts)
	if err != nil {
		return failedOption(err)
	}
	return httpenv.WithDefaultSendOptions(v)
}

// WithAppSpecData is like [WithAppSpec], but it takes a YAML or JSON OpenAPI
// document as bytes. If WithAppSpecData cannot decode the OpenAPI document,
// the option returns the error as [WithAppSpec] does.
func WithAppSpecData(data []byte, opts ...Option) httpenv.Option {
	spec, err := openapi3.NewLoader().LoadFromData(data)
	if err != nil {
		return failedOption(fmt.Errorf("openapi: WithAppSpecData: failed to load OpenAPI spec: %w", err))
	}
	return WithAppSpec(spec, opts...)
}

// WithAppSpecFile is like [WithAppSpec], but it reads the OpenAPI document from
// a YAML or JSON file. If WithAppSpecFile cannot read the file or decode the
// OpenAPI document, the option returns the error as [WithAppSpec] does.
func WithAppSpecFile(path string, opts ...Option) httpenv.Option {
	spec, err := openapi3.NewLoader().LoadFromFile(path)
	if err != nil {
		return failedOption(
			fmt.Errorf("openapi: WithAppSpecFile: failed to load OpenAPI spec from %s: %w", path, err),
		)
	}
	return WithAppSpec(spec, opts...)
}

// failedOption returns an option that returns err when httpenv applies it.
func failedOption(err error) httpenv.Option {
	return httpenv.AppOptionFunc(func(*httpenv.AppConfig) error { return err })
}

// SkipValidation returns a [httpenv.SendOption] that disables OpenAPI validation
// for only one send.
func SkipValidation() httpenv.SendOption { return skipValidationOpt{} }

// Option sets a behavior of OpenAPI validation.
type Option func(*validationConfig)

// The options of type [Option].
func _() {
	_ = []Option{
		WithUnknownRoutes(),
		WithFilterOptions(nil),
		WithSpecValidation(),
		WithServerHostMatching(),
	}
}

// WithUnknownRoutes disables the failure for a request that no operation in
// the OpenAPI document matches.
func WithUnknownRoutes() Option {
	return func(c *validationConfig) { c.allowUnknownRoutes = true }
}

// WithFilterOptions gives your own [openapi3filter.Options] to the validation
// functions of kin-openapi. Your Options value replaces the default, which
// fails a response with a status that the document does not define. To keep
// this check, set IncludeResponseStatus to true. If the AuthenticationFunc
// field is nil, the extension uses [openapi3filter.NoopAuthenticationFunc].
func WithFilterOptions(opts *openapi3filter.Options) Option {
	return func(c *validationConfig) { c.filterOpts = opts }
}

// WithSpecValidation sets the options of the check of the OpenAPI document
// itself. By default, the check skips the examples of the document. The
// options replace the default, so WithSpecValidation without options also
// checks the examples.
func WithSpecValidation(opts ...openapi3.ValidationOption) Option {
	return func(c *validationConfig) { c.specValidation = opts }
}

// WithServerHostMatching lets a route also match the host of the servers of
// the OpenAPI document. By default, a route matches only the path of a server
// URL, because the test server has another host than the production server. For
// the server "https://api.example.com/v1", the request "GET /v1/users" then
// matches the operation "/users".
func WithServerHostMatching() Option {
	return func(c *validationConfig) { c.matchServerHosts = true }
}

type validationConfig struct {
	allowUnknownRoutes bool
	matchServerHosts   bool
	filterOpts         *openapi3filter.Options
	specValidation     []openapi3.ValidationOption
}

func defaultConfig() *validationConfig {
	return &validationConfig{
		specValidation: []openapi3.ValidationOption{openapi3.DisableExamplesValidation()},
		filterOpts: &openapi3filter.Options{
			// Skip the OpenAPI validation of security requirements by default.
			// Tests usually use clients that already have authentication and
			// register no AuthenticationFunc.
			AuthenticationFunc: openapi3filter.NoopAuthenticationFunc,
			// A response status that the document does not define fails the
			// test. An operation with a default response accepts every status.
			IncludeResponseStatus: true,
		},
	}
}

// validationOpt is the registered [httpenv.SendOption]. All sends in the
// environment share validationOpt. The state of 1 send is in the closure of
// its OnComplete step.
type validationOpt struct {
	httpenv.BaseSendOption

	router routers.Router
	cfg    *validationConfig
	// headOpts is a copy of cfg.filterOpts without the check of the response
	// body, for the head of a response.
	headOpts *openapi3filter.Options
}

func newValidationOpt(spec *openapi3.T, opts []Option) (*validationOpt, error) {
	if spec == nil {
		return nil, errors.New("openapi: WithAppSpec: spec must not be nil")
	}
	cfg := defaultConfig()
	for _, o := range opts {
		o(cfg)
	}
	switch {
	case cfg.filterOpts == nil:
		cfg.filterOpts = defaultConfig().filterOpts
	case cfg.filterOpts.AuthenticationFunc == nil:
		// Set the default on a copy, so that the Options value of the caller
		// stays the same.
		fo := *cfg.filterOpts
		fo.AuthenticationFunc = openapi3filter.NoopAuthenticationFunc
		cfg.filterOpts = &fo
	}
	if err := spec.Validate(context.Background(), cfg.specValidation...); err != nil {
		return nil, fmt.Errorf("openapi: WithAppSpec: invalid OpenAPI spec: %w", err)
	}
	router, err := gorillamux.NewRouter(routerSpec(spec, cfg))
	if err != nil {
		return nil, fmt.Errorf("openapi: WithAppSpec: failed to build router from spec: %w", err)
	}
	headOpts := *cfg.filterOpts
	headOpts.ExcludeResponseBody = true
	return &validationOpt{router: router, cfg: cfg, headOpts: &headOpts}, nil
}

// InterceptSend implements [httpenv.SendInterceptor]. It validates the request
// and returns the steps that validate the response. The OnHeaders step
// validates the status and the headers, also for a stream that never
// completes. The OnComplete step validates the body.
func (v *validationOpt) InterceptSend(t *testing.T, c *httpenv.SendContext) httpenv.SendSteps {
	if hasSkipValidation(c.Options()) {
		return httpenv.SendSteps{}
	}
	t.Helper()
	reqInput := v.validateRequest(t, c.HTTPRequest())
	if reqInput == nil {
		// No schema is available for the response.
		return httpenv.SendSteps{}
	}
	headOK := false
	steps := httpenv.SendSteps{
		OnHeaders: func(t *testing.T, resp *httpenv.Response) {
			t.Helper()
			headOK = v.validateResponse(t, reqInput, resp, v.headOpts)
		},
	}
	if !v.cfg.filterOpts.ExcludeResponseBody {
		steps.OnComplete = func(t *testing.T, resp *httpenv.Response) {
			// The OnHeaders step already reported a wrong status or header.
			if !headOK {
				return
			}
			t.Helper()
			v.validateResponse(t, reqInput, resp, v.cfg.filterOpts)
		}
	}
	return steps
}

// validateRequest validates the request. It returns the request data for the
// validation of the response. If no route matches or the body is not
// readable, validateRequest returns nil.
func (v *validationOpt) validateRequest(t *testing.T, httpReq *http.Request) *openapi3filter.RequestValidationInput {
	t.Helper()

	route, pathParams, err := v.router.FindRoute(httpReq)
	if err != nil {
		if errors.Is(err, routers.ErrPathNotFound) || errors.Is(err, routers.ErrMethodNotAllowed) {
			if !v.cfg.allowUnknownRoutes {
				t.Errorf("openapi: %s %s not found in OpenAPI spec: %v",
					httpReq.Method, httpReq.URL.Path, err)
			}
			return nil
		}
		t.Errorf("openapi: route lookup failed for %s %s: %v",
			httpReq.Method, httpReq.URL.Path, err)
		return nil
	}

	// Validate the body that the transport sends. A WithBeforeRequest hook can
	// replace httpReq.Body, so req.BodyBytes() can be old. kin-openapi reads
	// Body and restores it through GetBody, so set both with the same bytes.
	if httpReq.Body != nil && httpReq.Body != http.NoBody {
		b, readErr := io.ReadAll(httpReq.Body)
		_ = httpReq.Body.Close()
		httpReq.Body = io.NopCloser(bytes.NewReader(b))
		httpReq.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(b)), nil
		}
		if readErr != nil {
			t.Errorf("openapi: failed to read request body for validation of %s %s: %v",
				httpReq.Method, httpReq.URL.Path, readErr)
			return nil
		}
	}

	reqInput := &openapi3filter.RequestValidationInput{
		Request:    httpReq,
		PathParams: pathParams,
		Route:      route,
		Options:    v.cfg.filterOpts,
	}
	if valErr := openapi3filter.ValidateRequest(httpReq.Context(), reqInput); valErr != nil {
		t.Errorf("openapi: request validation failed for %s %s: %v",
			httpReq.Method, httpReq.URL.Path, valErr)
	}
	return reqInput
}

// validateResponse validates the response against the operation of reqInput
// with the given options. It reports whether the response is valid.
func (v *validationOpt) validateResponse(
	t *testing.T, reqInput *openapi3filter.RequestValidationInput, resp *httpenv.Response,
	opts *openapi3filter.Options,
) bool {
	t.Helper()
	httpReq := reqInput.Request

	respInput := &openapi3filter.ResponseValidationInput{
		RequestValidationInput: reqInput,
		Status:                 resp.Raw.StatusCode,
		Header:                 resp.Raw.Header,
		Options:                opts,
	}
	if !opts.ExcludeResponseBody {
		respInput.SetBodyBytes(resp.Body)
	}

	if err := openapi3filter.ValidateResponse(httpReq.Context(), respInput); err != nil {
		t.Errorf("openapi: response validation failed for %s %s %d: %v",
			httpReq.Method, httpReq.URL.Path, resp.Raw.StatusCode, err)
		return false
	}
	return true
}

type skipValidationOpt struct{ httpenv.BaseSendOption }

func hasSkipValidation(opts []httpenv.SendOption) bool {
	_, ok := httpenv.SendOptionOf[skipValidationOpt](opts)
	return ok
}

// routerSpec returns the document for the router. Without
// [WithServerHostMatching], it is a shallow copy whose server URLs keep only
// their path, so the routes match any host. The router also reads the servers
// of each path, so the copy changes those too. The document of the caller does
// not change.
func routerSpec(spec *openapi3.T, cfg *validationConfig) *openapi3.T {
	if cfg.matchServerHosts {
		return spec
	}
	cp := *spec
	cp.Servers = pathOnlyServers(spec.Servers)
	if spec.Paths == nil {
		return &cp
	}
	paths := openapi3.NewPaths()
	paths.Extensions = spec.Paths.Extensions
	for path, item := range spec.Paths.Map() {
		if item != nil && len(item.Servers) > 0 {
			itemCopy := *item
			itemCopy.Servers = pathOnlyServers(item.Servers)
			item = &itemCopy
		}
		paths.Set(path, item)
	}
	cp.Paths = paths
	return &cp
}

// pathOnlyServers returns copies of the servers whose URLs keep only their
// path. It removes the servers whose path is the path of an earlier server.
func pathOnlyServers(servers openapi3.Servers) openapi3.Servers {
	if len(servers) == 0 {
		return servers
	}
	out := make(openapi3.Servers, 0, len(servers))
	seen := map[string]bool{}
	for _, srv := range servers {
		if srv == nil {
			continue
		}
		u := serverPath(srv.URL)
		if seen[u] {
			continue
		}
		seen[u] = true
		s := *srv
		s.URL = u
		out = append(out, &s)
	}
	return out
}

// serverPath returns the path of a server URL, for example "/v1" for
// "https://{env}.example.com/v1". A URL without a path gives "/".
func serverPath(u string) string {
	_, rest, ok := strings.Cut(u, "://")
	if !ok {
		return u
	}
	if j := strings.Index(rest, "/"); j >= 0 {
		return rest[j:]
	}
	return "/"
}

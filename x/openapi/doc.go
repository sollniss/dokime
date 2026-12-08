// Package openapi adds OpenAPI validation to dokime. Give [WithAppSpec] as an
// option to an environment or to a [httpenv.Run] call. The extension then
// validates every HTTP request and every response against the [openapi3.T]
// OpenAPI document. If the application and the OpenAPI document are
// different, the test fails. For a stream, the extension validates the status
// and the headers when they arrive. It validates the body only when
// [httpenv.StreamResponse.Collect] completes it.
//
// By default, a route matches the path of a server URL on any host, because
// the test server has another host than the production server. The check of
// the document skips its examples. A request to a path or a method that the
// document does not define fails the test. [WithServerHostMatching],
// [WithSpecValidation], and [WithUnknownRoutes] change these defaults.
// [SkipValidation] disables the validation for 1 request.
package openapi

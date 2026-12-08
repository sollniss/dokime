// Package httpexpect adds a [*httpexpect.Expect] value to dokime sessions. The
// value uses the HTTP transport of dokime.
//
// [App.HTTPExpect] returns a [*httpexpect.Expect] for the [*testing.T] and the
// base URL of the current test. [App] also embeds [httpenv.App], so
// [httpenv.AppOf.Send] is also available. The [httpenv.WithBeforeRequest] and
// [httpenv.WithAfterRequest] hooks of the environment also apply to the
// requests of [App.HTTPExpect]. The [httpenv.WithDefaultSendOptions]
// interceptors apply only to Send.
//
// A request of [App.HTTPExpect] reads the full response body before it
// returns, so a test does not need to read or close the body. For a response
// that does not end, use [httpenv.RequestBase.Stream].
package httpexpect

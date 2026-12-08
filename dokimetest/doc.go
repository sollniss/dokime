// Package dokimetest has helpers for the tests of dokime and of dokime
// extensions. These tests cause assertion failures on purpose and must see
// these failures, but the test that contains them must not fail.
//
// Do not use a &testing.T{} that your code creates. A zero T has no context
// and skips every [testing.T.Cleanup], so nothing closes the servers, the
// transactions, and the connections. If [dokime.EnvironmentOf.Run] or
// [dokime.EnvironmentOf.RunInBubble] gets a zero T, it panics. Use [Failed]
// instead.
package dokimetest

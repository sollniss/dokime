// Package htmlq provides HTML assertions with CSS selectors for dokime
// responses. The package uses goquery. It provides the assertions in 3 forms:
//
//   - The response mixin [HTMLExt], which adds an HTML method to HTTP
//     responses, gRPC responses, and WebSocket messages.
//   - Check functions such as [Text] for
//     [github.com/sollniss/dokime/httpenv.ResponseBase.Check]. They need no
//     mixin.
//   - [Of], for an HTML document outside a dokime response. [Of] needs no
//     session.
//
// To use the mixin, embed [HTMLExt] next to
// [github.com/sollniss/dokime/httpenv.ResponseBase] in your response type:
//
//	type MyResp struct {
//		httpenv.ResponseBase[*MyResp]
//		htmlq.HTMLExt[*MyResp]
//	}
//
// The assertion methods of [HTMLAsserter] continue the response chain. For
// other queries, use goquery directly: [HTMLAsserter.Get] returns the
// [*goquery.Selection], and [HTMLExt.Document] returns the
// [*goquery.Document].
package htmlq

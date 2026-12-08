// Package jsonq provides JSON assertions with gjson paths for dokime
// responses. The package provides them in 3 forms:
//
//   - The response mixin [JSONExt], which adds a JSON method to HTTP
//     responses, gRPC responses, and WebSocket messages.
//   - Check functions such as [String] for
//     [github.com/sollniss/dokime/httpenv.ResponseBase.Check]. They need no
//     mixin.
//   - [Of], for a JSON document outside a dokime response. [Of] needs no
//     session.
//
// To use the mixin, embed [JSONExt] next to
// [github.com/sollniss/dokime/httpenv.ResponseBase] in your response type:
//
//	type MyResp struct {
//		httpenv.ResponseBase[*MyResp]
//		jsonq.JSONExt[*MyResp]
//	}
//
// The assertion methods of [JSONAsserter] take the correct value and continue
// the response chain. [JSONAsserter.Get] ends the chain and returns a
// [Getter], whose methods return the value. A check function and the mixin
// method with the same name give the same failure message. For JSON arrays,
// use gjson paths such as "items.#" and "items.#.id". See
// https://github.com/tidwall/gjson for all rules of gjson paths. If the
// response type implements [JSONRooter], the paths start below the root of
// the response type.
//
// For a body of JSON Lines, [JSONExt.JSONLines] returns the lines as a set.
// Each line has the JSON method:
//
//	resp.JSONLines().Count(3)
//	resp.JSONLines().Last().JSON("status").String("done")
package jsonq

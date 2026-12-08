// Package dokimex provides [App] and [Session], a dokime HTTP app and session
// with the common extensions included. Import this package with the alias
// "dokimex":
//
//	import (
//	    "github.com/sollniss/dokime"
//	    dokimex "github.com/sollniss/dokime/x"
//	)
//
// The package includes these extensions:
//
//   - JSON assertions ([jsonq.JSONExt])
//   - HTML assertions ([htmlq.HTMLExt])
//   - deterministic fake data (Session.Fake)
//   - s.DB()
//   - s.Network(name)
//
// If you need only some of the extensions, embed the mixins of these
// extensions in your own composite response type. The mixins are in
// [github.com/sollniss/dokime/x/jsonq], [github.com/sollniss/dokime/x/htmlq],
// and [github.com/sollniss/dokime/x/fake]. This package does not include
// [github.com/sollniss/dokime/x/httpexpect], because httpexpect needs many
// modules.
package dokimex

// godocsync does not copy the code block of the package comment above. Example
// code inside the package cannot show the import block.

// Package fixturespec holds the content of the options and the links of
// package fixture. Package dokime imports package fixture. The fixture calls
// of package dokime need this content.
//
// The types of package fixture embed the types of this package through
// unexported aliases. An embedded type promotes the unexported method of its
// interface, for example [Option], so typed functions such as [SpecOf] read the
// content. The embedded types have no exported fields or methods, so they add
// nothing to the API of package fixture.
package fixturespec

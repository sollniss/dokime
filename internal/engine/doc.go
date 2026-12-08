// Package engine holds the state of package dokime that package ext reads and
// changes. The state has 4 parts:
//
//   - The values, the parts, and the upstream names of an environment.
//   - The values and the IDs of a session tree and of its sessions.
//   - The context of a request.
//   - The network of a session tree: the endpoints and the connections of the
//     network, and the faults of package netfault.
//
// A [NetworkConfig] gives the network the parts of a test that only package
// dokime knows. Package netfault gives the engine its constructor with
// [EnableFaults].
//
// The packages form 3 layers. Package engine knows neither dokime nor ext.
// Package dokime defines the types of the tests and embeds the engine types.
// Package ext is the API for protocol packages and imports both.
//
// The engine types are generic over the core type C of package dokime. The
// configuration types are also generic over the configuration type E of
// package dokime. Package dokime embeds each engine type through an
// unexported alias:
//
//	type coreState = engine.Session[Core]
//
//	type Core struct {
//		coreState
//		// ...
//	}
//
// The embedded type promotes the unexported method of the [Carrier]
// interface, so a *dokime.Core implements Carrier. Package ext gets the state
// with [Of]. Only a type that embeds the engine type implements the
// interface. The engine types have no exported methods or fields, so the
// embedded value adds nothing to the API or to the documentation of package
// dokime. Package-level functions read and change the state.
package engine

// Package ext is the API for protocol packages. A protocol package connects
// dokime to a protocol. The package drives the application through an entry
// point. It also gives the application fake upstreams. Package ext is not for
// the tests of an application.
//
// Each function accepts a [dokime.Session], so a protocol package can give it
// a test session, a [dokime.FactoryContext], or a [dokime.Core]. A protocol
// package keeps its state in 3 places:
//
//   - The environment, with [Config] and [AddPart].
//   - The session tree of a top-level test, with [TreeValue]. Sub-sessions and
//     workers share this state.
//   - 1 session, with [SessionValue].
//
// The key of a value is its type. Use an unexported type of your package, so
// that no other package can read or replace the value.
//
// # Contexts
//
// Give [BaseContext] to the server for the work of the server. The session
// cancels it after its AfterEach hooks. Do not use t.Context() for this
// work, because Go cancels it before the AfterEach hooks run.
//
// On the client side, [RequestContext] creates the context of a request.
// [IDs] reads the IDs to send. On the server side, [Attach] puts the session
// of these IDs into a context. The values of a context do not go across a
// transport. Only the IDs go across it.
//
// Around the handler of the request,
// [StartHandlerRegion] marks the handler in the execution trace.
// [LabelGoroutine] gives the goroutine of the handler the profiler labels of
// the test that sent the request.
//
// # Names
//
// A protocol package of your own can use the names of dokime. A function that
// returns a handle for a session has the suffix For, for example UpstreamFor.
// A type with a type parameter for the response has the suffix Of, for
// example AppOf[Q, R]. An alias without the suffix has the default type.
// A mixin has the suffix Mixin, or the suffix As if it has a type parameter.
// An option of an environment, a store, or an upstream has the prefix With or
// Without. An option of 1 constructor or 1 call can have a name without the
// prefix, for example [dokime.Timeout]. All options of 1 option type use the
// same form.
package ext

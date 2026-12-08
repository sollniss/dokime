// Package dokime is a framework for integration tests of Go services. Tests
// send requests to real HTTP or gRPC servers. dokime puts no fakes between the
// tests and the application, so no fake can differ from the real code.
//
// dokime seeds a random generator for each test from the package and the name
// of the test. So fake data and random IDs are the same on every run with the
// same versions of dokime and Go. Each test runs in its own SQL transaction.
// Each sub-session runs in a savepoint. Both end in a rollback, so you do not
// write cleanup queries.
//
// A wrong use of the API panics, also without fixtures. A failure at run time
// calls t.Errorf or t.Fatalf.
//
// The guide of the repository explains these topics:
//
//   - the contexts of a session
//   - execution traces
//   - profiler labels
//   - packages for other protocols
package dokime

// Package netfault adds network faults to the fake upstreams of dokime. The
// package has these faults:
//
//   - latency
//   - bandwidth limits
//   - slow delivery
//   - resets
//   - closes
//   - blackholes
//   - outages
//
// The faults are deterministic: the same seed gives the same faults on the
// same connections, at the same bytes. In a bubble, the faults also happen at
// the same times on the fake clock.
//
// Enable the faults for an upstream with [WithFaults]. The upstream can have
// any protocol whose package serves it on an endpoint of the network of
// github.com/sollniss/dokime/ext. In the test, get the network of the
// upstream with [NetworkFor]. Then add a fault:
//
//	payments := netfault.NetworkFor(s, "api.payments.example")
//	payments.Add(netfault.ResetAfter(netfault.Downstream, 0))
//
// # The model
//
// Each direction of a connection is a stream of bytes. A fault decides for
// each byte when the byte arrives at the reader, or whether the byte arrives.
// This decision depends only on these values:
//
//   - the time of the write
//   - the offset of the byte
//   - the seed of the test
//   - the faults
//
// The offsets of a fault count from the time when the fault starts on a
// connection. The random values come from [dokime.SessionBase.DeriveSeed], so
// a new fault does not change the values of the Rand method of the session.
//
// A fault at an offset inside a response needs the same bytes on each run.
// Use HTTP/1.1 for such a fault. HTTP/2 writes its control frames in an order
// that can change on each run. The faults apply below TLS, so with TLS the
// offsets count encrypted bytes. HTTP/2 gives the same bytes on each run only
// with GOMAXPROCS=1. A replay needs the same GOMAXPROCS.
//
// # Limits
//
// The faults do not apply to the handlers of egress rules. A network belongs
// to the top-level test. Sub-sessions and workers share it. The cleanup of the
// test that added a fault removes the fault. netfault does not find races of
// the application. Use the race detector for them.
package netfault

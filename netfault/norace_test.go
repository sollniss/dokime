//go:build !race

package netfault_test

// raceEnabled is true with the race detector, which changes the order of the
// goroutines on purpose.
const raceEnabled = false

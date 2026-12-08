//go:build !race

package ext_test

// raceEnabled is true with the race detector, which adds allocations of its
// own.
const raceEnabled = false

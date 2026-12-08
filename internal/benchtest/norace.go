//go:build !race

package benchtest

// raceEnabled is true with the race detector, which adds CPU time and
// allocations.
const raceEnabled = false

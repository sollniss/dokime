// This file contains the listen ports of the proxies.
//
// [Outage.Restore] opens the listener again on the same port. During the
// outage, the operating system can assign an ephemeral port to another socket.
// Then the restore fails. So a proxy listens on a port below the ephemeral
// range. The operating system never assigns such a port on its own.

package toxiproxy

import (
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
)

// stablePortLow is the lowest port that the allocator returns. Ports below
// it are often in use by other services of the computer.
const stablePortLow = 10000

// minStablePorts is the smallest range that the allocator uses. With a smaller
// range, the proxies use ephemeral ports, as with an explicit port 0.
const minStablePorts = 1000

// stablePorts assigns the ports of the proxies of the process.
//
//nolint:gochecknoglobals // The ports of a process are global to the process.
var stablePorts struct {
	once sync.Once
	mu   sync.Mutex
	// lo and hi bound the ports. The allocator returns a port again only
	// after all other ports, so a closed proxy keeps its port free for a long
	// time.
	lo, hi, next int
	ok           bool
}

// nextStablePort returns the next port below the ephemeral range. If the
// operating system has no such range of at least minStablePorts ports, ok is
// false.
func nextStablePort() (port int, ok bool) {
	s := &stablePorts
	s.once.Do(func() {
		s.lo, s.hi = stablePortLow, ephemeralPortStart()-1
		s.ok = s.hi-s.lo+1 >= minStablePorts
		if s.ok {
			// The processes of other test packages use the same range. The
			// first port depends on the process ID, so 2 processes start at
			// different ports.
			s.next = s.lo + (os.Getpid()*7919)%(s.hi-s.lo+1)
		}
	})
	if !s.ok {
		return 0, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	port = s.next
	s.next++
	if s.next > s.hi {
		s.next = s.lo
	}
	return port, true
}

// ephemeralPortStart returns the first port of the ephemeral range of the
// operating system. macOS, the BSDs, and Windows start at 49152 by default.
func ephemeralPortStart() int {
	const defaultStart = 49152
	if runtime.GOOS != "linux" {
		return defaultStart
	}
	b, err := os.ReadFile("/proc/sys/net/ipv4/ip_local_port_range")
	if err != nil {
		return defaultStart
	}
	fields := strings.Fields(string(b))
	if len(fields) != 2 {
		return defaultStart
	}
	start, err := strconv.Atoi(fields[0])
	if err != nil {
		return defaultStart
	}
	return start
}

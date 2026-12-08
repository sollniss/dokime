package pgxstore

import (
	"context"
	"strconv"
	"sync"
)

// warmPool holds copies of 1 template that exist before a test needs them. All
// stores of the test process with the same server and template share 1 pool. A
// suite with 1 environment for each test therefore does not leave more copies.
//
// The pool has no goroutine while it has no work. After each test, 1 goroutine
// removes the copy of the test and creates copies until the pool is full.
type warmPool struct {
	template string
	size     int
	connect  func(ctx context.Context) (dbAdmin, error)

	mu    sync.Mutex
	ready []string
	// drops holds the copies of ended tests.
	drops []string
	// running is true during a run of the goroutine.
	running bool
	// admin stays open until the process ends. [DropLeftoverCopies] finds the
	// process by this connection while the process runs, so
	// [DropLeftoverCopies] does not remove the copies between 2 tests.
	admin dbAdmin
	// filled ends at the end of each run of the goroutine. Tests wait on it.
	filled chan struct{}
}

//nolint:gochecknoglobals // Unused copies stay on the server, so the pool is for the whole process.
var warmPools sync.Map

// warmPoolFor returns the pool with the key. The first store gives the size.
func warmPoolFor(key, template string, size int, connect func(context.Context) (dbAdmin, error)) *warmPool {
	v, _ := warmPools.LoadOrStore(key, &warmPool{template: template, size: size, connect: connect})
	return v.(*warmPool) //nolint:errcheck // The map holds only *warmPool values.
}

// take returns the name of a ready copy. If the pool is empty, take returns
// false.
func (w *warmPool) take() (string, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.ready) == 0 {
		return "", false
	}
	name := w.ready[0]
	w.ready = w.ready[1:]
	return name, true
}

// fill starts the goroutine if the pool is not full.
func (w *warmPool) fill() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.startLocked()
}

// discard removes the copy of an ended test in the goroutine, so the test does
// not wait. A copy that the goroutine did not remove at the end of the process
// stays on the server.
func (w *warmPool) discard(name string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.drops = append(w.drops, name)
	w.startLocked()
}

func (w *warmPool) startLocked() {
	if w.running || (len(w.drops) == 0 && len(w.ready) >= w.size) {
		return
	}
	w.running = true
	w.filled = make(chan struct{})
	go w.run(w.filled)
}

func (w *warmPool) run(done chan struct{}) {
	defer close(done)
	for w.step() {
	}
}

// step does 1 part of the work and reports whether more work can follow. The
// goroutine removes copies first, so the copies use less room on the disk. A
// failed copy ends the goroutine. The next test then creates its copy itself
// and reports the error. A failed removal leaves the copy for
// [DropLeftoverCopies].
func (w *warmPool) step() bool {
	ctx := context.Background()
	if w.admin == nil {
		admin, err := w.connect(ctx)
		if err != nil {
			w.stop()
			return false
		}
		w.admin = admin
	}
	drop, full := w.next()
	switch {
	case drop != "":
		_ = w.admin.dropDatabase(ctx, drop)
		return true
	case full:
		return false
	}
	name := copyName()
	if err := w.admin.createDatabase(ctx, name, w.template); err != nil {
		w.stop()
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.ready = append(w.ready, name)
	return true
}

// next returns the next copy to remove, or reports that the pool is full. If
// the pool is full, the goroutine ends.
func (w *warmPool) next() (drop string, full bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.drops) > 0 {
		drop = w.drops[0]
		w.drops = w.drops[1:]
		return drop, false
	}
	if len(w.ready) >= w.size {
		w.running = false
		return "", true
	}
	return "", false
}

func (w *warmPool) stop() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.running = false
}

// wait returns after the goroutine ended. Only tests use it.
func (w *warmPool) wait() {
	w.mu.Lock()
	done := w.filled
	w.mu.Unlock()
	if done != nil {
		<-done
	}
}

// warmKey returns the key of the pool of a store.
func warmKey(host string, port uint16, template string) string {
	return host + ":" + strconv.Itoa(int(port)) + "/" + template
}

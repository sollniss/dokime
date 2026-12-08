package dokime

import (
	"io"
	"testing"
	"time"

	"github.com/sollniss/dokime/internal/engine"
)

// SetTeardownWait sets the longest wait of the teardown of the TLS
// connections and returns a function that restores the old value.
func SetTeardownWait(d time.Duration) (restore func()) {
	return engine.SetTeardownWait(d)
}

// OutputTest returns the test that a writer of [LogOutput] writes to, or nil
// for another writer.
func OutputTest(w io.Writer) *testing.T {
	if o, ok := w.(testOutput); ok {
		return o.t
	}
	return nil
}

package websocket

import "testing"

func TestEnqueue_ClosesConnectionOfFinishedTest(t *testing.T) {
	// The test ends between the check of its context in ServeHTTP and the
	// queue call. The cleanup that queue registers then never runs. So the
	// method must close the connection itself and remove the queue.
	u := NewUpstream()
	var inner *testing.T
	t.Run("inner", func(t *testing.T) { inner = t })
	done := make(chan struct{})
	close(done)

	closed := false
	u.enqueue(inner, done, connSide{closeFn: func() { closed = true }})
	if !closed {
		t.Error("the connection is still open")
	}
	u.mu.Lock()
	_, kept := u.queues[inner]
	u.mu.Unlock()
	if kept {
		t.Error("the Upstream keeps a queue for the finished test")
	}
}

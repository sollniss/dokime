package pgxstore

import (
	"bytes"
	"testing"

	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/sollniss/dokime"
)

// encode returns the bytes of a message of pgx.
func encode(t *testing.T, msg pgproto3.FrontendMessage) []byte {
	t.Helper()
	buf, err := msg.Encode(nil)
	if err != nil {
		t.Fatal(err)
	}
	return buf
}

// TestFaultGate_TerminateDuringNextStatementKeepsStatement writes the
// Terminate message of a closed connection on another goroutine, as pgx does
// after the end of a context, while the next call of the application sets its
// statement. Under -race, it checks the synchronization of the statement.
func TestFaultGate_TerminateDuringNextStatementKeepsStatement(t *testing.T) {
	var sent bytes.Buffer
	g := &faultGate{w: &sent}
	terminate := encode(t, &pgproto3.Terminate{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := g.Write(terminate); err != nil {
			t.Error(err)
		}
	}()
	pen := &pendingStatement{op: &dokime.StatementOp{}}
	g.pending.Store(pen)
	<-done

	if got := g.pending.Load(); got != pen {
		t.Fatalf("the Terminate message took the statement of the next call")
	}
	if _, err := g.Write(encode(t, &pgproto3.Query{String: "SELECT 1"})); err != nil {
		t.Fatal(err)
	}
	if got := g.pending.Load(); got != nil {
		t.Errorf("the request with the statement did not take the statement")
	}
}

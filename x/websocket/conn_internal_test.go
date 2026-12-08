package websocket

import (
	"bytes"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"sync"
	"testing"
	"time"
)

// newPipeConn returns a client connection of the test over an in-memory
// pipe, and the server end of the pipe. The pipe has no buffer, so a write
// of 1 side waits until the other side reads.
func newPipeConn(t *testing.T) (*Conn, net.Conn) {
	t.Helper()
	client, server := net.Pipe()
	c := newConn[*DefaultMessage](t, config{timeout: time.Second},
		rand.New(rand.NewPCG(1, 2)), rand.New(rand.NewPCG(3, 4)),
		connSide{rw: client, closeFn: sync.OnceFunc(func() { _ = client.Close() })})
	t.Cleanup(func() {
		c.CloseNow()
		_ = server.Close()
	})
	return c, server
}

func TestRawFrame_CloseFrameIsFinal(t *testing.T) {
	// After a close frame from RawFrame, the connection sends no second close
	// frame. The Close call has another status code than the frame, so Close
	// must not compare its code with the answer of the peer.
	finish := map[string]func(c *Conn){
		"ExpectClose": func(c *Conn) { c.ExpectClose(StatusNormalClosure) },
		"Close":       func(c *Conn) { c.Close(StatusGoingAway, "") },
	}
	for name, fn := range finish {
		t.Run(name, func(t *testing.T) {
			c, server := newPipeConn(t)
			result := make(chan error, 1)
			go func() { result <- answerCloseAndExpectEnd(server) }()
			c.RawFrame(true, OpcodeClose, encodeClose(StatusNormalClosure, "bye"))
			fn(c)
			if err := <-result; err != nil {
				t.Error(err)
			}
		})
	}
}

// answerCloseAndExpectEnd is the peer of TestRawFrame_CloseFrameIsFinal. It
// reads the close frame of the test, answers it, and then expects the end
// of the connection, not another frame.
func answerCloseAndExpectEnd(server net.Conn) error {
	f, err := readFrame(server, true)
	if err != nil {
		return err
	}
	if f.opcode != OpcodeClose {
		return fmt.Errorf("got a %s frame, want close", f.opcode)
	}
	answer := frame{fin: true, opcode: OpcodeClose, payload: f.payload}
	if werr := writeFrame(server, nil, answer, false); werr != nil {
		return werr
	}
	if f, err = readFrame(server, true); err == nil {
		return fmt.Errorf("the connection sent a second %s frame", f.opcode)
	}
	return nil
}

func TestSend_MasksDoNotDependOnPings(t *testing.T) {
	// The frames of the test have the same bytes on every run, also if the
	// peer sends a ping between them. The pong must not take a mask key out of
	// the sequence of the test goroutine.
	without := secondFrame(t, false)
	with := secondFrame(t, true)
	if !bytes.Equal(without, with) {
		t.Errorf("the second frame differs:\nwithout ping: %x\nwith ping:    %x", without, with)
	}
}

// secondFrame sends 2 messages on a new connection and returns the bytes of
// the second frame on the wire. If ping is true, the peer sends a ping
// between the messages.
func secondFrame(t *testing.T, ping bool) []byte {
	t.Helper()
	c, server := newPipeConn(t)
	var (
		ready  = make(chan struct{})
		second []byte
		result = make(chan error, 1)
	)
	go func() {
		var err error
		second, err = readSecondFrame(server, ping, ready)
		result <- err
	}()
	c.Send("first")
	<-ready
	c.Send("second")
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	return second
}

// readSecondFrame is the peer of secondFrame. It reads the first frame. If
// ping is true, it sends a ping and waits for the pong. Then it closes
// ready and returns the bytes of the second frame.
func readSecondFrame(server net.Conn, ping bool, ready chan<- struct{}) ([]byte, error) {
	var raw bytes.Buffer
	r := io.TeeReader(server, &raw)
	if _, err := readFrame(r, true); err != nil {
		return nil, err
	}
	if ping {
		ping := frame{fin: true, opcode: OpcodePing, payload: []byte("p")}
		if err := writeFrame(server, nil, ping, false); err != nil {
			return nil, err
		}
		f, err := readFrame(r, true)
		if err != nil {
			return nil, fmt.Errorf("read the pong: %w", err)
		}
		if f.opcode != OpcodePong {
			return nil, fmt.Errorf("got a %s frame, want a pong", f.opcode)
		}
	}
	start := raw.Len()
	close(ready)
	if _, err := readFrame(r, true); err != nil {
		return nil, err
	}
	return bytes.Clone(raw.Bytes()[start:]), nil
}

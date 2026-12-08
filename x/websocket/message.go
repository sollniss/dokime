package websocket

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/sollniss/dokime/assertion"
	"github.com/sollniss/dokime/ext"
)

// MessageType is the type of a data message: text or binary.
type MessageType int

// The 2 types of a data message.
const (
	MessageText MessageType = iota + 1
	MessageBinary
)

func (t MessageType) String() string {
	switch t {
	case MessageText:
		return "text"
	case MessageBinary:
		return "binary"
	default:
		return fmt.Sprintf("message type %d", int(t))
	}
}

// opcode returns the opcode of the first frame of a message of this type.
func (t MessageType) opcode() Opcode {
	if t == MessageBinary {
		return OpcodeBinary
	}
	return OpcodeText
}

// received is a data message in the queue of a connection.
type received struct {
	typ  MessageType
	data []byte
	// seq is the position of the message on the connection. The first
	// message has seq 1.
	seq int
}

// MessageMixin is the type constraint for the message types of this package.
// Only a type that embeds [MessageBase] implements it.
type MessageMixin interface {
	isMessageMixin()
}

// MessageBase has the assertion methods that all message types share. Each
// message struct must embed MessageBase[*Self]. Once an assertion on a message
// fails, the later assertions on the same message do nothing.
type MessageBase[Self MessageMixin] struct {
	// Type is the type of the message.
	Type MessageType
	// Data is the payload of the message. For a text message, Data is UTF-8.
	Data []byte

	// Owner is the composite message. The methods of a mixin return it.
	Owner Self
	// Chain is the failure chain that all assertions on the message share.
	Chain *assertion.Chain

	// mixin is the base of the mixins for every protocol. Its Payload.Body is
	// the payload of the message.
	mixin ext.MixinBase[Self]
}

func (m *MessageBase[Self]) isMessageMixin() {}

func bindMessage[M MessageMixin](c *ConnOf[M], r received) M {
	chain := assertion.NewChain(c.t, "websocket: message "+strconv.Itoa(r.seq)).
		WithDump(func() string {
			return fmt.Sprintf("\n%s %s%s", r.typ, describePayload(r.typ, r.data), c.renderLog())
		})
	payload := &assertion.Payload{T: c.t, Body: r.data}
	return ext.Compose(func(b *MessageBase[M], self M) *ext.MixinBase[M] {
		b.Type, b.Data, b.Owner, b.Chain = r.typ, r.data, self, chain
		b.mixin = ext.MixinBase[M]{Payload: payload, Owner: self, Chain: chain}
		return &b.mixin
	})
}

// String returns the payload as a string.
func (m *MessageBase[Self]) String() string { return string(m.Data) }

// Text fails the test if the message is not a text message with exactly the
// given payload.
func (m *MessageBase[Self]) Text(want string) Self {
	m.mixin.Payload.T.Helper()
	if m.Chain.Failed() {
		return m.Owner
	}
	if m.Type != MessageText {
		m.Chain.Derive("Text").Failf("assert", "the message is a %s message", m.Type)
		return m.Owner
	}
	if got := string(m.Data); got != want {
		m.Chain.Derive("Text").Failf("assert", "got %q, want %q", got, want)
	}
	return m.Owner
}

// Bytes fails the test if the message is not a binary message with exactly
// the given payload.
func (m *MessageBase[Self]) Bytes(want []byte) Self {
	m.mixin.Payload.T.Helper()
	if m.Chain.Failed() {
		return m.Owner
	}
	if m.Type != MessageBinary {
		m.Chain.Derive("Bytes").Failf("assert", "the message is a %s message", m.Type)
		return m.Owner
	}
	if !bytes.Equal(m.Data, want) {
		m.Chain.Derive("Bytes").Failf("assert", "got %x, want %x", m.Data, want)
	}
	return m.Owner
}

// OfType fails the test if the message does not have the given type.
func (m *MessageBase[Self]) OfType(want MessageType) Self {
	m.mixin.Payload.T.Helper()
	if m.Chain.Failed() {
		return m.Owner
	}
	if m.Type != want {
		m.Chain.Derive("OfType").Failf("assert", "the message is a %s message, want %s", m.Type, want)
	}
	return m.Owner
}

// As decodes the payload as JSON into v. If the payload is not valid JSON for
// v, As fails the test and stops it. If an assertion on this message failed
// before, As also stops the test, because the code after As reads v.
func (m *MessageBase[Self]) As(v any) Self {
	m.mixin.Payload.T.Helper()
	m.Chain.Decode("As", func() error {
		if err := json.Unmarshal(m.Data, v); err != nil {
			return fmt.Errorf("decode JSON into %T: %w", v, err)
		}
		return nil
	})
	return m.Owner
}

// Check calls each given [assertion.PayloadCheck] with the payload of the
// message. If a function returns an error, Check fails the test with the
// message of the error and calls no more functions.
func (m *MessageBase[Self]) Check(fns ...assertion.PayloadCheck) Self {
	m.mixin.Payload.T.Helper()
	m.Chain.Check(m.mixin.Payload, fns...)
	return m.Owner
}

// DefaultMessage is the message without extensions.
type DefaultMessage struct {
	MessageBase[*DefaultMessage]
}

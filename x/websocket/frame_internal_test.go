package websocket

import (
	"bytes"
	"strings"
	"testing"
)

func TestCheckClose_ValidatesCodeAndReason(t *testing.T) {
	ok := []struct {
		code   StatusCode
		reason string
	}{
		{StatusNormalClosure, ""},
		{StatusNormalClosure, strings.Repeat("x", maxCloseReason)},
		{StatusNoStatusReceived, ""},
		{4000, "app"},
	}
	for _, c := range ok {
		if problem := checkClose(c.code, c.reason); problem != "" {
			t.Errorf("checkClose(%d, %d bytes) = %q, want no problem", c.code, len(c.reason), problem)
		}
	}
	bad := []struct {
		code   StatusCode
		reason string
	}{
		{StatusNormalClosure, strings.Repeat("x", maxCloseReason+1)},
		{StatusNormalClosure, "\xff"},
		{StatusNoStatusReceived, "reason"},
		{StatusAbnormalClosure, ""},
		{1015, ""},
		{0, ""},
	}
	for _, c := range bad {
		if problem := checkClose(c.code, c.reason); problem == "" {
			t.Errorf("checkClose(%d, %q) = no problem, want one", c.code, c.reason)
		}
	}
}

func TestClosePayload_NoStatusCodeIsEmpty(t *testing.T) {
	if p := closePayload(StatusNoStatusReceived, ""); len(p) != 0 {
		t.Errorf("closePayload(1005) = %x, want an empty payload", p)
	}
	if p := closePayload(StatusNormalClosure, "bye"); !bytes.Equal(p, []byte{0x03, 0xE8, 'b', 'y', 'e'}) {
		t.Errorf("closePayload(1000, bye) = %x", p)
	}
}

func TestDecodeClose_RejectsInvalidCode(t *testing.T) {
	for _, code := range []StatusCode{0, 999, 1004, StatusNoStatusReceived, StatusAbnormalClosure, 1015, 2999, 5000} {
		if _, _, err := decodeClose(encodeClose(code, "")); err == nil {
			t.Errorf("decodeClose(%d): no error", code)
		}
	}
	for _, code := range []StatusCode{StatusNormalClosure, StatusProtocolError, StatusInternalError, 1014, 3000, 4999} {
		got, _, err := decodeClose(encodeClose(code, "bye"))
		if err != nil || got != code {
			t.Errorf("decodeClose(%d) = %d, %v", code, got, err)
		}
	}
}

func TestWriteFrame_OpcodeKeepsFinAndReservedBits(t *testing.T) {
	var buf bytes.Buffer
	if err := writeFrame(&buf, nil, frame{fin: false, opcode: Opcode(0x7F)}, false); err != nil {
		t.Fatal(err)
	}
	if got := buf.Bytes()[0]; got != 0x0F {
		t.Errorf("first byte = %#x, want 0x0f", got)
	}
}

func TestFragments_RejectsLargeMessage(t *testing.T) {
	var m fragments
	big := make([]byte, maxMessageSize/2+1)
	if err := m.add(frame{opcode: OpcodeBinary, payload: big}); err != nil {
		t.Fatal(err)
	}
	err := m.add(frame{opcode: OpcodeContinuation, payload: big})
	if err == nil || !strings.Contains(err.Error(), "more than") {
		t.Errorf("add = %v, want an error for the size", err)
	}
}

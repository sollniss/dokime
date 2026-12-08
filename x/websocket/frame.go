// This file contains the frame codec of RFC 6455.

package websocket

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"unicode/utf8"
)

// Opcode is the type of a frame, from section 5.2 of RFC 6455.
type Opcode byte

// The opcodes of RFC 6455. [ConnOf.RawFrame] also accepts any other value up
// to 0xF, so a test can send a frame that a server must reject. An opcode has
// 4 bits, so the encoder ignores the higher bits.
const (
	OpcodeContinuation Opcode = 0x0
	OpcodeText         Opcode = 0x1
	OpcodeBinary       Opcode = 0x2
	OpcodeClose        Opcode = 0x8
	OpcodePing         Opcode = 0x9
	OpcodePong         Opcode = 0xA
)

func (op Opcode) String() string {
	switch op {
	case OpcodeContinuation:
		return "continuation"
	case OpcodeText:
		return "text"
	case OpcodeBinary:
		return "binary"
	case OpcodeClose:
		return "close"
	case OpcodePing:
		return "ping"
	case OpcodePong:
		return "pong"
	default:
		return fmt.Sprintf("opcode %#x", byte(op))
	}
}

func (op Opcode) control() bool { return op >= OpcodeClose }

// StatusCode is the status code of a close frame, from section 7.4 of
// RFC 6455.
type StatusCode int

// The status codes of RFC 6455 that a test usually needs.
const (
	StatusNormalClosure    StatusCode = 1000
	StatusGoingAway        StatusCode = 1001
	StatusProtocolError    StatusCode = 1002
	StatusUnsupportedData  StatusCode = 1003
	StatusNoStatusReceived StatusCode = 1005
	StatusAbnormalClosure  StatusCode = 1006
	StatusInvalidPayload   StatusCode = 1007
	StatusPolicyViolation  StatusCode = 1008
	StatusMessageTooBig    StatusCode = 1009
	StatusInternalError    StatusCode = 1011
)

// maxFrameSize limits the payload of 1 frame, so a wrong length in a frame
// cannot use all memory of the test.
const maxFrameSize = 32 << 20

type frame struct {
	fin     bool
	opcode  Opcode
	payload []byte
}

// writeFrame encodes 1 frame and writes it to w. If mask is true, writeFrame
// masks the frame with a key from rng. The caller holds the write lock.
func writeFrame(w io.Writer, rng *rand.Rand, f frame, mask bool) error {
	n := len(f.payload)
	buf := make([]byte, 0, 14+n)
	// An opcode with more than 4 bits must not set the FIN bit and the
	// reserved bits.
	b0 := byte(f.opcode) & 0x0F
	if f.fin {
		b0 |= 0x80
	}
	buf = append(buf, b0)
	var maskBit byte
	if mask {
		maskBit = 0x80
	}
	switch {
	case n < 126:
		buf = append(buf, maskBit|byte(n))
	case n <= 0xFFFF:
		buf = append(buf, maskBit|126)
		buf = binary.BigEndian.AppendUint16(buf, uint16(n))
	default:
		buf = append(buf, maskBit|127)
		buf = binary.BigEndian.AppendUint64(buf, uint64(n))
	}
	if !mask {
		buf = append(buf, f.payload...)
		_, err := w.Write(buf)
		return err
	}
	var key [4]byte
	binary.BigEndian.PutUint32(key[:], rng.Uint32())
	buf = append(buf, key[:]...)
	start := len(buf)
	buf = append(buf, f.payload...)
	maskBytes(buf[start:], key)
	_, err := w.Write(buf)
	return err
}

// readFrame reads 1 frame from r. If fromClient is true, readFrame removes the
// mask. readFrame returns an error for a frame that breaks a rule of the
// protocol:
//
//   - a wrong mask bit for the side that sent the frame
//   - a frame with a reserved bit
//   - a control frame with more than 125 bytes
//   - a control frame that is a fragment
func readFrame(r io.Reader, fromClient bool) (frame, error) {
	var hdr [2]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return frame{}, err
	}
	f := frame{fin: hdr[0]&0x80 != 0, opcode: Opcode(hdr[0] & 0x0F)}
	if hdr[0]&0x70 != 0 {
		return frame{}, errors.New("the peer set a reserved bit in a frame")
	}
	masked := hdr[1]&0x80 != 0
	if masked && !fromClient {
		return frame{}, errors.New("the server masked a frame")
	}
	if !masked && fromClient {
		return frame{}, errors.New("the client did not mask a frame")
	}
	n, err := readLength(r, hdr[1]&0x7F)
	if err != nil {
		return frame{}, err
	}
	if f.opcode.control() && (n > 125 || !f.fin) {
		return frame{}, fmt.Errorf("the peer sent an invalid %s frame: %d bytes, fin=%t", f.opcode, n, f.fin)
	}
	if n > maxFrameSize {
		return frame{}, fmt.Errorf("the peer sent a frame of %d bytes, the limit is %d", n, maxFrameSize)
	}
	var key [4]byte
	if masked {
		if _, err = io.ReadFull(r, key[:]); err != nil {
			return frame{}, err
		}
	}
	f.payload = make([]byte, n)
	if _, err = io.ReadFull(r, f.payload); err != nil {
		return frame{}, err
	}
	if masked {
		maskBytes(f.payload, key)
	}
	return f, nil
}

// maskBytes changes p to p XOR the repeating key, 8 bytes in each step.
func maskBytes(p []byte, key [4]byte) {
	k := uint64(binary.LittleEndian.Uint32(key[:]))
	k |= k << 32
	for len(p) >= 8 {
		binary.LittleEndian.PutUint64(p, binary.LittleEndian.Uint64(p)^k)
		p = p[8:]
	}
	for i := range p {
		p[i] ^= key[i&3]
	}
}

// readLength reads the rest of the length field. The first 7 bits of the
// length are in short.
func readLength(r io.Reader, short byte) (uint64, error) {
	switch short {
	case 126:
		var b [2]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return 0, err
		}
		return uint64(binary.BigEndian.Uint16(b[:])), nil
	case 127:
		var b [8]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return 0, err
		}
		return binary.BigEndian.Uint64(b[:]), nil
	default:
		return uint64(short), nil
	}
}

// maxCloseReason is the longest reason of a close frame. The payload of a
// control frame has at most 125 bytes. The status code takes 2 of them.
const maxCloseReason = 123

func encodeClose(code StatusCode, reason string) []byte {
	p := make([]byte, 0, 2+len(reason))
	p = binary.BigEndian.AppendUint16(p, uint16(code)) //nolint:gosec // A status code has 2 bytes.
	return append(p, reason...)
}

// closePayload returns an empty payload for the code 1005, because no frame
// can hold that code.
func closePayload(code StatusCode, reason string) []byte {
	if code == StatusNoStatusReceived {
		return nil
	}
	return encodeClose(code, reason)
}

// checkClose returns the problem of a close frame with the given code and
// reason. If the frame follows the protocol, checkClose returns "".
func checkClose(code StatusCode, reason string) string {
	switch {
	case code == StatusNoStatusReceived && reason != "":
		return "a close frame without a status code cannot hold a reason"
	case code != StatusNoStatusReceived && !validWireCode(code):
		return fmt.Sprintf("the status code %d is not valid in a close frame; use RawFrame to send it", code)
	case len(reason) > maxCloseReason:
		return fmt.Sprintf("the reason has %d bytes, the limit is %d", len(reason), maxCloseReason)
	case !utf8.ValidString(reason):
		return "the reason is not UTF-8"
	}
	return ""
}

// decodeClose returns the status code and the reason of a close frame. The
// protocol gives a close frame without a payload the code 1005.
func decodeClose(p []byte) (StatusCode, string, error) {
	if len(p) == 0 {
		return StatusNoStatusReceived, "", nil
	}
	if len(p) == 1 {
		return 0, "", errors.New("the peer sent a close frame with 1 byte of payload")
	}
	code := StatusCode(binary.BigEndian.Uint16(p))
	if !validWireCode(code) {
		return 0, "", fmt.Errorf("the peer sent a close frame with the invalid status code %d", code)
	}
	reason := string(p[2:])
	if !utf8.ValidString(reason) {
		return 0, "", errors.New("the peer sent a close reason that is not UTF-8")
	}
	return code, reason, nil
}

// validWireCode reports whether a close frame can hold the status code.
// The codes come from section 7.4 of RFC 6455 and the IANA registry. The codes
// from 3000 to 4999 are for libraries and applications.
func validWireCode(code StatusCode) bool {
	switch {
	case code >= 1000 && code <= 1003,
		code >= 1007 && code <= 1014,
		code >= 3000 && code <= 4999:
		return true
	}
	return false
}

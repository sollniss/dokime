package grpcenv

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/assertion"
	"github.com/sollniss/dokime/ext"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// Response is the record of a completed RPC: the response messages, the
// status, and the test handle. Extensions and a [CheckFunc] read it. A test
// body usually uses a response type, for example [DefaultResponse].
type Response struct {
	// T is the test handle of the assertions.
	T dokime.TestingT
	// Method is the full method path of the RPC, for example
	// "/pay.Billing/Charge". If the record of the RPC has no method, Method
	// is empty.
	Method string
	// Message is the response message of a unary RPC or of a client stream.
	// If the RPC returned no message, Message is nil or a nil pointer. Use
	// [Response.HasMessage] for this check.
	Message proto.Message
	// Messages holds the messages of a server stream or of a bidirectional
	// stream, in the order in which they arrived.
	Messages []proto.Message
	// Status is the gRPC status of the RPC. If the RPC returned no error,
	// Status has the code codes.OK. Status is never nil.
	Status *status.Status
	// Request is the request message of a unary RPC that the test sent
	// through a session, or that the application sent to a fake upstream.
	// Otherwise, Request is nil.
	Request proto.Message
	// Header and Trailer are the response metadata of the RPC. A session
	// records them for the RPCs that the test sends through it.
	Header, Trailer metadata.MD

	stream      bool
	hasMetadata bool
	// renderer is nil for the default failure renderer.
	renderer FailureRenderer
}

// Stream reports whether the record is the record of a server stream or of a
// bidirectional stream. Then the messages are in Messages, not in Message.
func (r *Response) Stream() bool { return r.stream }

// HasMessage reports whether Message holds a valid message. A failed unary
// RPC usually has no message.
func (r *Response) HasMessage() bool {
	return validMessage(r.Message)
}

func newRecord(t dokime.TestingT, msg proto.Message, err error) *Response {
	return &Response{T: t, Message: msg, Status: statusOf(err)}
}

func newStreamRecord(t dokime.TestingT, st *status.Status) *Response {
	return &Response{T: t, Messages: []proto.Message{}, Status: st, stream: true}
}

// maxDumpMessage is the maximum number of bytes of a message in the failure
// output.
const maxDumpMessage = 2048

// dump creates the failure output that the chain appends to the failure
// messages.
func (r *Response) dump() string {
	if r.renderer != nil {
		return r.renderer.Render(r)
	}
	return r.defaultDump()
}

func (r *Response) defaultDump() string {
	var sb strings.Builder
	sb.WriteString("\n--- failed RPC ---\n")
	if r.Method != "" {
		sb.WriteString("method:   ")
		sb.WriteString(r.Method)
		sb.WriteByte('\n')
	}
	if r.Request != nil {
		sb.WriteString("request:  ")
		writeDumpMessage(&sb, r.Request)
		sb.WriteByte('\n')
	}
	writeDumpMetadata(&sb, "header:  ", r.Header)
	writeDumpMetadata(&sb, "trailer: ", r.Trailer)
	sb.WriteString("status:   ")
	sb.WriteString(r.Status.Code().String())
	if msg := r.Status.Message(); msg != "" {
		sb.WriteString(": ")
		sb.WriteString(msg)
	}
	if !r.stream {
		sb.WriteString("\nmessage:  ")
		writeDumpMessage(&sb, r.Message)
		return sb.String()
	}
	sb.WriteString("\nmessages: ")
	sb.WriteString(strconv.Itoa(len(r.Messages)))
	for i, m := range r.Messages {
		sb.WriteString("\n  [")
		sb.WriteString(strconv.Itoa(i))
		sb.WriteString("] ")
		writeDumpMessage(&sb, m)
	}
	return sb.String()
}

func writeDumpMessage(sb *strings.Builder, m proto.Message) {
	text := formatProto(m)
	if len(text) > maxDumpMessage {
		sb.WriteString(text[:maxDumpMessage])
		sb.WriteString(" ... (")
		sb.WriteString(strconv.Itoa(len(text)))
		sb.WriteString(" bytes total)")
		return
	}
	sb.WriteString(text)
}

func formatProto(m proto.Message) string {
	if !validMessage(m) {
		return "<nil>"
	}
	return fmt.Sprintf("%+v", m)
}

func newResponseChain(rec *Response) *assertion.Chain {
	return assertion.NewChain(rec.T, responseChainNames...).WithDump(rec.dump)
}

// responseChainNames is read-only, because all chains share it.
//
//nolint:gochecknoglobals // A read-only value.
var responseChainNames = []string{"grpcenv"}

// CheckFunc is an assertion on the record of an RPC that you give to
// [ResponseBase.Check]. It returns an error if the response is incorrect.
type CheckFunc = func(*Response) error

// ProtoEquals returns a [CheckFunc] that compares the response message with
// expected through proto.Equal.
//
// If the RPC failed and has no response message, the check fails with the
// status of the RPC. To test a status, use [ResponseBase.Code].
func ProtoEquals(expected proto.Message) CheckFunc {
	return func(r *Response) error {
		if r.stream {
			return errors.New("ProtoEquals: the response is a stream: use ProtoSliceEquals")
		}
		if !r.HasMessage() && r.Status.Code() != codes.OK {
			return fmt.Errorf("no message to compare: the RPC failed with %v: %s",
				r.Status.Code(), r.Status.Message())
		}
		if proto.Equal(r.Message, expected) {
			return nil
		}
		return fmt.Errorf("proto message mismatch:\n  got:  %s\n  want: %s",
			formatProto(r.Message), formatProto(expected))
	}
}

// ProtoSliceEquals returns a [CheckFunc] that compares the messages of a
// stream with expected through proto.Equal.
func ProtoSliceEquals[T proto.Message](expected []T) CheckFunc {
	return func(r *Response) error {
		if !r.stream {
			return errors.New("ProtoSliceEquals: the response is not a stream: use ProtoEquals")
		}
		if len(r.Messages) != len(expected) {
			return fmt.Errorf("proto slice length mismatch: got %d, want %d", len(r.Messages), len(expected))
		}
		for i := range expected {
			if !proto.Equal(r.Messages[i], expected[i]) {
				return fmt.Errorf("proto slice mismatch at index %d:\n  got:  %s\n  want: %s",
					i, formatProto(r.Messages[i]), formatProto(expected[i]))
			}
		}
		return nil
	}
}

// ResponseMixin is the type constraint for the response types of this
// package. Only a type that embeds [ResponseBase] implements it.
type ResponseMixin interface {
	record() (*Response, *assertion.Chain)
}

// ResponseBase has the assertion methods that all response types of this
// package share. Each response struct must embed ResponseBase[*Self]. An
// extension type embeds *ResponseBase[Self]. The same response type holds
// unary responses and stream responses. After an assertion on a response
// fails, later assertions on the same response do nothing.
type ResponseBase[Self ResponseMixin] struct {
	// Response is the record of the RPC.
	Response *Response

	// Owner is the composite response. The methods of a mixin return it.
	Owner Self
	// Chain is the failure chain that all assertions on the response share.
	Chain *assertion.Chain

	// mixin is the base of the mixins for every protocol. Its Payload.Body is
	// the JSON form of the messages. The JSON has the cost of a protojson
	// encode, so the Payload exists only for a reader. If the response type
	// has a mixin that embeds *ext.MixinBase, [ResponseBase.bind] creates the
	// Payload. If not, the Payload stays nil until [ResponseBase.Check] gets
	// its first [assertion.PayloadCheck].
	mixin ext.MixinBase[Self]
	// payloadOnce lets the method payload create the Payload of the field
	// mixin only 1 time.
	payloadOnce sync.Once
}

// payload returns the payload of the response. Its Body is the JSON form of
// the messages.
func (b *ResponseBase[Self]) payload() *assertion.Payload {
	b.payloadOnce.Do(func() {
		if b.mixin.Payload == nil {
			b.mixin.Payload = &assertion.Payload{T: b.Response.T, Body: b.Response.jsonBody()}
		}
	})
	return b.mixin.Payload
}

func (b *ResponseBase[Self]) record() (*Response, *assertion.Chain) {
	return b.Response, b.Chain
}

// bind creates the JSON of the messages only if withMixins is true, because
// only a mixin reads the JSON.
func (b *ResponseBase[Self]) bind(rec *Response, chain *assertion.Chain, self Self, withMixins bool) {
	b.Response, b.Chain, b.Owner = rec, chain, self
	if !withMixins {
		return
	}
	b.mixin = ext.MixinBase[Self]{
		Payload: &assertion.Payload{T: rec.T, Body: rec.jsonBody()},
		Owner:   self,
		Chain:   chain,
	}
}

// Code checks that the gRPC status code is the given code. For a stream, the
// status is the status at the end of the stream.
func (b *ResponseBase[Self]) Code(want codes.Code) Self {
	b.Response.T.Helper()
	if b.Chain.Failed() {
		return b.Owner
	}
	if got := b.Response.Status.Code(); got != want {
		b.Chain.Derive(fmt.Sprintf("Code(%v)", want)).Failf("assert",
			"expected status code %v, got %v: %s", want, got, b.Response.Status.Message())
	}
	return b.Owner
}

// StatusMessage checks that the gRPC status message is the given message.
func (b *ResponseBase[Self]) StatusMessage(want string) Self {
	b.Response.T.Helper()
	if b.Chain.Failed() {
		return b.Owner
	}
	if got := b.Response.Status.Message(); got != want {
		b.Chain.Derive("StatusMessage").Failf("assert", "expected status message %q, got %q", want, got)
	}
	return b.Owner
}

// Header checks that the response header of the RPC has the given value for
// the key. Header compares the first value of the key. A session records the
// header only for the RPCs that the test sends through it. For other RPCs,
// Header fails.
func (b *ResponseBase[Self]) Header(key, want string) Self {
	b.Response.T.Helper()
	checkMetadata(b.Response, b.Chain, "Header", b.Response.Header, key, want)
	return b.Owner
}

// Trailer checks that the response trailer of the RPC has the given value for
// the key, as [ResponseBase.Header] checks the header.
func (b *ResponseBase[Self]) Trailer(key, want string) Self {
	b.Response.T.Helper()
	checkMetadata(b.Response, b.Chain, "Trailer", b.Response.Trailer, key, want)
	return b.Owner
}

func checkMetadata(rec *Response, chain *assertion.Chain, op string, md metadata.MD, key, want string) {
	rec.T.Helper()
	if chain.Failed() {
		return
	}
	// Derive the step only for a failure.
	step := func() *assertion.Chain { return chain.Derive(op + "(" + key + ")") }
	if !rec.hasMetadata {
		step().Failf("assert", "dokime has no record of the response metadata of this RPC")
		return
	}
	got := ""
	if vals := md.Get(key); len(vals) > 0 {
		got = vals[0]
	}
	if got != want {
		step().Failf("assert", "expected %q, got %q", want, got)
	}
}

// Count checks that a stream received n messages. On a unary response, Count
// fails the test.
func (b *ResponseBase[Self]) Count(n int) Self {
	b.Response.T.Helper()
	if b.Chain.Failed() {
		return b.Owner
	}
	if !b.Response.stream {
		b.Chain.Derive("Count("+strconv.Itoa(n)+")").Failf("assert", "the response is not a stream")
		return b.Owner
	}
	if got := len(b.Response.Messages); got != n {
		b.Chain.Derive("Count("+strconv.Itoa(n)+")").Failf("assert", "expected %d messages, got %d", n, got)
	}
	return b.Owner
}

// Check calls each given function in the given order. A function is a
// [CheckFunc], which gets the [*Response], or a [assertion.PayloadCheck], which
// gets the JSON form of the messages as the body. All functions of 1 call
// have the same type. If a function returns an error, Check fails the test
// with the message of the error and calls no more functions. Check also calls
// the functions for a failed RPC, so a function can check the details of the
// status.
//
// The body of a [assertion.PayloadCheck] is empty for an RPC without a message,
// and for a message that is not a [proto.Message].
func (b *ResponseBase[Self]) Check[F CheckFunc | assertion.PayloadCheck](fns ...F) Self {
	b.Response.T.Helper()
	switch fns := any(fns).(type) {
	case []CheckFunc:
		b.Chain.Check(b.Response, fns...)
	case []assertion.PayloadCheck:
		b.Chain.Check(b.payload(), fns...)
	}
	return b.Owner
}

// As stores the response message in dest. For a unary response, dest is a
// pointer to a variable of the message type, for example **userpb.User. For a
// stream, dest is a pointer to a slice of the message type. If the message
// has another type, or if the RPC returned no message, As fails the test and
// stops it.
func (b *ResponseBase[Self]) As(dest any) Self {
	b.Response.T.Helper()
	b.Chain.Decode("As", func() error { return storeMessages(b.Response, dest) })
	return b.Owner
}

// DetailAs stores the first detail of the status with the message type of
// dest in dest, for example a google.rpc.ErrorInfo. dest is a pointer to a
// variable of the message type. If the status has no detail of this type,
// DetailAs fails the test and stops it.
func (b *ResponseBase[Self]) DetailAs(dest any) Self {
	b.Response.T.Helper()
	b.Chain.Decode("DetailAs", func() error { return storeDetail(b.Response.Status, dest) })
	return b.Owner
}

func storeDetail(st *status.Status, dest any) error {
	dv := reflect.ValueOf(dest)
	if dv.Kind() != reflect.Pointer || dv.IsNil() {
		return fmt.Errorf("dest must be a non-nil pointer, got %T", dest)
	}
	target := dv.Elem()
	var types []string
	for _, d := range st.Details() {
		if err, ok := d.(error); ok {
			// The client has no registered type for this detail.
			types = append(types, err.Error())
			continue
		}
		v := reflect.ValueOf(d)
		if v.Type().AssignableTo(target.Type()) {
			target.Set(v)
			return nil
		}
		types = append(types, v.Type().String())
	}
	if len(types) == 0 {
		return fmt.Errorf("the status %v has no details, dest holds %s", st.Code(), target.Type())
	}
	return fmt.Errorf("the status %v has no detail of type %s, the details are %s",
		st.Code(), target.Type(), strings.Join(types, ", "))
}

func storeMessages(rec *Response, dest any) error {
	dv := reflect.ValueOf(dest)
	if dv.Kind() != reflect.Pointer || dv.IsNil() {
		return fmt.Errorf("dest must be a non-nil pointer, got %T", dest)
	}
	target := dv.Elem()
	if !rec.stream {
		if !rec.HasMessage() {
			return fmt.Errorf("the RPC returned no message: %v: %s", rec.Status.Code(), rec.Status.Message())
		}
		return assign(target, rec.Message)
	}
	if target.Kind() != reflect.Slice {
		return fmt.Errorf("the response is a stream: dest must point to a slice, got %T", dest)
	}
	out := reflect.MakeSlice(target.Type(), len(rec.Messages), len(rec.Messages))
	for i, m := range rec.Messages {
		if err := assign(out.Index(i), m); err != nil {
			return fmt.Errorf("message %d: %w", i, err)
		}
	}
	target.Set(out)
	return nil
}

func assign(target reflect.Value, m proto.Message) error {
	mv := reflect.ValueOf(m)
	if !mv.IsValid() || !mv.Type().AssignableTo(target.Type()) {
		return fmt.Errorf("the message is %T, dest holds %s", m, target.Type())
	}
	target.Set(mv)
	return nil
}

// DefaultResponse is the response without extensions. The session types
// [Session] and [ClientSession] return it.
type DefaultResponse struct {
	ResponseBase[*DefaultResponse]
}

// bindResponse creates a composite response R and binds rec and chain into
// its base and its extensions.
func bindResponse[R ResponseMixin](rec *Response, chain *assertion.Chain) R {
	withMixins := ext.Embeds[R, ResponseBase[R], ext.MixinBase[R]]()
	return ext.Compose(func(b *ResponseBase[R], self R) *ext.MixinBase[R] {
		b.bind(rec, chain, self, withMixins)
		return &b.mixin
	})
}

// validMessage reports whether m is a message with a value. It is false for a
// nil interface, for a nil pointer, and for a message type without reflection.
func validMessage(m proto.Message) bool {
	if m == nil {
		return false
	}
	pr := m.ProtoReflect()
	return pr != nil && pr.IsValid()
}

// jsonOptions emits the fields with zero values too, so that a JSON path
// finds each field of the message.
//
//nolint:gochecknoglobals // A fixed set of options.
var jsonOptions = protojson.MarshalOptions{EmitUnpopulated: true}

// jsonBody returns the JSON form of the message, or the JSON array of the
// messages of a stream. If the RPC has no message, jsonBody returns nil.
func (r *Response) jsonBody() []byte {
	if !r.stream {
		if !r.HasMessage() {
			return nil
		}
		b, err := jsonOptions.Marshal(r.Message)
		if err != nil {
			return nil
		}
		return b
	}
	var buf bytes.Buffer
	buf.WriteByte('[')
	for i, m := range r.Messages {
		if i > 0 {
			buf.WriteByte(',')
		}
		b, err := jsonOptions.Marshal(m)
		if err != nil || !validMessage(m) {
			b = []byte("null")
		}
		buf.Write(b)
	}
	buf.WriteByte(']')
	return buf.Bytes()
}

func writeDumpMetadata(sb *strings.Builder, label string, md metadata.MD) {
	for _, k := range slices.Sorted(maps.Keys(md)) {
		for _, v := range md[k] {
			sb.WriteString(label)
			sb.WriteByte(' ')
			sb.WriteString(k)
			sb.WriteString(": ")
			sb.WriteString(v)
			sb.WriteByte('\n')
		}
	}
}

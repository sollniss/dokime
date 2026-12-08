package jsonq

import (
	"encoding/json"
	"strconv"
	"time"

	"github.com/tidwall/gjson"

	"github.com/sollniss/dokime/assertion"
	"github.com/sollniss/dokime/ext"
)

// JSONExt is the response mixin that adds [JSONExt.JSON] queries with gjson
// paths. The assertions return the composite response type.
type JSONExt[Self any] struct {
	*ext.MixinBase[Self]
}

// JSONRooter gives the root of a JSON envelope. If the response type
// implements it, [JSONExt.JSON] reads each path below the root. The check
// functions and [Of] have no root.
type JSONRooter interface {
	JSONRoot() string
}

// JSON queries the response body with a gjson path below the root of
// [JSONRooter] and returns a [JSONAsserter]. If the body is invalid JSON,
// every assertion on the [JSONAsserter] fails. For a body of JSON Lines, use
// [JSONExt.JSONLines]. A gjson path that starts with "..", for example "..#",
// also reads JSON Lines, without the root.
func (e *JSONExt[Self]) JSON(path string) *JSONAsserter[Self] {
	a := &JSONAsserter[Self]{
		base:  e.MixinBase,
		chain: e.Chain.DeriveCall("JSON", path),
		path:  path,
	}
	if r, ok := any(e.Owner).(JSONRooter); ok && !isLinesPath(path) {
		a.root = r.JSONRoot()
	}
	if a.invalid = invalidFor(e.Payload, path); a.invalid == "" {
		a.result = gjson.GetBytes(queryBody(e.Payload, path), joinPath(a.root, path))
	}
	return a
}

// root returns the root of [JSONRooter] of the owner, or "".
func (e *JSONExt[Self]) root() string {
	if r, ok := any(e.Owner).(JSONRooter); ok {
		return r.JSONRoot()
	}
	return ""
}

// joinPath returns the gjson path of path below root.
func joinPath(root, path string) string {
	switch {
	case root == "":
		return path
	case path == "":
		return root
	}
	return root + "." + path
}

// JSONAsserter runs assertions on the value that the gjson path selects. Every
// assertion method takes the correct value and returns Self, so the response
// chain continues. After an assertion on the response fails, later assertions
// on the same response do nothing.
type JSONAsserter[Self any] struct {
	base   *ext.MixinBase[Self]
	chain  *assertion.Chain
	result gjson.Result
	path   string
	// root is the root of [JSONRooter], or "".
	root string
	// invalid is the failure message for a body that the path cannot read,
	// or "".
	invalid string
}

// Get returns a [Getter] that reads the value and ends the chain.
func (a *JSONAsserter[Self]) Get() Getter {
	return Getter{t: a.base.Payload.T, chain: a.chain, result: a.result, invalid: a.invalid}
}

// None checks that the response body has no value at the path. A JSON
// null is a value, so None fails for it.
func (a *JSONAsserter[Self]) None() Self {
	a.base.Payload.T.Helper()
	switch {
	case a.chain.Failed():
	case a.invalid != "":
		a.chain.Derive("None").Failf("decode", "%s", a.invalid)
	case a.result.Exists():
		a.chain.Derive("None").Failf("assert", "expected no value, got %s", describe(a.result))
	}
	return a.base.Owner
}

// Exists checks that the response body has a value at the path.
func (a *JSONAsserter[Self]) Exists() Self {
	a.base.Payload.T.Helper()
	a.exists("Exists")
	return a.base.Owner
}

// Null checks that the value is the JSON null. If the body has no value at the
// path, the assertion fails, because an absent value is not the same as null.
func (a *JSONAsserter[Self]) Null() Self {
	a.base.Payload.T.Helper()
	return a.assert("Null", compareNull)
}

// String checks that the value is a string equal to the given string.
func (a *JSONAsserter[Self]) String(want string) Self {
	a.base.Payload.T.Helper()
	return a.assert("String", func(r gjson.Result) string { return compareString(r, want) })
}

// Int checks that the value is an integer equal to the given integer. The
// parameter can have any integer type, so a field or a variable needs no
// conversion.
func (a *JSONAsserter[Self]) Int[T Integer](want T) Self {
	a.base.Payload.T.Helper()
	return a.assert("Int", func(r gjson.Result) string { return compareInt(r, want) })
}

// Float checks that the value is a number exactly equal to the given number.
// If the value can be a little different, get it with [JSONAsserter.Get].
func (a *JSONAsserter[Self]) Float(want float64) Self {
	a.base.Payload.T.Helper()
	return a.assert("Float", func(r gjson.Result) string { return compareFloat(r, want) })
}

// Bool checks that the value is true or false and equal to the given value.
func (a *JSONAsserter[Self]) Bool(want bool) Self {
	a.base.Payload.T.Helper()
	return a.assert("Bool", func(r gjson.Result) string { return compareBool(r, want) })
}

// Equal checks that the value at the path has the same structure and values as
// the given value. The given value can be a struct with json struct tags, a
// map, or a slice. The key order has no effect. Equal compares numbers by
// value, so 1 and 1.0 are equal.
func (a *JSONAsserter[Self]) Equal(want any) Self {
	a.base.Payload.T.Helper()
	return a.assert("Equal", func(r gjson.Result) string { return compareEqual(r, want) })
}

// Count checks that the value is a JSON array with n elements.
func (a *JSONAsserter[Self]) Count(n int) Self {
	a.base.Payload.T.Helper()
	return a.assert("Count", func(r gjson.Result) string { return compareLen(r, n) })
}

// exists reports whether the assertion continues.
func (a *JSONAsserter[Self]) exists(op string) bool {
	a.base.Payload.T.Helper()
	if a.chain.Failed() {
		return false
	}
	if a.invalid != "" {
		a.chain.Derive(op).Failf("decode", "%s", a.invalid)
		return false
	}
	if !a.result.Exists() {
		if a.root != "" {
			a.chain.Derive(op).Failf("assert", "path not found below the root %q", a.root)
		} else {
			a.chain.Derive(op).Failf("assert", "path not found")
		}
		return false
	}
	return true
}

func (a *JSONAsserter[Self]) assert(op string, compare func(gjson.Result) string) Self {
	a.base.Payload.T.Helper()
	if a.exists(op) {
		if msg := compare(a.result); msg != "" {
			a.chain.Derive(op).Failf("assert", "%s", msg)
		}
	}
	return a.base.Owner
}

// Getter reads a JSON value and ends the chain. If the body has no value at the
// path or the type is incorrect, a Getter method fails the test and stops it.
// If an assertion on the response failed before, the method stops the test and
// records no new failure.
type Getter struct {
	t      assertion.TestingT
	chain  *assertion.Chain
	result gjson.Result
	// invalid is the failure message for a body that the path cannot read,
	// or "".
	invalid string
}

// Result returns the [gjson.Result] of the value, for queries that the other
// methods of the Getter do not support. Result never fails the test.
func (g Getter) Result() gjson.Result {
	return g.result
}

// String returns the value as a string.
func (g Getter) String() string {
	g.t.Helper()
	g.ensure("String")
	if g.result.Type != gjson.String {
		g.failf("String", "expected string, got %s", describe(g.result))
	}
	return g.result.Str
}

// Int returns the value as an int64. If the value is not an integer, Int fails
// the test and stops it.
func (g Getter) Int() int64 {
	g.t.Helper()
	g.ensure("Int")
	if g.result.Type != gjson.Number {
		g.failf("Int", "expected number, got %s", describe(g.result))
	}
	// Parse the raw bytes, so a value above 2^53 stays exact. Other forms, for
	// example "1e3", get their exact value from integerValue.
	if i, err := strconv.ParseInt(g.result.Raw, 10, 64); err == nil {
		return i
	}
	n, whole := integerValue(g.result.Raw)
	if !whole {
		g.failf("Int", "value %s is not a whole number", g.result.Raw)
	}
	if n == nil || !n.IsInt64() {
		g.failf("Int", "value %s does not fit in an int64", g.result.Raw)
	}
	return n.Int64()
}

// Float returns the value as a float64.
func (g Getter) Float() float64 {
	g.t.Helper()
	g.ensure("Float")
	if g.result.Type != gjson.Number {
		g.failf("Float", "expected number, got %s", describe(g.result))
	}
	return g.result.Num
}

// Bool returns the value as a bool.
func (g Getter) Bool() bool {
	g.t.Helper()
	g.ensure("Bool")
	if g.result.Type != gjson.True && g.result.Type != gjson.False {
		g.failf("Bool", "expected bool, got %s", describe(g.result))
	}
	return g.result.Bool()
}

// Time decodes the value as a [time.RFC3339] time and returns it. If Time
// cannot decode the value, it fails the test and stops it.
func (g Getter) Time() time.Time {
	g.t.Helper()
	g.ensure("Time")
	t, err := time.Parse(time.RFC3339, g.result.String())
	if err != nil {
		g.failf("Time", "could not parse %q as time: %v", g.result.String(), err)
	}
	return t
}

// As decodes the value at the path into dest, which must be a pointer. The json
// struct tags apply as in encoding/json.
func (g Getter) As(dest any) {
	g.t.Helper()
	g.ensure("As")
	if err := json.Unmarshal([]byte(g.result.Raw), dest); err != nil {
		g.failf("As", "failed to decode into %T: %v", dest, err)
	}
}

// Object decodes the value at the path into T and returns it.
func (g Getter) Object[T any]() T {
	g.t.Helper()
	var v T
	g.As(&v)
	return v
}

// Array decodes the value at the path into a slice of T and returns it.
func (g Getter) Array[T any]() []T {
	g.t.Helper()
	var v []T
	g.As(&v)
	return v
}

func (g Getter) failf(op, format string, args ...any) {
	g.t.Helper()
	g.chain.Derive(op).Failf("assert", format, args...)
	g.t.FailNow()
}

func (g Getter) ensure(op string) {
	g.t.Helper()
	if g.chain.Failed() {
		g.t.FailNow()
	}
	if g.invalid != "" {
		g.chain.Derive(op).Failf("decode", "%s", g.invalid)
		g.t.FailNow()
	}
	if !g.result.Exists() {
		g.failf(op, "path not found")
	}
}

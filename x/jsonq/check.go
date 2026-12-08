// This file contains the check functions. They provide the JSON assertions as
// [assertion.PayloadCheck] values for the Check method of each protocol, for
// example the Check method of an HTTP response.

package jsonq

import (
	"fmt"

	"github.com/tidwall/gjson"

	"github.com/sollniss/dokime/assertion"
)

// check creates the [assertion.PayloadCheck] of an assertion on the value at the
// path.
func check(path, op string, compare func(gjson.Result) string) assertion.PayloadCheck {
	return func(p *assertion.Payload) error {
		if msg := invalidFor(p, path); msg != "" {
			return failure(path, op, msg)
		}
		r := gjson.GetBytes(queryBody(p, path), path)
		if !r.Exists() {
			return failure(path, op, "path not found")
		}
		if msg := compare(r); msg != "" {
			return failure(path, op, msg)
		}
		return nil
	}
}

// failure creates the error of a check function. The message has the same
// start as the failure messages of the mixin.
func failure(path, op, msg string) error {
	return fmt.Errorf("JSON(%s).%s: %s", path, op, msg)
}

// Exists returns a check that the response body has a value at the path.
func Exists(path string) assertion.PayloadCheck {
	return check(path, "Exists", func(gjson.Result) string { return "" })
}

// None returns a check that the response body has no value at the path.
// A JSON null is a value, so the check fails for it.
func None(path string) assertion.PayloadCheck {
	const op = "None"
	return func(p *assertion.Payload) error {
		if msg := invalidFor(p, path); msg != "" {
			return failure(path, op, msg)
		}
		if r := gjson.GetBytes(queryBody(p, path), path); r.Exists() {
			return failure(path, op, "expected no value, got "+describe(r))
		}
		return nil
	}
}

// Null returns a check that the value at the path is the JSON null. If the body
// has no value at the path, the check fails, because an absent value is not the
// same as null.
func Null(path string) assertion.PayloadCheck {
	return check(path, "Null", compareNull)
}

// String returns a check that the value at the path is a string equal to the
// given string.
func String(path, want string) assertion.PayloadCheck {
	return check(path, "String", func(r gjson.Result) string { return compareString(r, want) })
}

// Int returns a check that the value at the path is an integer equal to the
// given integer. The second parameter can have any integer type, so a field or
// a variable needs no conversion.
func Int[T Integer](path string, want T) assertion.PayloadCheck {
	return check(path, "Int", func(r gjson.Result) string { return compareInt(r, want) })
}

// Float returns a check that the value at the path is a number exactly equal to
// the given number.
func Float(path string, want float64) assertion.PayloadCheck {
	return check(path, "Float", func(r gjson.Result) string { return compareFloat(r, want) })
}

// Bool returns a check that the value at the path is true or false and equal to
// the given value.
func Bool(path string, want bool) assertion.PayloadCheck {
	return check(path, "Bool", func(r gjson.Result) string { return compareBool(r, want) })
}

// Equal returns a check that the value at the path has the same structure and
// values as the given value. See [JSONAsserter.Equal] for the rules of the
// comparison.
func Equal(path string, want any) assertion.PayloadCheck {
	return check(path, "Equal", func(r gjson.Result) string { return compareEqual(r, want) })
}

// Count returns a check that the value at the path is a JSON array with n
// elements.
func Count(path string, n int) assertion.PayloadCheck {
	return check(path, "Count", func(r gjson.Result) string { return compareLen(r, n) })
}

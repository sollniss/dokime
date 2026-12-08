package httpenv

import (
	"net/url"
	"reflect"
)

// Values is the type of a map of query parameters or form fields. A
// map with string values has 1 value for each key. A [url.Values] can have more.
// The compiler infers the type from the argument, but not from an untyped nil.
type Values interface {
	~map[string]string | ~map[string][]string
}

// valuesOf converts a [Values] map to [url.Values]. The result shares the value
// slices of a map with slices.
func valuesOf[M Values](m M) url.Values {
	switch m := any(m).(type) {
	case url.Values:
		return m
	case map[string][]string:
		return m
	case map[string]string:
		v := make(url.Values, len(m))
		for k, s := range m {
			v[k] = []string{s}
		}
		return v
	}
	// A named map type of the caller. A generic function cannot range over a
	// type set with 2 element types, so read the map with reflect.
	rv := reflect.ValueOf(m)
	v := make(url.Values, rv.Len())
	for it := rv.MapRange(); it.Next(); {
		e := it.Value()
		if e.Kind() == reflect.String {
			v[it.Key().String()] = []string{e.String()}
			continue
		}
		values := make([]string, e.Len())
		for i := range values {
			values[i] = e.Index(i).String()
		}
		v[it.Key().String()] = values
	}
	return v
}

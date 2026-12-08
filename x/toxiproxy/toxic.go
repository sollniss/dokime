package toxiproxy

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"
)

// Direction selects which data of a TCP connection a toxic changes: the data
// to the upstream or the data from the upstream.
type Direction string

const (
	// Upstream changes the bytes from the application to its upstream.
	Upstream Direction = "upstream"
	// Downstream changes the bytes from the upstream to the application.
	Downstream Direction = "downstream"
)

// Toxic is 1 Toxiproxy fault. The functions that create a Toxic validate
// their arguments and use Downstream and a toxicity of 1 as the defaults. A
// struct literal does not get these defaults: an empty Stream means
// Downstream, but a zero Toxicity means that the toxic never applies. The
// backend validates the attributes that this package does not know.
type Toxic struct {
	// Type is the name of the toxic in Toxiproxy, for example "latency".
	Type string `json:"type"`
	// Stream is the data that the toxic changes. An empty Stream means
	// [Downstream].
	Stream Direction `json:"stream"`
	// Toxicity is the probability, from 0 to 1, that the toxic applies to a
	// connection.
	Toxicity float32 `json:"toxicity"`
	// Attributes holds the settings of the toxic, in the units of Toxiproxy.
	Attributes map[string]any `json:"attributes"`

	err error
}

// ToxicOption changes a toxic. The package reports an invalid option when you
// add the toxic.
type ToxicOption func(*Toxic)

// The options of type [ToxicOption].
func _() {
	_ = []ToxicOption{
		WithDirection(Upstream),
		WithToxicity(0),
	}
}

// WithDirection selects which data of the connection the toxic changes.
func WithDirection(direction Direction) ToxicOption {
	return func(t *Toxic) { t.Stream = direction }
}

// WithToxicity sets the probability, from 0 to 1, that a toxic applies to a
// connection. The backend decides once for each connection, not for each
// request. It does not use the random generator of dokime.
func WithToxicity(probability float32) ToxicOption {
	return func(t *Toxic) { t.Toxicity = probability }
}

// Custom returns any toxic that the backend knows. The attributes use the
// units of Toxiproxy. Use Custom for toxics that do not have a function in
// this package.
func Custom(typeName string, attributes map[string]any, opts ...ToxicOption) Toxic {
	t := Toxic{Type: typeName, Stream: Downstream, Toxicity: 1, Attributes: attributes}
	for _, opt := range opts {
		if opt == nil {
			t.err = errors.New("nil toxic option")
			continue
		}
		opt(&t)
	}
	return t
}

// Latency delays the traffic by the delay. The backend adds or removes a
// random time of at most the jitter. Both values must be a whole number of
// milliseconds, and not negative. The jitter must not be more than the delay.
func Latency(delay, jitter time.Duration, opts ...ToxicOption) Toxic {
	t := Custom("latency", map[string]any{
		"latency": delay.Milliseconds(), "jitter": jitter.Milliseconds(),
	}, opts...)
	t.err = errors.Join(t.err, durationError(delay, time.Millisecond), durationError(jitter, time.Millisecond))
	if jitter > delay {
		t.err = errors.Join(t.err, errors.New("jitter must not exceed latency"))
	}
	return t
}

// Bandwidth limits each connection to the given rate, in KB per second. The
// rate must be more than 0 and not more than [math.MaxInt64]/100, because
// Toxiproxy uses 100 times the rate as an int64 value.
func Bandwidth(rate int, opts ...ToxicOption) Toxic {
	t := Custom("bandwidth", map[string]any{"rate": rate}, opts...)
	if rate <= 0 {
		t.err = errors.Join(t.err, errors.New("bandwidth rate must be positive"))
	} else if int64(rate) > math.MaxInt64/100 {
		t.err = errors.Join(t.err, errors.New("bandwidth rate exceeds Toxiproxy's safe range"))
	}
	return t
}

// Timeout stops the data, then closes the connection after the given time. The
// value 0 stops the data until you remove the toxic. The time must be a whole
// number of milliseconds.
func Timeout(after time.Duration, opts ...ToxicOption) Toxic {
	return timedToxic("timeout", "timeout", after, opts...)
}

// ResetPeer resets the connection after a whole number of milliseconds. The
// value 0 resets it immediately.
func ResetPeer(after time.Duration, opts ...ToxicOption) Toxic {
	return timedToxic("reset_peer", "timeout", after, opts...)
}

// SlowClose waits for the delay before it closes a connection. The delay must
// be a whole number of milliseconds.
func SlowClose(delay time.Duration, opts ...ToxicOption) Toxic {
	return timedToxic("slow_close", "delay", delay, opts...)
}

// LimitData closes the connection after the given number of bytes in the
// selected direction. The number must be more than 0.
func LimitData(bytes int64, opts ...ToxicOption) Toxic {
	t := Custom("limit_data", map[string]any{"bytes": bytes}, opts...)
	if bytes <= 0 {
		t.err = errors.Join(t.err, errors.New("data limit must be positive"))
	}
	return t
}

// Slicer sends the traffic in parts of about averageSize bytes. The size of
// each part varies by a random number of bytes, at most variation. Slicer
// waits for the delay between the parts. The delay must be a whole number of
// microseconds. The averageSize value must be more than 0. The variation value
// must not be negative, and must be below averageSize.
func Slicer(averageSize, variation int, delay time.Duration, opts ...ToxicOption) Toxic {
	t := Custom("slicer", map[string]any{
		"average_size": averageSize, "size_variation": variation, "delay": delay.Microseconds(),
	}, opts...)
	t.err = errors.Join(t.err, durationError(delay, time.Microsecond))
	if averageSize <= 0 || variation < 0 || variation >= averageSize {
		t.err = errors.Join(t.err, errors.New("slicer requires 0 <= variation < average size"))
	}
	return t
}

// String renders the toxic for logs and for failure output.
func (t Toxic) String() string {
	attributes, err := json.Marshal(t.Attributes)
	if err != nil {
		attributes = fmt.Appendf(nil, "%v", t.Attributes)
	}
	return fmt.Sprintf("%s %s toxicity=%g %s", t.Type, t.Stream, t.Toxicity, attributes)
}

func timedToxic(typeName, attribute string, duration time.Duration, opts ...ToxicOption) Toxic {
	t := Custom(typeName, map[string]any{attribute: duration.Milliseconds()}, opts...)
	t.err = errors.Join(t.err, durationError(duration, time.Millisecond))
	return t
}

func durationError(duration, unit time.Duration) error {
	if duration < 0 || duration%unit != 0 {
		return fmt.Errorf("duration %s must be a nonnegative whole multiple of %s", duration, unit)
	}
	return nil
}

// freeze validates the common fields and returns a deep copy. A later change of
// an attribute then does not affect the applied fault or its history.
func (t Toxic) freeze() (Toxic, error) {
	if t.err != nil {
		return Toxic{}, t.err
	}
	if t.Type == "" {
		return Toxic{}, errors.New("toxic type must not be empty")
	}
	if t.Stream == "" {
		t.Stream = Downstream
	}
	if t.Stream != Upstream && t.Stream != Downstream {
		return Toxic{}, fmt.Errorf("invalid toxic direction %q", t.Stream)
	}
	if t.Toxicity < 0 || t.Toxicity > 1 || math.IsNaN(float64(t.Toxicity)) {
		return Toxic{}, errors.New("toxicity must be between 0 and 1")
	}
	data, err := json.Marshal(t)
	if err != nil {
		return Toxic{}, fmt.Errorf("encode toxic: %w", err)
	}
	// RawMessage keeps the exact value of each number in all attributes.
	var attrs map[string]json.RawMessage
	if err = json.Unmarshal(data, &struct {
		Attributes *map[string]json.RawMessage `json:"attributes"`
	}{Attributes: &attrs}); err != nil {
		return Toxic{}, fmt.Errorf("copy toxic attributes: %w", err)
	}
	t.Attributes = make(map[string]any, len(attrs))
	for key, value := range attrs {
		t.Attributes[key] = value
	}
	return t, nil
}

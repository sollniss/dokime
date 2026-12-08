package jsonq_test

import (
	"testing"

	"github.com/sollniss/dokime/assertion"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/x/jsonq"
)

// TestJSONIntRejectsFractionBelowFloatPrecision checks that a JSON number with
// a fraction is not an integer, also if float64 cannot hold the fraction. Int
// and the Int check fail for it, as Equal does.
func TestJSONIntRejectsFractionBelowFloatPrecision(t *testing.T) {
	for _, raw := range []string{
		`1.00000000000000001`,
		`9007199254740990.5`,
		`1e-400`,
	} {
		body := []byte(`{"n":` + raw + `}`)
		want := int64(1)
		switch raw {
		case `9007199254740990.5`:
			want = 9007199254740990
		case `1e-400`:
			want = 0
		}
		t.Run("mixin "+raw, func(t *testing.T) {
			if !dokimetest.Failed(func(t *testing.T) {
				jsonq.Of(t, body).JSON("n").Int(want)
			}) {
				t.Errorf("JSON(n).Int(%d) passed for %s", want, raw)
			}
		})
		t.Run("check "+raw, func(t *testing.T) {
			p := &assertion.Payload{T: t, Body: body}
			if err := jsonq.Int("n", want)(p); err == nil {
				t.Errorf("jsonq.Int(n, %d) passed for %s", want, raw)
			}
		})
		t.Run("Getter "+raw, func(t *testing.T) {
			var got int64
			if !dokimetest.Failed(func(t *testing.T) {
				got = jsonq.Of(t, body).JSON("n").Get().Int()
			}) {
				t.Errorf("JSON(n).Get().Int() = %d for %s, want a failure", got, raw)
			}
		})
		t.Run("Equal "+raw, func(t *testing.T) {
			// The method Equal already compares exactly: the reference behavior.
			if !dokimetest.Failed(func(t *testing.T) {
				jsonq.Of(t, body).JSON("n").Equal(want)
			}) {
				t.Errorf("JSON(n).Equal(%d) passed for %s", want, raw)
			}
		})
	}
}

// TestJSONIntAcceptsWholeNumbersInAnyForm checks that Int and the Int check
// accept every form of a whole JSON number. Examples are a number with a
// fraction that has only the digit 0, and a number with an exponent.
func TestJSONIntAcceptsWholeNumbersInAnyForm(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want int64
	}{
		{`1e3`, 1000},
		{`2.0`, 2},
		{`-4.50e1`, -45},
		{`0e-2000`, 0},
		{`9007199254740993`, 9007199254740993},
	} {
		body := []byte(`{"n":` + tc.raw + `}`)
		if failed, out := dokimetest.FailedOutput(func(t *testing.T) {
			jsonq.Of(t, body).JSON("n").Int(tc.want)
			if got := jsonq.Of(t, body).JSON("n").Get().Int(); got != tc.want {
				t.Errorf("Get().Int() = %d", got)
			}
		}); failed {
			t.Errorf("%s: Int(%d) failed:\n%s", tc.raw, tc.want, out)
		}
		p := &assertion.Payload{T: t, Body: body}
		if err := jsonq.Int("n", tc.want)(p); err != nil {
			t.Errorf("%s: jsonq.Int(n, %d) = %v", tc.raw, tc.want, err)
		}
	}
	// A whole number too large for an exact value is no int64.
	if !dokimetest.Failed(func(t *testing.T) {
		jsonq.Of(t, []byte(`{"n":1e2000}`)).JSON("n").Get().Int()
	}) {
		t.Error("Get().Int() passed for 1e2000")
	}
}

package jsonq_test

import (
	"math"
	"net/http"
	"testing"
	"time"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
)

func TestJSONExt_IntIsExactAboveFloat64Precision(t *testing.T) {
	// Getter.Int and the Int assertion read integers from the bytes of the
	// body. A float64 cannot hold such values exactly.
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"big":9007199254740993,"max":9223372036854775807,` +
			`"min":-9223372036854775808,"exp":1e3,"zero":"0001-01-01T00:00:00Z"}`))
	})
	env, err := dokime.NewCustomEnvironment(
		func(_ *testing.T, s *dokime.FactoryContext) *jsonSession {
			return &jsonSession{
				App: httpenv.NewAppOf[*httpenv.DefaultRequest[*jsonResp], *jsonResp](s, h),
			}
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	env.Run(t, func(s *jsonSession) {
		resp := s.App.GET("/").Expect().
			JSON("big").Int(int64(9007199254740993)).
			JSON("max").Int(int64(math.MaxInt64)).
			JSON("min").Int(int64(math.MinInt64)).
			JSON("exp").Int(1000)
		if got := resp.JSON("big").Get().Int(); got != 9007199254740993 {
			t.Errorf("Get().Int() = %d, want 9007199254740993", got)
		}
		if got := resp.JSON("max").Get().Int(); got != math.MaxInt64 {
			t.Errorf("Get().Int() = %d, want %d", got, int64(math.MaxInt64))
		}
		if got := resp.JSON("exp").Get().Int(); got != 1000 {
			t.Errorf("Get().Int() = %d, want 1000", got)
		}
		if got := resp.JSON("zero").Get().Time(); !got.Equal(time.Time{}) {
			t.Errorf("Get().Time() = %v, want the zero time", got)
		}
	})
}

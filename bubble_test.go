package dokime_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
)

func TestInBubble_ReportsModeInEverySession(t *testing.T) {
	for _, bubble := range []bool{false, true} {
		check := func(s *httpenv.Session) {
			assertBubbleMode(t, s, bubble)
			if !bubble {
				s.Run("child", func(t *testing.T, child *httpenv.Session) {
					if child.InBubble() {
						t.Error("ordinary child reports bubble mode")
					}
				})
			}
		}
		if bubble {
			httpenv.RunInBubble(t, http.NotFoundHandler(), check)
		} else {
			httpenv.Run(t, http.NotFoundHandler(), check)
		}
	}
}

func assertBubbleMode(t *testing.T, s *httpenv.Session, want bool) {
	t.Helper()
	if s.InBubble() != want {
		t.Errorf("InBubble() = %v, want %v", s.InBubble(), want)
	}
	for _, got := range s.Concurrent(2, func(_ dokime.TestingT, worker *httpenv.Session, _ int) bool {
		return worker.InBubble()
	}) {
		if got != want {
			t.Errorf("worker InBubble() = %v, want %v", got, want)
		}
	}
}

func TestAdvance_MovesFakeClock(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /time", func(w http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"time": time.Now().Unix()})
	})

	httpenv.RunInBubble(t, mux, func(s *httpenv.Session) {
		t1 := jsonInt64(s.App.GET("/time").Expect(), "time")

		s.Advance(30 * time.Minute)
		t2 := jsonInt64(s.App.GET("/time").Expect(), "time")

		s.Advance(30 * time.Minute)
		t3 := jsonInt64(s.App.GET("/time").Expect(), "time")

		if d := t2 - t1; d != 1800 {
			t.Errorf("first advance: expected 1800s, got %d", d)
		}
		if d := t3 - t1; d != 3600 {
			t.Errorf("total advance: expected 3600s, got %d", d)
		}
	})
}

func TestRunInBubble_ClockStartsAtYear2000(t *testing.T) {
	// The fake clock of a bubble always starts at 2000-01-01 00:00 UTC.
	mux := http.NewServeMux()
	mux.HandleFunc("GET /time", func(w http.ResponseWriter, _ *http.Request) {
		y, m, d := time.Now().Date()
		json.NewEncoder(w).Encode(map[string]any{
			"year":  y,
			"month": int(m),
			"day":   d,
		})
	})

	httpenv.RunInBubble(t, mux, func(s *httpenv.Session) {
		resp := s.App.GET("/time").Expect()
		year := jsonInt64(resp, "year")
		month := jsonInt64(resp, "month")
		day := jsonInt64(resp, "day")

		if year != 2000 {
			t.Errorf("expected year 2000, got %d", year)
		}
		if month != 1 {
			t.Errorf("expected month 1, got %d", month)
		}
		if day != 1 {
			t.Errorf("expected day 1, got %d", day)
		}
	})
}

func TestAdvance_FailsOutsideBubble(t *testing.T) {
	failed := dokimetest.Failed(func(t *testing.T) {
		httpenv.Run(t, http.NotFoundHandler(), func(s *httpenv.Session) {
			s.Advance(1 * time.Second)
		})
	})
	if !failed {
		t.Error("expected test to fail when calling Advance outside bubble")
	}
}

// jsonInt64 returns the int64 value of field in the JSON body.
func jsonInt64(resp *httpenv.DefaultResponse, field string) int64 {
	var m map[string]int64
	resp.As(&m)
	return m[field]
}

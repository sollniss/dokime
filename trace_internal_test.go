package dokime

import (
	"database/sql"
	"strings"
	"testing"
	"time"
)

func TestTraceArgs_ShowsTheValuesForAPerson(t *testing.T) {
	at := time.Date(2026, 11, 12, 1, 2, 3, 0, time.UTC)
	got := traceArgs([]any{
		42, "a b", nil, []byte("hi"), []byte{0xff, 0xfe}, at,
		sql.NullInt64{}, sql.NullInt64{Int64: 7, Valid: true},
	})
	want := `[42, "a b", NULL, "hi", <2 bytes>, 2026-11-12T01:02:03Z, NULL, 7]`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	long := traceArgs([]any{strings.Repeat("x", 10000), 7})
	if !strings.Contains(long, `…"(10000 bytes), 7]`) || len(long) > maxTraceArg+50 {
		t.Errorf("a long argument must be cut with its length, and the next argument must stay, got %d bytes: %s",
			len(long), long[max(len(long)-40, 0):])
	}
	many := make([]any, 100)
	for i := range many {
		many[i] = strings.Repeat("y", maxTraceArg)
	}
	if all := traceArgs(many); len(all) > maxTraceArgs+len("…") || !strings.HasSuffix(all, "…") {
		t.Errorf("all arguments must be cut to %d bytes with …, got %d bytes", maxTraceArgs, len(all))
	}
}

func TestCutTraceValue_CutsAtTheStartOfARune(t *testing.T) {
	if got := cutTraceValue("aé", 2); got != "a…" {
		t.Errorf("got %q, want the cut before é", got)
	}
	if got := cutTraceValue("short", 10); got != "short" {
		t.Errorf("got %q, want the value as it is", got)
	}
}

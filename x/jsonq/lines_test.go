package jsonq_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/x/jsonq"
)

const events = `{"id":1,"status":"queued"}
{"id":2,"status":"running"}

{"id":3,"status":"done","result":{"items":[1,2]}}
`

func TestJSONLines_AssertsEachLine(t *testing.T) {
	v := jsonq.Of(t, []byte(events))
	if got := v.JSONLines().Count(3).JSONLines().AtLeast(1).JSONLines().AtMost(3); got != v {
		t.Error("an assertion on the set must return the owner")
	}
	v.JSONLines().First().JSON("status").String("queued").
		JSONLines().At(1).JSON("id").Int(2).
		JSONLines().Last().JSON("result.items").Count(2)

	var statuses []string
	for i, line := range v.JSONLines().All() {
		if line.Index() != i {
			t.Errorf("Index = %d, want %d", line.Index(), i)
		}
		statuses = append(statuses, line.JSON("status").Get().String())
	}
	if got := strings.Join(statuses, ","); got != "queued,running,done" {
		t.Errorf("statuses = %s", got)
	}
	if got := string(v.JSONLines().At(1).Raw()); got != `{"id":2,"status":"running"}` {
		t.Errorf("Raw = %s", got)
	}
}

func TestJSONLines_PathOfJSONLines(t *testing.T) {
	// A gjson path that starts with ".." reads the body as JSON Lines.
	jsonq.Of(t, []byte(events)).
		JSON("..#").Int(3).
		JSON("..2.status").String("done")
	if err := jsonq.Int("..#", 3)(jsonq.Of(t, []byte(events)).Payload); err != nil {
		t.Errorf("check of a JSON Lines path: %v", err)
	}
}

func TestJSONLines_Failures(t *testing.T) {
	for name, tc := range map[string]struct {
		body   string
		assert func(v *jsonq.Value)
		want   string
	}{
		"count": {
			events, func(v *jsonq.Value) { v.JSONLines().Count(2) },
			"JSONLines.Count(2): assert: expected 2 line(s), got 3",
		},
		"index": {
			events, func(v *jsonq.Value) { v.JSONLines().At(7).JSON("id").Int(1) },
			"JSONLines.At(7): assert: no line at index 7: the set has 3 line(s)",
		},
		"value": {
			events, func(v *jsonq.Value) { v.JSONLines().At(1).JSON("status").String("done") },
			`JSONLines.At(1).JSON(status).String: assert: expected "done", got "running"`,
		},
		"invalid line": {
			"{\"id\":1}\nnot json\n", func(v *jsonq.Value) { v.JSONLines().At(1).JSON("id").Exists() },
			"JSONLines.At(1).JSON(id).Exists: decode: the line is not valid JSON",
		},
		"invalid line in a JSON Lines path": {
			"{\"id\":1}\nnot json\n", func(v *jsonq.Value) { v.JSON("..#").Int(2) },
			"JSON(..#).Int: decode: the response body is not valid JSON Lines",
		},
	} {
		t.Run(name, func(t *testing.T) {
			failed, out := dokimetest.FailedOutput(func(t *testing.T) { tc.assert(jsonq.Of(t, []byte(tc.body))) })
			if !failed || !strings.Contains(out, tc.want) {
				t.Errorf("want %q in the output:\n%s", tc.want, out)
			}
		})
	}
}

func TestJSONLines_InvalidLineFailsOnlyItsAssertions(t *testing.T) {
	failed, out := dokimetest.FailedOutput(func(t *testing.T) {
		v := jsonq.Of(t, []byte("{\"id\":1}\nnot json\n{\"id\":3}\n"))
		v.JSONLines().Count(3).JSONLines().First().JSON("id").Int(1)
		v.JSONLines().At(1).JSON("id").Exists()
	})
	if !failed || strings.Count(out, "assert:")+strings.Count(out, "decode:") != 1 {
		t.Errorf("want exactly 1 failure, for the invalid line:\n%s", out)
	}
}

func TestJSONLines_OnHTTPResponse(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = w.Write([]byte(events))
	})
	env := newEnvWith(t, handler)
	env.Run(t, func(s *jsonSession) {
		s.App.GET("/events").Expect().
			JSONLines().Count(3).
			JSONLines().Last().JSON("status").String("done").
			Status(http.StatusOK)
	})
}

package httpenv

import (
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestWithoutRules_KeepsGivenSlice(t *testing.T) {
	a, b, c := &EgressRule{owner: "1"}, &EgressRule{owner: "2"}, &EgressRule{owner: "1"}
	rules := []*EgressRule{a, b, c}
	snapshot := rules

	got := withoutRules(rules, func(r *EgressRule) bool { return r.owner == "1" })
	if !slices.Equal(got, []*EgressRule{b}) {
		t.Errorf("got %v, want only the rule of owner 2", got)
	}
	// A reader that holds the old slice must still see all rules.
	if !slices.Equal(snapshot, []*EgressRule{a, b, c}) {
		t.Error("withoutRules wrote into the array of the given slice")
	}

	same := withoutRules(rules, func(*EgressRule) bool { return false })
	if &same[0] != &rules[0] {
		t.Error("without a rule to drop, withoutRules must return the given slice")
	}
}

func TestAddRule_KeepsOldSnapshot(t *testing.T) {
	es := &egressState{rules: make([]*EgressRule, 0, 4)}
	first := &EgressRule{}
	es.addRule(first)
	snapshot := es.rules
	es.addRule(&EgressRule{})
	if len(snapshot) != 1 || snapshot[0] != first || len(es.rules) != 2 {
		t.Errorf("snapshot %v, rules %v", snapshot, es.rules)
	}
	if &snapshot[0] == &es.rules[0] {
		t.Error("addRule must copy the rules into a new array")
	}
}

func TestRecordedBody_CloseReleasesSource(t *testing.T) {
	// A close before the end cuts the copy, also for a body of a known
	// length, as a real client hangs up.
	for _, length := range []int64{-1, 5} {
		t.Run(strconv.FormatInt(length, 10), func(t *testing.T) {
			b := newRecordedBody(io.NopCloser(strings.NewReader("hello")), length)
			r := b.reader()
			buf := make([]byte, 2)
			if _, err := r.Read(buf); err != nil {
				t.Fatal(err)
			}
			if err := r.Close(); err != nil {
				t.Fatal(err)
			}
			if got := string(b.complete()); got != "he" {
				t.Errorf("copy %q, want %q", got, "he")
			}
			if b.source() != nil {
				t.Error("the body keeps its source after close")
			}
			if reason, _ := b.cutBy(); reason != cutClosed {
				t.Error("the copy is not marked as cut")
			}
			// A reader that starts after the close reads the copy.
			again, err := io.ReadAll(b.observer())
			if err != nil || string(again) != "he" {
				t.Errorf("new reader: %q, %v, want %q", again, err, "he")
			}
		})
	}
}

// FuzzEgressPattern builds a request from the fuzz input and a pattern from
// the parts of that request. The pattern must parse and match the request.
// The pattern with the prefix "/*" must also match. A pattern with another
// method or another host must not match. Any pattern must parse without a
// panic.
func FuzzEgressPattern(f *testing.F) {
	f.Add("POST", "api.example.com", "/v1/charges", "a=1&b=2", byte(1))
	f.Add("get", "example.com:8443", "/a b/ü*", "q=%20x&q=y&flag", byte(255))
	f.Add("PATCH", "[::1]:80", "", "x=1;y=2", byte(2))
	f.Add("DELETE", "h", "/a://b?c#d", "=v&k=", byte(3))
	f.Fuzz(func(t *testing.T, method, host, path, rawQuery string, keep byte) {
		_, _ = parseEgressPattern(method + " " + host + path + "?" + rawQuery)

		u := &url.URL{Scheme: "https", Host: host, Path: path, RawQuery: rawQuery}
		req, err := http.NewRequest(method, u.String(), nil)
		if err != nil || req.URL.Host != host || host == "" {
			return
		}
		reqPath := requestPath(req)
		parts := func(r *EgressRule) bool {
			canonical := canonicalHost(req.URL.Scheme, req.URL.Host)
			return r.matchesParts(req.URL.Scheme, req.Method, canonical, reqPath, &lazyQuery{raw: req.URL.RawQuery})
		}

		// The pattern names a subset of the query parameters: bit i of keep
		// selects the parameter i.
		var conds []string
		params, _ := url.ParseQuery(req.URL.RawQuery)
		keys := slices.Sorted(maps.Keys(params))
		for i, k := range keys {
			if keep&(1<<(i%8)) != 0 {
				conds = append(conds, url.QueryEscape(k)+"="+url.QueryEscape(params[k][0]))
			}
		}
		query := ""
		if len(conds) > 0 {
			query = "?" + strings.Join(conds, "&")
		}

		for _, tc := range []struct {
			pattern string
			match   bool
		}{
			{req.Method + " https://" + host + reqPath + query, true},
			{req.Method + " https://" + host + "/*" + query, true},
			{"* " + reqPath + query, true},
			{"X" + req.Method + " https://" + host + reqPath, false},
			{req.Method + " https://x" + host + reqPath, false},
		} {
			rule, perr := parseEgressPattern(tc.pattern)
			if perr != nil {
				t.Fatalf("pattern %q of the request %s %s: %v", tc.pattern, req.Method, req.URL, perr)
			}
			if got := parts(rule); got != tc.match {
				t.Errorf("pattern %q matches the request %s %s: %v, want %v",
					tc.pattern, req.Method, req.URL, got, tc.match)
			}
		}
	})
}

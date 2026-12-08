package httpenv_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sollniss/dokime/httpenv"
)

// TestRequest_SentHeadersDoNotChangeTemplate checks that a hook that changes
// the headers of the sent request does not change the template or the next
// request from the template. Copies of a Request share their value slices, so
// the sent request must get its own values.
func TestRequest_SentHeadersDoNotChangeTemplate(t *testing.T) {
	var got [][]string
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, slices.Clone(r.Header["X-A"]))
		w.WriteHeader(http.StatusOK)
	})
	hook := httpenv.WithBeforeRequest(func(_ *httpenv.Session, r *http.Request) {
		r.Header.Add("X-A", "hook")
		if vs := r.Header["X-B"]; len(vs) > 0 {
			vs[0] = "changed in place"
		}
	})
	httpenv.Run(t, handler, func(s *httpenv.Session) {
		tpl := s.Request().Header("X-A", "1").Header("X-B", "b").Query("q", "1")
		other := tpl.Header("X-A", "2")
		for range 3 {
			s.App.Send(tpl.GET("/")).Expect().Status(http.StatusOK)
		}
		s.App.Send(other.GET("/")).Expect().Status(http.StatusOK)
	}, httpenv.WithInProcessTransport(), hook)

	want := [][]string{{"1", "hook"}, {"1", "hook"}, {"1", "hook"}, {"2", "hook"}}
	if !slices.EqualFunc(got, want, slices.Equal) {
		t.Errorf("X-A on the server = %v, want %v", got, want)
	}
}

// TestRequest_TemplateBranchesKeepOwnHeaders checks that 2 requests from the
// same template do not see the headers of each other.
func TestRequest_TemplateBranchesKeepOwnHeaders(t *testing.T) {
	tpl := httpenv.NewRequest().Header("X-A", "1").Query("q", "1")
	a := tpl.Header("X-A", "a").Header("X-New", "a").Query("q", "a")
	b := tpl.Header("X-A", "b").Query("r", "b")
	for _, c := range []struct {
		name string
		req  httpenv.Request
		want string
	}{
		{"template", tpl.GET("/p"), "/p?q=1"},
		{"a", a.GET("/p"), "/p?q=a"},
		{"b", b.GET("/p"), "/p?q=1&r=b"},
	} {
		if got, err := c.req.Path(); err != nil || got != c.want {
			t.Errorf("%s: Path() = %q, %v, want %q", c.name, got, err, c.want)
		}
	}
	var seen []string
	handler := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		seen = append(seen, strings.Join(r.Header["X-A"], ",")+"|"+r.Header.Get("X-New"))
	})
	httpenv.Run(t, handler, func(s *httpenv.Session) {
		for _, r := range []httpenv.Request{tpl, a, b} {
			s.App.Send(r.GET("/")).Expect()
		}
	}, httpenv.WithInProcessTransport())
	if want := []string{"1|", "a|a", "b|"}; !slices.Equal(seen, want) {
		t.Errorf("headers on the server = %v, want %v", seen, want)
	}
}

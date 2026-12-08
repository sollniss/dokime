package dokime_test

import (
	"fmt"
	"maps"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
)

func TestKey_GetReturnsValueOfSet(t *testing.T) {
	answer := dokime.NewKey[int](nil)
	httpenv.Run(t, nil, func(s *httpenv.Session) {
		if got := answer.Get(s); got != 0 {
			t.Errorf("Get before Set = %d, want the zero value", got)
		}
		answer.Set(s, 42)
		if got := answer.Get(s); got != 42 {
			t.Errorf("Get = %d, want 42", got)
		}
	})
}

func TestKey_GetCreatesValueOnceWithSessionOfValue(t *testing.T) {
	var calls atomic.Int32
	var initSession dokime.Session
	name := dokime.NewKey(func(s dokime.Session) string {
		calls.Add(1)
		initSession = s
		return "value"
	})
	httpenv.Run(t, nil, func(s *httpenv.Session) {
		s.Run("child", func(t *testing.T, child *httpenv.Session) {
			// The first Get is in the sub-session, but the value belongs to the
			// top-level test. So the init function gets the session of the
			// top-level test.
			if got := name.Get(child); got != "value" {
				t.Errorf("Get = %q, want %q", got, "value")
			}
		})
		_ = name.Get(s)
		if initSession != dokime.Session(s) {
			t.Errorf("init got the session %v, want the session of the test", initSession)
		}
	})
	if n := calls.Load(); n != 1 {
		t.Errorf("init ran %d times, want 1", n)
	}
}

func TestKey_SubSessionInheritsAndKeepsItsSetLocal(t *testing.T) {
	user := dokime.NewKey[string](nil)
	httpenv.Run(t, nil, func(s *httpenv.Session) {
		user.Set(s, "alice")
		s.Run("child", func(t *testing.T, child *httpenv.Session) {
			if got := user.Get(child); got != "alice" {
				t.Errorf("the sub-session got %q, want the value of the parent", got)
			}
			user.Set(child, "bob")
			child.Run("grandchild", func(t *testing.T, gc *httpenv.Session) {
				if got := user.Get(gc); got != "bob" {
					t.Errorf("the grandchild got %q, want the value of its parent", got)
				}
			})
		})
		s.Run("sibling", func(t *testing.T, sib *httpenv.Session) {
			if got := user.Get(sib); got != "alice" {
				t.Errorf("the sibling got %q, want the value of the parent", got)
			}
		})
		if got := user.Get(s); got != "alice" {
			t.Errorf("the parent got %q after the Set of a sub-session, want %q", got, "alice")
		}
	})
}

func TestKey_WithValuePerSessionCreatesOwnValue(t *testing.T) {
	var n atomic.Int32
	id := dokime.NewKey(func(dokime.Session) int32 { return n.Add(1) }, dokime.WithValuePerSession())
	httpenv.Run(t, nil, func(s *httpenv.Session) {
		parent := id.Get(s)
		s.Run("child", func(t *testing.T, child *httpenv.Session) {
			if got := id.Get(child); got == parent {
				t.Errorf("the sub-session got the value %d of its parent, want its own value", got)
			}
		})
		if got := id.Get(s); got != parent {
			t.Errorf("the parent value changed from %d to %d", parent, got)
		}
	})
}

func TestKey_WithForkPerSubSessionCopiesParentValue(t *testing.T) {
	flags := dokime.NewKey(
		func(dokime.Session) map[string]bool { return map[string]bool{"base": true} },
		dokime.WithForkPerSubSession(func(_ dokime.Session, parent map[string]bool) map[string]bool {
			return maps.Clone(parent)
		}),
	)
	httpenv.Run(t, nil, func(s *httpenv.Session) {
		flags.Get(s)["parent"] = true
		s.Run("child", func(t *testing.T, child *httpenv.Session) {
			got := flags.Get(child)
			if !got["base"] || !got["parent"] {
				t.Errorf("the sub-session got %v, want a copy of the parent value", got)
			}
			got["child"] = true
		})
		if flags.Get(s)["child"] {
			t.Error("the change of the sub-session reached the parent value")
		}
	})
}

func TestKey_WorkersUseValueOfTheirSession(t *testing.T) {
	// Every worker reads and sets values of its session. The race detector
	// must find no data race.
	seed := dokime.NewKey[string](nil, dokime.WithValuePerSession())
	worker := dokime.NewKey[int](nil)
	httpenv.Run(t, nil, func(s *httpenv.Session) {
		seed.Set(s, "ok")
		results := s.Concurrent(16, func(_ dokime.TestingT, w *httpenv.Session, i int) string {
			worker.Set(w, i)
			return seed.Get(w)
		})
		for i, v := range results {
			if v != "ok" {
				t.Errorf("worker %d read %q, want the value of its session", i, v)
			}
		}
	})
}

func TestNewKey_PanicsOnWrongOptions(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts []dokime.KeyOption
		want string
	}{
		{"2 modes", []dokime.KeyOption{
			dokime.WithValuePerSession(),
			dokime.WithForkPerSubSession(func(_ dokime.Session, p int) int { return p }),
		}, "give only 1"},
		{"fork of another type", []dokime.KeyOption{
			dokime.WithForkPerSubSession(func(_ dokime.Session, p string) string { return p }),
		}, "has the type"},
		{"nil fork", []dokime.KeyOption{dokime.WithForkPerSubSession[int](nil)}, "must not be nil"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if r := recover(); r == nil || !strings.Contains(fmt.Sprint(r), tc.want) {
					t.Errorf("NewKey panicked with %v, want a panic with %q", r, tc.want)
				}
			}()
			dokime.NewKey[int](nil, tc.opts...)
		})
	}
}

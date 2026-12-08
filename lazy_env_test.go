package dokime_test

import (
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/httpenv"
)

// countingLazyEnv returns a LazyEnv and the number of calls of its build
// function.
func countingLazyEnv(err error) (*dokime.LazyEnv[*httpenv.Session], *atomic.Int32) {
	var builds atomic.Int32
	lazy := dokime.NewLazyEnv(func() (*httpenv.Environment, error) {
		builds.Add(1)
		time.Sleep(10 * time.Millisecond) // Parallel first uses overlap.
		if err != nil {
			return nil, err
		}
		return httpenv.New(nil)
	})
	return lazy, &builds
}

func TestLazyEnv_BuildsOnFirstUseOnly(t *testing.T) {
	lazy, builds := countingLazyEnv(nil)
	if n := builds.Load(); n != 0 {
		t.Fatalf("builds before the first use = %d, want 0", n)
	}

	ran := 0
	for range 2 {
		lazy.Run(t, func(*httpenv.Session) { ran++ })
	}
	if n := builds.Load(); n != 1 || ran != 2 {
		t.Errorf("builds = %d, bodies = %d, want 1 and 2", n, ran)
	}
}

func TestLazyEnv_ParallelFirstUseBuildsOnce(t *testing.T) {
	lazy, builds := countingLazyEnv(nil)
	var ran atomic.Int32
	t.Run("group", func(t *testing.T) {
		for range 8 {
			t.Run("test", func(t *testing.T) {
				t.Parallel()
				lazy.Run(t, func(*httpenv.Session) { ran.Add(1) })
			})
		}
	})
	if n := builds.Load(); n != 1 || ran.Load() != 8 {
		t.Errorf("builds = %d, bodies = %d, want 1 and 8", n, ran.Load())
	}
}

func TestLazyEnv_BuildErrorFailsEveryTest(t *testing.T) {
	lazy, builds := countingLazyEnv(errors.New("database is down"))
	ran := false
	for i := range 2 {
		failed, out := dokimetest.FailedOutput(func(t *testing.T) {
			lazy.Run(t, func(*httpenv.Session) { ran = true })
		})
		if !failed || !strings.Contains(out, "database is down") {
			t.Errorf("use %d: failed = %v, output %q, want the build error", i, failed, out)
		}
	}
	if n := builds.Load(); n != 1 || ran {
		t.Errorf("builds = %d, body ran = %v, want 1 build and no body", n, ran)
	}
}

func TestLazyEnv_RunInBubbleBuildsOutsideBubble(t *testing.T) {
	var builtAt time.Time
	lazy := dokime.NewLazyEnv(func() (*httpenv.Environment, error) {
		builtAt = time.Now()
		return httpenv.New(nil)
	})

	inBubble := false
	lazy.RunInBubble(t, func(s *httpenv.Session) { inBubble = s.InBubble() })

	// The fake clock of a bubble starts at 00:00 UTC on 2000-01-01.
	if !inBubble || builtAt.Year() == 2000 {
		t.Errorf("body in bubble = %v, built at %v, want the build outside the bubble", inBubble, builtAt)
	}
}

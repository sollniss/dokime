package scenario

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sollniss/dokime"
)

// Journal records the steps that a test took. If the test fails, Journal logs
// the steps, so the failure output shows the scenario that caused the failure.
//
// Add a Journal field to any custom session. The field needs no value:
//
//	type Session struct {
//		dokime.SessionBase[*Session]
//		Journal scenario.Journal[*Session]
//	}
//
// The steps fork with the session. A sub-session starts with the steps of the
// parent session. The steps that the sub-session adds are only in the sub-session.
type Journal[S interface{ T() *testing.T }] struct {
	dokime.Self[S]

	steps []string
	// logged is the test that has the failure log. Every sub-session gets a copy
	// of the Journal, so a copy registers the log again for its own test.
	logged *testing.T
}

// Stepf records 1 step of the scenario. The first call in a test registers
// the failure log on that test.
func (j *Journal[S]) Stepf(format string, args ...any) {
	t := j.Owner.T()
	if j.logged != t {
		j.logged = t
		t.Cleanup(func() {
			if t.Failed() && len(j.steps) > 0 {
				t.Logf("scenario:\n  %s", strings.Join(j.steps, "\n  "))
			}
		})
	}
	// slices.Clip removes the unused capacity, so that a step of a sub-session
	// never goes into the underlying array of the parent session.
	j.steps = append(slices.Clip(j.steps), fmt.Sprintf(format, args...))
}

// Steps returns a copy of the steps that Stepf recorded until now. The steps
// from the parent session come first.
func (j Journal[S]) Steps() []string { return slices.Clone(j.steps) }

package dokime_test

import (
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/httpenv"
)

// The tests in this file check the file and the line that a failure of a
// session method reports. The failure must point to the line of the test that
// called the method. The rule is also true for the second call of the method
// in the same test.

type helperLineUnregistered struct{}

// failingCondition returns a condition that marks itself as a helper and
// fails the test. The failure then points to the caller of EventuallyWith.
func failingCondition(t *testing.T) func() (bool, string) {
	return func() (bool, string) {
		t.Helper()
		t.Error("helper-line condition failure")
		return true, ""
	}
}

// nextLine writes the number of the line after its call to the output of the
// process, for TestHelperLine_FailurePointsToCaller.
func nextLine(t *testing.T) {
	_, _, line, _ := runtime.Caller(1)
	fmt.Fprintf(os.Stdout, "probe-line %s %d\n", t.Name(), line+1)
}

func TestHelperLineProbe(t *testing.T) {
	if os.Getenv("DOKIME_HELPER_LINE_PROBE") == "" {
		t.Skip("only runs in the process of TestHelperLine_FailurePointsToCaller")
	}
	short := dokime.Timeout(time.Millisecond)
	newFixtureEnv(t).Run(t, func(s *httpenv.Session) {
		s.Run("fixture", func(t *testing.T, s *httpenv.Session) {
			nextLine(t)
			s.Fixture[helperLineUnregistered]()
		})
		s.Run("fixture_second", func(t *testing.T, s *httpenv.Session) {
			s.Fixture[fixtureComment]()
			nextLine(t)
			s.Fixture[helperLineUnregistered]()
		})
		s.Run("fixturen_second", func(t *testing.T, s *httpenv.Session) {
			s.FixtureN[fixtureComment](2)
			nextLine(t)
			s.FixtureN[helperLineUnregistered](2)
		})
		s.Run("core_fixture_second", func(t *testing.T, s *httpenv.Session) {
			core := dokime.CoreOf(s)
			core.Fixture[fixtureComment]()
			nextLine(t)
			core.Fixture[helperLineUnregistered]()
		})
		s.Run("eventually_second", func(t *testing.T, s *httpenv.Session) {
			s.Eventually(func() bool { return true })
			nextLine(t)
			s.Eventually(func() bool { return false }, short)
		})
		s.Run("eventually_with_helper_condition", func(t *testing.T, s *httpenv.Session) {
			s.EventuallyWith(func() (bool, string) { return true, "" })
			nextLine(t)
			s.EventuallyWith(failingCondition(t))
		})
	})
}

func TestHelperLine_FailurePointsToCaller(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperLineProbe$", "-test.v", "-test.count=1")
	cmd.Env = append(os.Environ(), "DOKIME_HELPER_LINE_PROBE=1")
	out, _ := cmd.CombinedOutput() // The probe fails on purpose.

	const prefix = "TestHelperLineProbe/"
	run := regexp.MustCompile(`^=== (?:RUN|CONT|NAME)\s+` + prefix + `(\S+)`)
	loc := regexp.MustCompile(`^\s+(\S+\.go):(\d+): `)
	want := map[string]int{}
	got := map[string][]string{}
	current := ""
	for line := range strings.Lines(string(out)) {
		if name, n, ok := strings.Cut(strings.TrimPrefix(line, "probe-line "+prefix), " "); ok &&
			strings.HasPrefix(line, "probe-line ") {
			want[name], _ = strconv.Atoi(strings.TrimSpace(n))
			continue
		}
		if m := run.FindStringSubmatch(line); m != nil {
			current = m[1]
			continue
		}
		if m := loc.FindStringSubmatch(line); m != nil && current != "" {
			got[current] = append(got[current], m[1]+":"+m[2])
		}
	}

	const cases = 6
	if len(want) != cases {
		t.Errorf("got lines of %d sub-tests, want %d", len(want), cases)
	}
	for name, line := range want {
		wantLoc := "helper_line_test.go:" + strconv.Itoa(line)
		locs := got[name]
		if len(locs) == 0 || locs[0] != wantLoc {
			t.Errorf("sub-test %s: failure at %v, want first at %s", name, locs, wantLoc)
		}
	}
	if t.Failed() {
		t.Logf("probe output:\n%s", out)
	}
}

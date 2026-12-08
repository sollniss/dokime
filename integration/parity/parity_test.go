// Package parity_test compares dokime with the real systems that it stands
// in for. Each scenario runs twice: once against the real system (loopback
// TCP, net/http, a database in a container) and once against dokime. Both
// runs record what the application observes. The test compares the 2
// observations:
//
//   - They are equal: the test passes.
//   - They differ only in the steps of a known divergence of the scenario:
//     the test passes and logs the difference. If a later change makes such a
//     step equal, the test fails, so the marker goes away with the fix.
//   - They differ in another step: the test fails. dokime changed, or the
//     real system did.
package parity_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"strings"
	"syscall"
)

// observation is what an application observes in 1 scenario: 1 line for
// each step, in the order of the steps.
type observation []string

// add records a value of a step.
func (o *observation) add(step string, v any) {
	*o = append(*o, fmt.Sprintf("%s: %v", step, v))
}

// addErr records the error of a step as its kind. See errorKind.
func (o *observation) addErr(step string, err error) {
	o.add(step, errorKind(err))
}

// errorKind describes an error by the properties that an application checks:
// the sentinel errors, the system call errors, the type, and Timeout. The text
// of an error holds addresses and ports, so the kind leaves it out.
func errorKind(err error) string {
	if err == nil {
		return "nil"
	}
	var kinds []string
	for _, k := range []struct {
		name   string
		target error
	}{
		{"EOF", io.EOF},
		{"ErrUnexpectedEOF", io.ErrUnexpectedEOF},
		{"net.ErrClosed", net.ErrClosed},
		{"os.ErrDeadlineExceeded", os.ErrDeadlineExceeded},
		{"context.Canceled", context.Canceled},
		{"context.DeadlineExceeded", context.DeadlineExceeded},
		{"ECONNRESET", syscall.ECONNRESET},
		{"EPIPE", syscall.EPIPE},
		{"ECONNREFUSED", syscall.ECONNREFUSED},
	} {
		if errors.Is(err, k.target) {
			kinds = append(kinds, k.name)
		}
	}
	if opErr, ok := errors.AsType[*net.OpError](err); ok {
		kinds = append(kinds, "OpError("+opErr.Op+")")
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		kinds = append(kinds, "Timeout")
	}
	if len(kinds) == 0 {
		return fmt.Sprintf("other %T", err)
	}
	slices.Sort(kinds)
	return strings.Join(kinds, " ")
}

// reporter is the part of [testing.T] that compare uses.
type reporter interface {
	Helper()
	Errorf(format string, args ...any)
	Logf(format string, args ...any)
}

// divergence is a known difference between dokime and the real system. The
// values of the steps in steps differ. Each other line must be equal. The
// zero value is no divergence.
type divergence struct {
	reason string
	steps  []string
}

// compare compares want, the observation of the real system, with the
// observation of dokime. known is the known divergence of the scenario.
func compare(t reporter, want, dokime observation, known divergence) {
	t.Helper()
	differing := make(map[string]bool)
	var unexpected []string
	for i := range max(len(want), len(dokime)) {
		r, d := lineAt(want, i), lineAt(dokime, i)
		if r == d {
			continue
		}
		// Only the value of a known step can differ. Both sides must have
		// the step.
		step := stepOf(r)
		if step != stepOf(d) || !slices.Contains(known.steps, step) {
			unexpected = append(unexpected, step+" / "+stepOf(d))
			continue
		}
		differing[step] = true
	}
	if len(unexpected) > 0 {
		t.Errorf("dokime behaves differently from the real system in the steps %q:\n%s",
			unexpected, diff(want, dokime))
		return
	}
	for _, step := range known.steps {
		if !differing[step] {
			t.Errorf("dokime now behaves like the real system in the step %q. "+
				"Remove it from the known divergence %q.\n%s", step, known.reason, diff(want, dokime))
		}
	}
	if len(differing) > 0 {
		t.Logf("known divergence: %s\n%s", known.reason, diff(want, dokime))
	}
}

// stepOf returns the step of a line of an observation.
func stepOf(line string) string {
	step, _, _ := strings.Cut(line, ": ")
	return step
}

// diff shows the 2 observations side by side. A line that differs starts
// with "!".
func diff(want, dokime observation) string {
	var b strings.Builder
	for i := range max(len(want), len(dokime)) {
		r, d := lineAt(want, i), lineAt(dokime, i)
		mark := " "
		if r != d {
			mark = "!"
		}
		fmt.Fprintf(&b, "%s real:   %s\n%s dokime: %s\n", mark, r, mark, d)
	}
	return b.String()
}

func lineAt(o observation, i int) string {
	if i < len(o) {
		return o[i]
	}
	return "(none)"
}

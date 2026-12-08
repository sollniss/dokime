package parity_test

import "testing"

type compareRecorder struct {
	failed bool
}

func (*compareRecorder) Helper()                 {}
func (r *compareRecorder) Errorf(string, ...any) { r.failed = true }
func (*compareRecorder) Logf(string, ...any)     {}

func TestCompare_AllowsOnlyKnownSteps(t *testing.T) {
	commit := divergence{reason: "commit error", steps: []string{"commit"}}
	for _, tc := range []struct {
		name       string
		want, got  observation
		known      divergence
		wantFailed bool
	}{
		{name: "equal", want: observation{"a: 1"}, got: observation{"a: 1"}},
		{name: "unknown difference", want: observation{"a: 1"}, got: observation{"a: 2"}, wantFailed: true},
		{
			name: "known step differs", want: observation{"a: 1", "commit: x"}, got: observation{"a: 1", "commit: y"},
			known: commit,
		},
		{
			name: "known step matches", want: observation{"commit: x"}, got: observation{"commit: x"},
			known: commit, wantFailed: true,
		},
		{
			name: "other step in place of a known step", want: observation{"commit: x"}, got: observation{"retry: nil"},
			known: commit, wantFailed: true,
		},
		{
			name: "missing known step", want: observation{"a: 1", "commit: x"}, got: observation{"a: 1"},
			known: commit, wantFailed: true,
		},
		{
			name: "other step differs next to a known step", want: observation{"a: 1", "commit: x"},
			got: observation{"a: 2", "commit: y"}, known: commit, wantFailed: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var r compareRecorder
			compare(&r, tc.want, tc.got, tc.known)
			if r.failed != tc.wantFailed {
				t.Errorf("compare failed = %v, want %v\n%s", r.failed, tc.wantFailed, diff(tc.want, tc.got))
			}
		})
	}
}

package httpenv

import (
	"strings"
	"testing"
)

func TestSSEParser_DispatchReleasesData(t *testing.T) {
	// Reuse the parser across shrinking blocks, as NextEvent does.
	var p sseParser
	for i, data := range [][]string{
		{"first", "second", "third"},
		{"replacement"},
		{""},
		nil,
	} {
		for _, line := range data {
			p.line("data: " + line)
		}
		ev, ok := p.line("")
		if want := strings.Join(data, "\n"); ev.Data != want || ok != (len(data) > 0) {
			t.Errorf("block %d: data = %q, ok = %v, want %q, %v", i, ev.Data, ok, want, len(data) > 0)
		}
		if len(p.data) != 0 {
			t.Errorf("block %d: parser has %d data lines after dispatch", i, len(p.data))
		}
		// The GC sees strings beyond the length of the reused slice too.
		for j, line := range p.data[:cap(p.data)] {
			if line != "" {
				t.Errorf("block %d: parser retains data[%d] = %q after dispatch", i, j, line)
			}
		}
	}
}

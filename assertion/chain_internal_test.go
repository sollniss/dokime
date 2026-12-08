package assertion

import (
	"fmt"
	"strings"
	"testing"
)

// recordingT is a TestingT that keeps the message of Error.
type recordingT struct {
	TestingT

	msg string
}

func (r *recordingT) Helper() {}
func (r *recordingT) Error(args ...any) {
	r.msg = fmt.Sprint(args...)
}

func TestChain_FailureMessageShowsPath(t *testing.T) {
	// The expected texts follow the rule of the first implementation. That
	// implementation joined the path at each Derive: a segment, or the path,
	// ".", and the segment.
	tests := []struct {
		name  string
		build func(root *Chain) *Chain
		want  string
	}{
		{"root", func(c *Chain) *Chain { return c }, "names: op: m"},
		{"1 segment", func(c *Chain) *Chain { return c.Derive("A") }, "names: A: op: m"},
		{"2 segments", func(c *Chain) *Chain { return c.Derive("A").Derive("B") }, "names: A.B: op: m"},
		{"empty first segment", func(c *Chain) *Chain { return c.Derive("").Derive("B") }, "names: B: op: m"},
		{"empty last segment", func(c *Chain) *Chain { return c.Derive("A").Derive("") }, "names: A.: op: m"},
		{
			"call",
			func(c *Chain) *Chain { return c.DeriveCall("JSON", "user.name").Derive("String") },
			"names: JSON(user.name).String: op: m",
		},
		{"call with empty arg", func(c *Chain) *Chain { return c.DeriveCall("At", "") }, "names: At(): op: m"},
		{
			"WithDump keeps the path",
			func(c *Chain) *Chain { return c.Derive("A").WithDump(func() string { return "" }).Derive("B") },
			"names: A.B: op: m",
		},
		{
			"WithDetail",
			func(c *Chain) *Chain { return c.Derive("Calls").DeriveCall("At", "2").WithDetail(nil) },
			"names: Calls.At(2): op: m",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rt := &recordingT{}
			tt.build(newChain(rt, []string{"names"}, nil)).Failf("op", "m")
			if !strings.HasPrefix(rt.msg, tt.want) {
				t.Errorf("message %q, want the prefix %q", rt.msg, tt.want)
			}
		})
	}
}

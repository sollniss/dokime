package assertion

import (
	"fmt"
	"strings"
	"sync/atomic"
)

// TestingT is the set of [testing.T] methods that the assertions use. It has
// the methods of [github.com/sollniss/dokime.TestingT], so a test handle of
// dokime, a [testing.T], and a test handle of another package implement it.
type TestingT interface {
	Helper()
	Error(args ...any)
	Errorf(format string, args ...any)
	Fatal(args ...any)
	Fatalf(format string, args ...any)
	Log(args ...any)
	Logf(format string, args ...any)
	FailNow()
	Name() string
}

// Detail adds the data of a value to the failure message of a [Chain]. It has
// the method of [github.com/sollniss/dokime.CallDetail].
//
// In a failure message, the complete argument is false. Then DescribeDetail
// must not block.
type Detail interface {
	DescribeDetail(complete bool) string
}

// Chain holds the failure state and the assertion path for a chain of
// assertions. Once an assertion on a Chain failed, the later assertions that
// share this Chain do nothing.
type Chain struct {
	t TestingT
	// flag is the failure state that all chains of 1 set of assertions share.
	// A new chain points flag at its own field, so the chain and its state are
	// 1 allocation.
	flag *atomic.Bool
	own  atomic.Bool
	// parent is the previous chain in the path. Failf builds the text of the
	// path only for a failure, so a step that passes builds no text.
	parent   *Chain
	seg, arg string
	call     bool
	derived  bool
	names    []string
	// namer gives the name of the chain in place of names, only for a failure.
	namer  Namer
	detail Detail
	// dump creates the failure output for a chain without a detail.
	dump func() string
}

// NewChain creates a [Chain] for a new set of assertions, for a value that is
// not a dokime response or a call set. Every failure message of the chain
// starts with the given names.
//
// For typed methods over a call set, use
// [github.com/sollniss/dokime.CallSet.Chain], so the assertions share the
// failure state of the set.
func NewChain(t TestingT, names ...string) *Chain {
	return newChain(t, names, nil)
}

// NewNamedChain creates a [Chain] whose failure messages start with the name
// that n gives. The chain asks n for the name only for a failure.
func NewNamedChain(t TestingT, n Namer) *Chain {
	c := newChain(t, nil, nil)
	c.namer = n
	return c
}

func newChain(t TestingT, names []string, detail Detail) *Chain {
	c := &Chain{t: t, names: names, detail: detail}
	c.flag = &c.own
	return c
}

// WithDump returns a new Chain that shares the failure state and the path of
// the receiver. The failure message of the new Chain ends with the result of
// dump. The chain calls dump only for the first failure.
func (c *Chain) WithDump(dump func() string) *Chain {
	return &Chain{
		t: c.t, flag: c.flag, parent: c.parent, seg: c.seg, arg: c.arg, call: c.call, derived: c.derived,
		names: c.names, namer: c.namer, dump: dump,
	}
}

// WithDetail returns a new Chain that shares the failure state and the path of
// the receiver. The failure message of the new Chain ends with the detail of
// the value.
func (c *Chain) WithDetail(detail Detail) *Chain {
	return &Chain{
		t: c.t, flag: c.flag, parent: c.parent, seg: c.seg, arg: c.arg, call: c.call, derived: c.derived,
		names: c.names, namer: c.namer, detail: detail,
	}
}

// Derive returns a new Chain that adds the given part to the path. The path
// shows which assertion step caused a failure.
func (c *Chain) Derive(segment string) *Chain {
	return &Chain{
		t: c.t, flag: c.flag, parent: c, seg: segment, derived: true,
		names: c.names, namer: c.namer, detail: c.detail, dump: c.dump,
	}
}

// DeriveCall is [Chain.Derive] for the part name(arg), for example
// JSON(user.name). DeriveCall builds the text of the part only for a failure
// message. Use it for a step that runs on every call of an assertion.
func (c *Chain) DeriveCall(name, arg string) *Chain {
	d := c.Derive(name)
	d.arg, d.call = arg, true
	return d
}

// Failed reports whether an assertion in this chain already failed.
func (c *Chain) Failed() bool { return c.flag.Load() }

// Failf records a failure. After this call, later calls on any Chain that
// shares the same flag do nothing.
//
// The op is the kind of the failure:
//   - "assert" for an incorrect value
//   - "decode" for a body that the assertion cannot decode
//   - "read" for a body that the assertion cannot read
//
// The name of the assertion is not the op. Add that name to the path with
// [Chain.Derive].
func (c *Chain) Failf(op, format string, args ...any) {
	c.t.Helper()
	if c.flag.Swap(true) {
		return
	}
	var sb strings.Builder
	switch {
	case c.namer != nil:
		sb.WriteString(c.namer.ChainName())
		sb.WriteString(": ")
	case len(c.names) > 0:
		sb.WriteString(strings.Join(c.names, "/"))
		sb.WriteString(": ")
	}
	if p := c.pathText(); p != "" {
		sb.WriteString(p)
		sb.WriteString(": ")
	}
	sb.WriteString(op)
	sb.WriteString(": ")
	fmt.Fprintf(&sb, format, args...)
	switch {
	case c.detail != nil:
		sb.WriteString(c.detail.DescribeDetail(false))
	case c.dump != nil:
		sb.WriteString(c.dump())
	}
	c.t.Error(sb.String())
}

// Check calls each function in fns with v, in order, until the chain fails.
// An error of a function fails the step Check of the chain. A nil function
// fails the chain. A response base of a protocol package implements its Check
// method with it.
func (c *Chain) Check[V any](v V, fns ...func(V) error) {
	c.t.Helper()
	for _, fn := range fns {
		if c.Failed() {
			return
		}
		if fn == nil {
			c.Derive("Check").Failf("assert", "function must not be nil")
			return
		}
		if err := fn(v); err != nil {
			c.Derive("Check").Failf("assert", "%s", err.Error())
		}
	}
}

// Decode runs decode as the step with the given name, for example the As
// method of a response base. The caller needs the decoded value. So Decode
// fails the test and stops it in 2 cases: the chain already failed, or decode
// returns an error. For the error, Decode first fails the step with the
// message of the error.
func (c *Chain) Decode(name string, decode func() error) {
	c.t.Helper()
	if c.Failed() {
		c.t.FailNow()
	}
	if err := decode(); err != nil {
		c.Derive(name).Failf("decode", "%s", err.Error())
		c.t.FailNow()
	}
}

func (c *Chain) pathText() string {
	if !c.derived {
		return ""
	}
	seg := c.seg
	if c.call {
		seg = c.seg + "(" + c.arg + ")"
	}
	if p := c.parent.pathText(); p != "" {
		return p + "." + seg
	}
	return seg
}

// Namer gives the name of a [Chain] for its failure messages. A chain of
// [NewNamedChain] calls ChainName only for a failure, so an assertion that
// passes does not build the name.
type Namer interface {
	ChainName() string
}

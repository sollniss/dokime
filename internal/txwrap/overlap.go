package txwrap

import (
	"context"
	"runtime"
	"strconv"
	"strings"
)

// OverlapError is the error of a call to [sql.DB.BeginTx] while another
// transaction of the code is open on the same *[sql.DB] from [WrapTx]. The
// transactions are savepoints in 1 stack. Without this error, the end of the
// first transaction also ends the second transaction.
type OverlapError struct {
	// Tx is the [Op.Tx] ID of the transaction that did not start.
	Tx uint64
	// OpenTx is the [Op.Tx] ID of the open transaction.
	OpenTx uint64

	stack, openStack *callStack
}

// Error returns a short text without the call stacks, because the code can
// log the error or send it to a client. [OverlapError.Report] has the call
// stacks.
func (e *OverlapError) Error() string {
	return "dokime: a transaction cannot begin while another transaction is open on the same test database. " +
		"Commit or roll back each transaction before the next transaction begins"
}

// Report returns the text for the test failure: the error, the reason, and
// the call stacks of the 2 calls to [sql.DB.BeginTx].
func (e *OverlapError) Report() string {
	var b strings.Builder
	b.WriteString(e.Error())
	b.WriteString(
		". The test database is 1 transaction, and each transaction of the application is a savepoint in it. " +
			"The end of the open transaction would also end the new transaction. " +
			"To test concurrent transactions, use a real database in a separate top-level test.",
	)
	b.WriteString("\n\nThe new transaction begins at:\n")
	e.stack.format(&b)
	b.WriteString("\nThe open transaction began at:\n")
	e.openStack.format(&b)
	return b.String()
}

// ReportOverlap sets the function that gets each [OverlapError]. The code
// can ignore the error of BeginTx, so the caller of [WrapTx] uses the
// function to fail the test.
func ReportOverlap(fn func(context.Context, *OverlapError)) WrapOption {
	return func(c *state) error {
		c.onOverlap = fn
		return nil
	}
}

// callStack holds the program counters of a call stack. captureStack does no
// symbol lookup. Only [callStack.format] resolves the symbols, after an
// overlap.
type callStack struct {
	pc [64]uintptr
	n  int
}

// captureStack writes the call stack into s and returns s. The caller gives
// the memory, so a [saveTx] holds its stack without a second allocation.
func captureStack(s *callStack, skip int) *callStack {
	// Skip these frames:
	//   - runtime.Callers
	//   - captureStack
	//   - the caller of captureStack
	//   - the number of frames in skip
	s.n = runtime.Callers(3+skip, s.pc[:])
	return s
}

// format writes the frames of the stack as Go writes the stack of a panic.
// It skips the frames of database/sql at the top and the frames of the
// runtime and testing packages.
func (s *callStack) format(b *strings.Builder) {
	if s == nil {
		b.WriteString("\tunknown\n")
		return
	}
	frames := runtime.CallersFrames(s.pc[:s.n])
	top := true
	for {
		f, more := frames.Next()
		skip := f.Function == "" || isRuntimeFrame(f.Function) ||
			top && strings.HasPrefix(f.Function, "database/sql.")
		if !skip {
			top = false
			b.WriteByte('\t')
			b.WriteString(f.Function)
			b.WriteString("\n\t\t")
			b.WriteString(f.File)
			b.WriteByte(':')
			b.WriteString(strconv.Itoa(f.Line))
			b.WriteByte('\n')
		}
		if !more {
			return
		}
	}
}

func isRuntimeFrame(function string) bool {
	return strings.HasPrefix(function, "runtime.") || strings.HasPrefix(function, "testing.")
}

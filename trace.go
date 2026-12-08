// This file contains the tasks, the regions, and the logs of the execution
// trace of [runtime/trace]. docs/traces.md lists them.

package dokime

import (
	"context"
	"database/sql/driver"
	"fmt"
	"runtime/trace"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sollniss/dokime/internal/engine"
	"github.com/sollniss/dokime/statement"
)

// The types of the tasks and the regions of dokime. A type has few values, so
// the trace tool can group the tasks and the regions by type.
const (
	traceSession    = "dokime.Session"
	traceSpan       = "dokime."      // + the kind of the span, for example "dokime.Request"
	traceStore      = "dokime.Store" // + " " + the verb of the statement
	traceFixture    = "dokime.Fixture"
	traceEventually = "dokime.Eventually"
	traceCall       = "dokime.Call" // + " " + the name of the upstream
	traceConcurrent = "dokime.Concurrent"
	traceWorker     = "dokime.Worker"
)

// The categories of the logs of dokime. Each log holds 1 value. The category
// of the log is the name of the value. So a program that reads the trace can
// use the category as a key.
const (
	traceLogTest      = "dokime.test"
	traceLogSpan      = "dokime.span"
	traceLogStatus    = "dokime.status"
	traceLogProtocol  = "dokime.protocol"
	traceLogOp        = "dokime.op"
	traceLogTarget    = "dokime.target"
	traceLogStore     = "dokime.store"
	traceLogStatement = "dokime.statement"
	traceLogRows      = "dokime.rows"
	traceLogFault     = "dokime.fault"
	traceLogError     = "dokime.error"
	traceLogCall      = "dokime.call"
	traceLogFixture   = "dokime.fixture"
	traceLogArgs      = "dokime.args"
	traceLogExchange  = "dokime.exchange"
	traceLogFailure   = "dokime.failure"
)

// The maximum lengths of the values of logs that can be long. A longer value
// ends with "…". The runtime keeps at most 1024 bytes of 1 log, so a longer
// value goes into 2 or more logs, see [engine.Log].
const (
	maxTraceArg      = 256 // 1 argument of a statement.
	maxTraceArgs     = 2048
	maxTraceText     = 4096 // A statement, an error, a failure, or a call.
	maxTraceExchange = 8192 // An exchange or a record of slog.
)

// cutTraceValue cuts s to at most n bytes, at the start of a rune. A cut value
// ends with "…".
func cutTraceValue(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}

// traceArgs returns the arguments of a statement as text, for example:
//
//	[42, "a@example.com", NULL]
//
// A [driver.Valuer] shows as its value, for example a [database/sql.NullInt64]
// as NULL or as its number. A []byte that is UTF-8 text shows as a string,
// else as its length. traceArgs cuts an argument longer than maxTraceArg. The
// mark has the length of the argument, so a long argument does not hide the
// next ones.
func traceArgs(args []any) string {
	var b strings.Builder
	b.WriteByte('[')
	for i, a := range args {
		if i > 0 {
			b.WriteString(", ")
		}
		if valuer, ok := a.(driver.Valuer); ok {
			if v, err := valuer.Value(); err == nil {
				a = v
			}
		}
		b.WriteString(traceArg(a))
		if b.Len() > maxTraceArgs {
			break
		}
	}
	b.WriteByte(']')
	return cutTraceValue(b.String(), maxTraceArgs)
}

// traceArg returns 1 argument of a statement as text. It cuts a long string
// before it quotes it, so a long argument has a small cost.
func traceArg(a any) string {
	cut := func(s string, n int) string {
		if n <= maxTraceArg {
			return strconv.Quote(s)
		}
		return strconv.Quote(cutTraceValue(s, maxTraceArg)) + "(" + strconv.Itoa(n) + " bytes)"
	}
	switch v := a.(type) {
	case nil:
		return "NULL"
	case string:
		return cut(v, len(v))
	case []byte:
		head := v[:min(len(v), maxTraceArg+utf8.UTFMax)]
		if !textHead(head, len(head) < len(v)) {
			return "<" + strconv.Itoa(len(v)) + " bytes>"
		}
		return cut(string(head), len(v))
	case time.Time:
		return v.Format(time.RFC3339Nano)
	default:
		return cutTraceValue(fmt.Sprint(v), maxTraceArg)
	}
}

// textHead reports whether head is UTF-8 text. If cut is true, head is the
// start of a longer value, so its last rune can be incomplete.
func textHead(head []byte, cut bool) bool {
	if !cut {
		return utf8.Valid(head)
	}
	for k := 0; k < utf8.UTFMax && k < len(head); k++ {
		if utf8.Valid(head[:len(head)-k]) {
			return true
		}
	}
	return false
}

// startStatementTask starts the task of 1 operation of the application on the
// store with the label label. The task logs the statement and its arguments
// args. The task is a child of the task in ctx, so it
// belongs to the request of the operation. If no trace runs, it returns nil
// values.
//
// An operation gets a task, not a region. The trace tool rejects a trace with
// regions that do not nest. But the application can end 2 operations in any
// order.
func startStatementTask(
	ctx context.Context, label string, st *statement.Statement, args []any,
) (context.Context, *trace.Task) {
	if !trace.IsEnabled() {
		return nil, nil
	}
	kind := traceStore
	if st.Verb != "" {
		kind += " " + st.Verb
	}
	tctx, task := trace.NewTask(ctx, kind)
	trace.Log(tctx, traceLogStore, label)
	engine.Log(tctx, traceLogStatement, cutTraceValue(st.Text, maxTraceText))
	if len(args) > 0 {
		engine.Log(tctx, traceLogArgs, traceArgs(args))
	}
	return tctx, task
}

// endStatementTask logs the result of an operation into its task and ends the
// task. rows is -1 if the adapter does not know the number of rows.
func endStatementTask(ctx context.Context, task *trace.Task, call *StoreCall, rows int64, err error) {
	if rows >= 0 {
		trace.Log(ctx, traceLogRows, strconv.FormatInt(rows, 10))
	}
	if call.Fault != "" {
		trace.Log(ctx, traceLogFault, string(call.Fault))
	}
	if err != nil {
		engine.Log(ctx, traceLogError, cutTraceValue(err.Error(), maxTraceText))
	}
	task.End()
}

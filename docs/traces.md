# Traces and profiles

## Execution traces

During an execution trace of `runtime/trace`, for example from
`go test -trace`, the trace gets tasks, regions, and logs of the sessions.
Without a trace, these tasks, regions, and logs need no memory. Open the trace
with `go tool trace`.

The trace has these tasks:

- `dokime.Session` for each session. The task of a sub-session is a child of
  the task of its parent session.
- A task for each span, for example `dokime.Request` or `dokime.Invoke`, as a
  child of the task of the session of the span. The task ends when the client
  reads the whole response. Else the task ends at the end of the session.
- `dokime.Store VERB` for each store operation, and `dokime.Call UPSTREAM` for
  each upstream call of `Recorder.StartCall`. Each is a child of the task of
  the request.
- `dokime.Concurrent` for each call of `SessionBase.Concurrent`, with a child
  task `dokime.Worker` for each worker.

The regions `dokime.Fixture` and `dokime.Eventually` are in the task of the
session. The region `dokime.Handler` is on the goroutine of the handler of a
request. A protocol package starts it with `ext.StartHandlerRegion`.

Most logs hold 1 value. The category of the log is the name of the value:

- `dokime.test`, `dokime.span`, `dokime.status`, `dokime.protocol`
- `dokime.op`, `dokime.target`, `dokime.store`, `dokime.statement`
- `dokime.args`, `dokime.rows`, `dokime.fault`, `dokime.error`
- `dokime.fixture`, `dokime.exchange`, `dokime.failure`

The logs `dokime.call` of `Recorder.RecordContext` and `slog.LEVEL` of
`NewSlogHandler` are events with 1 line of text. The text of a slog record is
a JSON object.

The runtime keeps at most 1024 bytes of 1 log. So a longer value continues in
`dokime.more` logs of the same goroutine and task. Each value has a maximum
length. A longer value ends with `…` at that length.

## Profiler labels

The testing package gives the goroutines of a test the `runtime/pprof` labels
`test.name` and `test.iter`. A CPU profile from `go test -cpuprofile` and a
traceback show these labels.

The handler of a request gets the labels of the test that sent the request,
also if the server started in another test. For example, the server can start
in the parent test of a sub-session. So the CPU time of the application counts
for the correct sub-test. A protocol package gives the labels to the goroutine
of a handler with `ext.LabelGoroutine`. The goroutines that the handler starts
also get the labels of that sub-test:

```sh
go test -cpuprofile cpu.out -run TestCheckout
go tool pprof -tagfocus 'test.name=TestCheckout/empty_cart' cpu.out
```

## Observers

An observer gives the events of the tests to a tool of your own. Examples are
a report, an export to OpenTelemetry, or a list of the routes that the tests
call. Register it with `dokime.WithObserver`. Each field of
`dokime.Observer` is an optional function:

```go
dokime.WithObserver(&dokime.Observer{
  SessionStart: func(s dokime.Session) { … },
  SessionEnd:   func(s dokime.Session, failed bool) { … },
  Call:         func(s dokime.Session, c *dokime.Call) { … },
  SpanStart:    func(s dokime.Session, sp *dokime.Span) { … },
  SpanEnd:      func(s dokime.Session, sp *dokime.Span) { … },
})
```

- `SessionStart` and `SessionEnd` run for each session of `env.Run` and `s.Run`.
  `SessionStart` runs after the factory and before the `BeforeEach` hooks.
  `SessionEnd` runs after the `AfterEach` hooks and reports whether the test
  failed. The workers of `Concurrent` are not sessions of their own.
- `Call` runs for each outbound call of the application, also for each
  statement of a store, when the call log records it.
- dokime calls `SpanStart` and `SpanEnd` for each span, for example for a
  request of the test or for an invocation.

The session of an event is the session that the test body receives. `Call`,
`SpanStart`, and `SpanEnd` run on the goroutines of the application, so these
functions can run at the same time. A function must not block. If an
environment has more than 1 observer, the observers run in the order of the
options. Without an observer, dokime does no work for the events.

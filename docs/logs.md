# Logs and contexts

## Application logs in the test output

With the option `WithSlogDefault()`, dokime writes each record from the
package-level `slog` functions to the output of the test or sub-session that
caused it. The application code needs no change:

<!-- MDSYNC:go from:examples/snippets_test.go region:slog_default -->
```go
env, err := httpenv.New(func(_ *testing.T, _ *dokime.FactoryContext) http.Handler {
  mux := http.NewServeMux()
  mux.HandleFunc("POST /orders", func(w http.ResponseWriter, r *http.Request) {
    // The application logs through the package-level functions of slog.
    // Nothing in the application code is specific to dokime.
    slog.InfoContext(r.Context(), "creating order")
    w.WriteHeader(http.StatusCreated)
  })
  return mux
}, dokime.WithSlogDefault())
if err != nil {
  t.Fatal(err)
}

env.Run(t, func(s *httpenv.Session) {
  // Each log line of the handler goes to this exact test or sub-test. Go
  // shows the line only if that test fails or if you set the -v flag.
  s.App.POST("/orders").Expect().Status(http.StatusCreated)
})
```

dokime selects the test for each record by these rules:

- The records of a handler go to the sub-session that sent the request, also for
  parallel sub-sessions.
- A goroutine that uses `s.Context()` logs to the session of that context.
- Other records go to the deepest sub-session that runs at that time.

> **NOTE:** The default logger is global to the process. So the test and its
> parent tests must not call `t.Parallel`. `WithDeterministicCrypto` has the
> same rule.

If the factory creates the logger, use `dokime.NewSlogHandler`. To keep your own
record format, give `WithSlogHandler` a function that returns your
`slog.Handler`:

<!-- MDSYNC:go from:examples/snippets_test.go region:slog_handler -->
```go
env, err := httpenv.New(func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
  logger := slog.New(dokime.NewSlogHandler(s,
    // WithSlogHandler is optional. Use it to keep your own record
    // format. Your handler writes the records. dokime only decides
    // where the records go.
    dokime.WithSlogHandler(func(w io.Writer) slog.Handler {
      return slog.NewJSONHandler(w, nil)
    }),
  ))

  mux := http.NewServeMux()
  mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
    logger.InfoContext(r.Context(), "health checked")
    w.WriteHeader(http.StatusOK)
  })
  return mux
})
if err != nil {
  t.Fatal(err)
}

env.Run(t, func(s *httpenv.Session) {
  s.App.GET("/health").Expect().Status(http.StatusOK)
})
```

For other loggers, use `s.Output()`. The `io.Writer` works like `t.Log`
without the file and line number. After the test ends, the writer writes to
stderr:

<!-- MDSYNC:go from:examples/snippets_test.go region:output -->
```go
env, err := httpenv.New(func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
  logger := log.New(s.Output(), "app: ", log.LstdFlags)
  return newHandlerWithLogger(logger)
})
```

For a process-global logger that is not `slog`, for example logrus, use
`WithLogOutput`. Before each test, dokime calls your function with the
`LogOutput` of the test. The function returns a function that restores the
logger:

```go
dokime.WithLogOutput(func(out dokime.LogOutput) (restore func()) {
  prev := logrus.StandardLogger().Out
  logrus.SetOutput(out)
  return func() { logrus.SetOutput(prev) }
})
```

As an `io.Writer`, `out` has no context. So each line goes to the sub-session
that runs at that time. Lines of parallel sub-sessions go to their parent.
If the logger gives the context of each record to a hook, write to
`out.For(ctx)`. Then each record goes to the session in its context, by the
rules of `slog` above:

```go
dokime.WithLogOutput(func(out dokime.LogOutput) (restore func()) {
  l := logrus.StandardLogger()
  prevOut, prevHooks := l.Out, l.ReplaceHooks(logrus.LevelHooks{})
  l.SetOutput(io.Discard) // The hook writes each entry.
  l.AddHook(contextHook{out})
  return func() {
    l.SetOutput(prevOut)
    l.ReplaceHooks(prevHooks)
  }
})

// The hook writes each entry to the test of its context.
type contextHook struct{ out dokime.LogOutput }

func (contextHook) Levels() []logrus.Level { return logrus.AllLevels }

func (h contextHook) Fire(e *logrus.Entry) error {
  b, err := e.Logger.Formatter.Format(e)
  if err == nil {
    _, err = h.out.For(e.Context).Write(b)
  }
  return err
}
```

The application must give the context to the logger, for example with
`logrus.WithContext(ctx)`. A logger such as zap or zerolog writes without the
context, so it can only use the writer. The rule of `WithSlogDefault` for
`t.Parallel` also applies. For a logger that the factory creates, use
`dokime.LogOutputOf(s)`.

## The session context

On the server side, `r.Context()` contains the session that sent the request.
A fake handler can get the session with `dokime.SessionFromContextAs[S]` and
fail exactly that test:

<!-- MDSYNC:go from:examples/lifecycle_test.go region:session_from_context_as -->
```go
// newTenantCheckingPaymentsStub returns the fake of the payments upstream. The
// fake finds the test or sub-test that caused the charge. If the application
// did not forward the tenant of that test, the fake fails exactly that test.
func newTenantCheckingPaymentsStub() http.Handler {
  return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
    s, ok := dokime.SessionFromContextAs[*checkoutSession](r.Context())
    if !ok {
      http.Error(w, "charge carries no test session", http.StatusInternalServerError)
      return
    }
    if got := r.Header.Get("X-Tenant"); got != s.Tenant.ID {
      s.T().Errorf("payments: charge for tenant %q, want %q", got, s.Tenant.ID)
    }
    w.Header().Set("Content-Type", "application/json")
    _, _ = io.WriteString(w, `{"id":"ch_1"}`)
  })
}
```

> **CAUTION:** Do not change the session in a handler. Do not call `Fatal`,
> `Fatalf`, or `FailNow` from a handler. The handler can read the session and
> fail the test with `Errorf`.

- dokime sends the session in a `Dokime-Session` header and removes the header
  before the handler runs. If the bytes on the network must be exact, add
  `WithoutSessionHeader()`.
- When a test ends, dokime cancels the request contexts of its handlers. If a
  handler must complete its work after the test, add
  `WithDetachedServerContext()`.

### Contexts

Each context of dokime derives from `t.Context()` of a test. Go cancels
`t.Context()` before the cleanups. dokime cancels its contexts itself, after
the `AfterEach` hooks. So the hooks can still use `s.Context()`.

| Context                      | Who uses it                    | Holds         | Ends                                               |
| ---------------------------- | ------------------------------ | ------------- | -------------------------------------------------- |
| `s.Context()`                | the test, the hooks, factories | session       | after the `AfterEach` hooks of the session         |
| request context of a handler | the application                | session, span | when the request ends, at the latest with the test |
| the context of `s.Invoke`    | the application                | session, span | when the function returns                          |

The values of a context do not go across a transport. Only the session and the
span go to the server, in a header or in metadata. So a value that you add to
`s.Context()` is not in the request context of a handler. The context of a
gRPC handler derives from the stream context of `google.golang.org/grpc`, not
from `t.Context()`.

During an execution trace, the request context of a handler and the context of
`s.Invoke` also hold the task of the span. [Traces and profiles](traces.md)
lists the tasks.

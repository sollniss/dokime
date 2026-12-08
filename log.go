// This file contains the log output of the tests: [Core.Output] for the
// session, and [LogOutput] for a logger that is not slog.

package dokime

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"testing"
)

// Output returns a writer that appends to the log output of the test, like
// [testing.T.Log] but without the source file and line. The writer belongs to
// the test of this session, also for a request from a sub-session. To
// attribute the log lines to each sub-session, use [NewSlogHandler]. After the
// test ends, the writer writes to [os.Stderr].
func (api sessionAPI) Output() io.Writer {
	s := api.c
	return testOutput{t: s.t.T}
}

// LogOutputOf returns the [LogOutput] of s, for a logger that the factory
// creates. For a process-global logger, use [WithLogOutput].
func LogOutputOf(s Session) LogOutput {
	return &logOutput{root: CoreOf(s)}
}

// WithLogOutput changes a process-global logger that is not slog for each
// test. Before the test, set runs with the [LogOutput] of the test. After the
// test, the function that set returns runs:
//
//	dokime.WithLogOutput(func(out dokime.LogOutput) (restore func()) {
//		prev := logrus.StandardLogger().Out
//		logrus.SetOutput(out)
//		return func() { logrus.SetOutput(prev) }
//	})
//
// The test and its parent tests must not call t.Parallel. Such a call panics.
func WithLogOutput(set func(out LogOutput) (restore func())) EnvironmentOption {
	return EnvironmentOptionFunc(func(c *EnvironmentConfig) error {
		if set == nil {
			return errors.New("dokime: WithLogOutput: the set function must not be nil")
		}
		c.base.logOutputs = append(c.base.logOutputs, logOutputSet{
			name: "WithLogOutput",
			set:  func(out *logOutput) func() { return set(out) },
		})
		return nil
	})
}

// LogOutput is the log output of the tests of a session, for a logger that is
// not slog. Write sends the bytes to the deepest sub-session that runs now. For
// returns the writer of the session in the context, by the rules of
// [NewSlogHandler]. If the logger gives the context of each record to a hook,
// use For. Only the types of this package implement LogOutput.
type LogOutput interface {
	io.Writer
	For(ctx context.Context) io.Writer

	sealedLogOutput()
}

// logOutput is the [LogOutput] of the tree of a session.
type logOutput struct {
	root *Core
}

func (o *logOutput) For(ctx context.Context) io.Writer {
	return testOutput{t: o.core(ctx).t.T}
}

func (o *logOutput) Write(p []byte) (int, error) {
	return testOutput{t: o.core(context.Background()).t.T}.Write(p)
}

func (*logOutput) sealedLogOutput() {}

// core returns the session that caused work with the context ctx.
func (o *logOutput) core(ctx context.Context) *Core {
	if ctx == nil {
		ctx = context.Background()
	}
	return causeOf(ctx, o.root)
}

// testOutput forwards each Write call to t.Output(). After the test ends,
// t.Output and its writer panic, so Write recovers the panic and writes to
// [os.Stderr]. An application goroutine can still log after its test ends.
type testOutput struct {
	t *testing.T
}

func (o testOutput) Write(p []byte) (n int, err error) {
	defer func() {
		if recover() != nil {
			n, err = os.Stderr.Write(p)
		}
	}()
	return o.t.Output().Write(p)
}

// logOutputSet is a process-global logger that an option changes for each
// test. The field name is the name of the option for the panic message.
type logOutputSet struct {
	name string
	set  func(*logOutput) func()
}

// installLogOutputs calls the set functions for the test.
func installLogOutputs(t *testing.T, s *Core, sets []logOutputSet) {
	t.Helper()
	names := make([]string, 0, len(sets))
	for _, ls := range sets {
		if !slices.Contains(names, ls.name) {
			names = append(names, ls.name)
		}
	}
	denyParallel(t, names)
	out := &logOutput{root: s}
	for _, ls := range sets {
		if restore := ls.set(out); restore != nil {
			t.Cleanup(restore)
		}
	}
}

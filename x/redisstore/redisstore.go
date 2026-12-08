package redisstore

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/redis/go-redis/v9"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/ext"
	"github.com/sollniss/dokime/statement"
)

// WithFactory registers a Redis store. At the start of each test, the store
// calls the factory for the client of the test. The store closes the client
// when the test ends. [Redis] returns the client of the current session. The
// store does not record the commands of a fixture.
//
// The sub-sessions of a test share the data of the test.
// [WithSubSessionSnapshots] keeps the data of each sub-session separate. The
// store returns an error for [dokime.WithOpen].
func WithFactory(factory func(t *testing.T) *redis.Client, opts ...dokime.StoreOption) dokime.EnvironmentOption {
	return dokime.EnvironmentOptionFunc(func(c *dokime.EnvironmentConfig) error {
		if factory == nil {
			return errors.New("redisstore: WithFactory: the factory must not be nil")
		}
		so, err := ext.SplitStoreOptions[*redis.Client, option](
			opts, ext.StoreSettings{Open: true, Fork: true, Dialect: true},
		)
		if err != nil {
			return err
		}
		if so.Settings.Open {
			return errors.New(
				"redisstore: WithOpen is not supported; the factory of WithFactory opens the client",
			)
		}
		var cfg config
		for _, o := range so.Own {
			o.apply(&cfg)
		}
		hasFork := so.Settings.Fork
		storeOpts := so.Rest
		if cfg.snapshots {
			if hasFork {
				return errors.New("redisstore: WithSubSessionSnapshots does not work together with WithFork")
			}
			storeOpts = append(storeOpts, dokime.WithFork(snapshotFork))
		}
		storeOpts = append(
			storeOpts,
			dokime.WithOpen(openFn(factory)),
			dokime.WithStatementRecorder(
				Dialect(),
				func(_ *testing.T, c *dokime.StoreRecorderContext, client *redis.Client) error {
					client.AddHook(&hook{rec: c.Recorder()})
					return nil
				},
			),
		)
		return dokime.WithStore[*redis.Client](nil, storeOpts...).Apply(c)
	})
}

// openFn returns the open function of a store. The open function opens the
// client of 1 test with the factory. The cleanup closes the client.
func openFn(
	open func(t *testing.T) *redis.Client,
) func(*testing.T, *dokime.StoreOpenContext[*redis.Client], *redis.Client) (*redis.Client, error) {
	return func(t *testing.T, c *dokime.StoreOpenContext[*redis.Client], _ *redis.Client) (*redis.Client, error) {
		client := open(t)
		if client == nil {
			return nil, errors.New("redisstore: WithFactory: the factory returned a nil *redis.Client")
		}
		c.Cleanup(func() {
			// The factory can close the client in its own cleanup.
			if closeErr := client.Close(); closeErr != nil && !errors.Is(closeErr, redis.ErrClosed) {
				t.Logf("redisstore: close client: %s", closeErr.Error())
			}
		})
		return client, nil
	}
}

// Redis returns the same value as this code:
//
//	s.Store[*redis.Client](name...).Ref
//
// Redis works with every [dokime.Session], also in a factory and in a hook.
// If the environment has no Redis store with this name, Redis panics.
func Redis(s dokime.Session, name ...string) *redis.Client {
	core := dokime.CoreOf(s)
	return core.Store[*redis.Client](name...).Ref
}

// hook records the commands of 1 client and applies the rules of the test.
type hook struct {
	rec   *dokime.StatementRecorder
	txSeq atomic.Uint64
}

func (*hook) DialHook(next redis.DialHook) redis.DialHook { return next }

// inCommandKey marks the context of a command that the hook records. go-redis
// opens a new connection inside a command and sends the commands of the
// handshake, for example HELLO, with the context of that command. The hook
// does not record these commands, because the application did not send them.
type inCommandKey struct{}

func inCommand(ctx context.Context) bool { return ctx.Value(inCommandKey{}) != nil }

func (h *hook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if inCommand(ctx) {
			return next(ctx, cmd)
		}
		op := h.rec.Start(ctx, dokime.StatementStart{Statement: h.statement(cmd), Args: cmd.Args()})
		if err := op.Before(); err != nil {
			cmd.SetErr(err)
			op.End(dokime.StatementEnd{Err: err})
			return err
		}
		err := next(context.WithValue(ctx, inCommandKey{}, true), cmd)
		if ran(err) {
			if afterErr := op.After(); afterErr != nil {
				err = afterErr
				cmd.SetErr(err)
			}
		}
		op.End(dokime.StatementEnd{Err: err})
		return err
	}
}

// ProcessPipelineHook records the commands of a pipeline. For a transaction,
// the commands start with MULTI and end with EXEC. A rule can apply to the
// EXEC. If the rule fails the EXEC before its effect, no command of the
// transaction runs, as after a conflict with a WATCH.
func (h *hook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		if inCommand(ctx) {
			return next(ctx, cmds)
		}
		if !isTx(cmds) {
			ops := h.observe(ctx, cmds, 0)
			err := next(context.WithValue(ctx, inCommandKey{}, true), cmds)
			endPipeline(cmds, ops, nil)
			return err
		}
		tx := h.txSeq.Add(1)
		ops := h.observe(ctx, cmds[:len(cmds)-1], tx)
		exec := cmds[len(cmds)-1]
		execOp := h.rec.Start(ctx, dokime.StatementStart{Statement: h.statement(exec), Args: exec.Args(), Tx: tx})
		ops = append(ops, execOp)
		if err := execOp.Before(); err != nil {
			endPipeline(cmds, ops, err)
			return err
		}
		err := next(context.WithValue(ctx, inCommandKey{}, true), cmds)
		if ran(err) {
			if afterErr := execOp.After(); afterErr != nil {
				endPipeline(cmds, ops, afterErr)
				return afterErr
			}
		}
		endPipeline(cmds, ops, nil)
		return err
	}
}

// observe starts the operations of the commands of a pipeline. No rule
// applies to them.
func (h *hook) observe(ctx context.Context, cmds []redis.Cmder, tx uint64) []*dokime.StatementOp {
	ops := make([]*dokime.StatementOp, len(cmds))
	for i, cmd := range cmds {
		ops[i] = h.rec.Observe(ctx, dokime.StatementStart{Statement: h.statement(cmd), Args: cmd.Args(), Tx: tx})
	}
	return ops
}

// endPipeline records the commands of a pipeline. injected is nil, or the
// error of a rule on the EXEC of a transaction. Then each command gets it, as
// go-redis does for a failed transaction. Otherwise each command keeps its own
// result, because go-redis returns the first error of the pipeline, also a
// redis.Nil of 1 command.
func endPipeline(cmds []redis.Cmder, ops []*dokime.StatementOp, injected error) {
	for i, op := range ops {
		if injected != nil {
			cmds[i].SetErr(injected)
		}
		op.End(dokime.StatementEnd{Err: cmds[i].Err()})
	}
}

func isTx(cmds []redis.Cmder) bool {
	return len(cmds) >= 2 && cmds[0].Name() == "multi" && cmds[len(cmds)-1].Name() == "exec"
}

// statement creates the statement of a command with the dialect of the store.
// The dialect gets the text and the arguments of the command.
func (h *hook) statement(cmd redis.Cmder) statement.Statement {
	args := argStrings(cmd.Args())
	text := commandText(args)
	st := h.rec.Dialect().Classify(statement.Input{Text: text, Args: args})
	st.Text = text
	return st
}

// argStrings renders each argument of a command as a string. A string and a
// []byte keep their bytes, as go-redis sends them. Other values use the
// format of [fmt.Sprint].
func argStrings(args []any) []string {
	out := make([]string, len(args))
	for i, a := range args {
		switch v := a.(type) {
		case string:
			out[i] = v
		case []byte:
			out[i] = string(v)
		case int:
			out[i] = strconv.Itoa(v)
		case int64:
			out[i] = strconv.FormatInt(v, 10)
		default:
			out[i] = fmt.Sprint(v)
		}
	}
	return out
}

// commandText renders the arguments of a command on 1 line. An argument with
// a space, a quote, or no characters is in quotes, so [splitCommand] reads the
// same arguments back.
func commandText(args []string) string {
	var sb strings.Builder
	n := len(args)
	for _, a := range args {
		n += len(a) + 2
	}
	sb.Grow(n)
	for i, a := range args {
		if i > 0 {
			sb.WriteByte(' ')
		}
		if a == "" || strings.ContainsAny(a, " \t\r\n\"'\\") {
			sb.WriteString(strconv.Quote(a))
			continue
		}
		sb.WriteString(a)
	}
	return sb.String()
}

// ran reports whether a command ran on the server with the result err. A
// redis.Nil is the nil reply of a command that ran, for example a GET of a
// missing key. So the AfterEffect rules apply to it.
func ran(err error) bool { return err == nil || errors.Is(err, redis.Nil) }
